package relay_test

import (
	"context"
	"math/rand"
	"net/netip"
	"sync"
	"testing"
	"time"

	"squadvoice/internal/memnet"
	"squadvoice/internal/proto"
	"squadvoice/internal/relay/relaytest"
	"squadvoice/internal/relayctl"
	"squadvoice/internal/relaywire"
)

// A flood of Inits that know the relay's key (garbage behind a valid mac1) must
// not stop the owner from connecting: the relay answers the busy times with a
// cookie and the owner's dial (relayctl) repeats its Init with it. A stranger
// without the key still gets nothing. The flood is 2000 Inits a second from four
// sockets, on virtual time, and either on an address of its own or on the owner's.
func TestOwnerConnectsDuringAHandshakeFlood(t *testing.T) {
	for _, sameAddress := range []bool{false, true} {
		name := "from another address"
		if sameAddress {
			name = "from the owner's address"
		}
		t.Run(name, func(t *testing.T) {
			bubble(t, func(t *testing.T) {
				g := newRig(t, relaytest.Options{})
				g.ownerAway()
				host := strangerHost
				if sameAddress {
					host = g.r.DeviceHost(g.owner.Device).IP()
				}
				to := g.r.Run.Addr
				done := make(chan struct{})
				var wg sync.WaitGroup
				socks := make([]*probe, 4)
				for i := range socks {
					socks[i] = newProbe(t, g, host)
				}
				wg.Add(1)
				go func() {
					defer wg.Done()
					rng := rand.New(rand.NewSource(5))
					for n := 0; ; n += 2 {
						select {
						case <-done:
							return
						default:
						}
						// two Inits every millisecond
						for k := 0; k < 2; k++ {
							b := make([]byte, proto.InitLen)
							rng.Read(b)
							b[0], b[1] = proto.TypeInit, proto.Version
							mac1(g.r.Addr.Key, b)
							socks[(n+k)%len(socks)].sock.WriteToUDPAddrPort(b, to)
						}
						time.Sleep(time.Millisecond)
					}
				}()
				defer func() { close(done); wg.Wait() }()
				time.Sleep(500 * time.Millisecond) // the shared bucket is empty by now
				cookiesToFlood := 0
				for _, s := range socks {
					cookiesToFlood += len(s.replies())
				}
				if cookiesToFlood == 0 {
					t.Fatal("the flood did not make the relay busy: the test would not reach the cookie path")
				}
				mark := g.wire.mark()
				start := time.Now()
				c, err := g.r.TryDial(g.owner.Device)
				if err != nil {
					t.Fatalf("the owner could not connect during a handshake flood: %v", err)
				}
				// the cookie is used at once: before the dial's first retransmit (250 ms)
				if d := time.Since(start); d >= 250*time.Millisecond {
					t.Fatalf("the owner connected after %v of virtual time, want under one retransmit period", d)
				}
				waitAdmitted(t, c)
				ownerHost := g.r.DeviceHost(g.owner.Device).IP()
				inits := g.wire.after(mark, func(d memnet.Datagram) bool {
					return d.From.Addr() == ownerHost && len(d.Payload) == proto.InitLen && d.Payload[0] == proto.TypeInit
				})
				if len(inits) < 2 {
					t.Fatalf("the owner sent %d Init(s): it got through a busy relay without a cookie", len(inits))
				}
				// a stranger without the key gets nothing, flood or not
				p := newProbe(t, g, netip.MustParseAddr("10.0.9.10"))
				for i := 0; i < 50; i++ {
					b := make([]byte, proto.InitLen)
					rand.New(rand.NewSource(int64(i))).Read(b)
					b[0], b[1] = proto.TypeInit, proto.Version
					mac1([32]byte{1, 2, 3}, b) // mac1 of some other key
					p.send(b)
				}
				p.silent(time.Second, "a stranger without the key")
			})
		})
	}
}

// The owner's dial (relayctl) repeats its Init with the cookie of a busy relay
// at once, keeps using it, and a host that answers every Init (five replies
// each) cannot make it send more than its ordinary retransmits: one Init every
// 250 ms until the handshake timeout (3 s) is over.
func TestRelayctlDialRepeatsItsInitWithTheCookie(t *testing.T) {
	bubble(t, func(t *testing.T) {
		nw := memnet.New(1)
		w := capture(nw)
		fake := nw.Host(netip.MustParseAddr("10.0.0.1"))
		c, err := fake.Listen("udp4", netip.MustParseAddrPort("0.0.0.0:7788"))
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		var cs proto.CookieSecrets
		var mu sync.Mutex
		type initSeen struct {
			at    time.Time
			valid bool // carries a valid mac2
		}
		var inits []initSeen
		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			buf := make([]byte, 2000)
			for {
				n, from, err := c.ReadFromUDPAddrPort(buf)
				if err != nil {
					return
				}
				if n != proto.InitLen || buf[0] != proto.TypeInit {
					continue
				}
				valid := cs.CheckInitMAC2(from, buf[:n], time.Now())
				mu.Lock()
				inits = append(inits, initSeen{time.Now(), valid})
				mu.Unlock()
				if !valid {
					r := proto.AppendCookieReply(nil, proto.InitMAC1(buf[:n]), cs.Cookie(from, time.Now()))
					for i := 0; i < 5; i++ {
						c.WriteToUDPAddrPort(r, from)
					}
				}
			}
		}()
		defer func() { c.Close(); <-stopped }()
		dev := relaytest.NewDevice(t)
		host := relaytest.NewDevice(t) // the key the "relay" would have
		addr := relaywire.Address{Key: host.Key.Public, Candidates: []netip.AddrPort{netip.MustParseAddrPort("10.0.0.1:7788")}}
		start := time.Now()
		_, err = relayctl.Dial(context.Background(), relayctl.DialConfig{Relay: &addr, Key: dev.Key, Network: nw.Host(netip.MustParseAddr("10.0.1.1"))})
		if err != relayctl.ErrUnreachable { // the handshake times out: this fake never answers
			t.Fatalf("dial: %v", err)
		}
		_ = w
		mu.Lock()
		defer mu.Unlock()
		if len(inits) < 2 {
			t.Fatalf("%d Inits", len(inits))
		}
		if inits[0].valid {
			t.Fatal("the first Init has no cookie")
		}
		if !inits[1].at.Equal(inits[0].at) || !inits[0].at.Equal(start) {
			t.Fatalf("the Init with mac2 came %v after the first: it must be sent at once", inits[1].at.Sub(inits[0].at))
		}
		for i, v := range inits[1:] {
			if !v.valid {
				t.Fatalf("Init %d after the cookie reply carries no valid mac2", i+2)
			}
		}
		// the first, the one with the cookie at once, and a retransmit every 250 ms from then on
		for i := 2; i < len(inits); i++ {
			if d := inits[i].at.Sub(inits[i-1].at); i == 2 && d != 250*time.Millisecond || i > 2 && d != 250*time.Millisecond {
				t.Fatalf("Init %d came %v after the one before, want a retransmit every 250 ms", i+1, d)
			}
		}
		if last := inits[len(inits)-1].at.Sub(start); last > 3*time.Second {
			t.Fatalf("an Init %v after the start, past the 3 s handshake timeout", last)
		}
		if len(inits) > 2+12 {
			t.Fatalf("%d Inits: replies made the dial send more than its retransmits", len(inits))
		}
	})
}
