package relay_test

import (
	"context"
	"math/rand"
	"net"
	"net/netip"
	"sync"
	"testing"
	"time"

	"squadvoice/internal/proto"
	"squadvoice/internal/relay/relaytest"
	"squadvoice/internal/relayctl"
	"squadvoice/internal/relaywire"
)

// A flood of Inits that know the relay's key (garbage behind a valid mac1) from
// real sockets must not stop the owner from connecting: the relay answers the
// busy times with a cookie and the owner's dial (relayctl) repeats its Init with
// it. A stranger without the key still gets nothing.
func TestOwnerConnectsDuringAHandshakeFlood(t *testing.T) {
	g := newRig(t, relaytest.Options{})
	g.ownerAway()
	to := g.r.Run.Addr
	done := make(chan struct{})
	defer close(done)
	socks := make([]*net.UDPConn, 4)
	for i := range socks {
		c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		socks[i] = c
	}
	go func() {
		rng := rand.New(rand.NewSource(5))
		start := time.Now()
		for n := 0; ; {
			select {
			case <-done:
				return
			default:
			}
			for ; n < int(time.Since(start).Seconds()*2000); n++ {
				b := make([]byte, proto.InitLen)
				rng.Read(b)
				b[0], b[1] = proto.TypeInit, proto.Version
				mac1(g.r.Addr.Key, b)
				socks[n%len(socks)].WriteToUDPAddrPort(b, to)
			}
			time.Sleep(time.Millisecond)
		}
	}()
	time.Sleep(500 * time.Millisecond) // the shared bucket is empty by now
	start := time.Now()
	var err error
	for time.Since(start) < 2*time.Second {
		if _, err = g.r.TryDial(g.owner.Device); err == nil {
			break
		}
	}
	if err != nil {
		t.Fatalf("the owner could not connect within 2 s of a handshake flood: %v", err)
	}
	t.Logf("connected after %v", time.Since(start))
	// a stranger without the key gets nothing, flood or not
	p := newProbe(t, to)
	for i := 0; i < 50; i++ {
		b := make([]byte, proto.InitLen)
		rand.New(rand.NewSource(int64(i))).Read(b)
		b[0], b[1] = proto.TypeInit, proto.Version
		mac1([32]byte{1, 2, 3}, b) // mac1 of some other key
		p.send(b)
	}
	p.silent(400*time.Millisecond, "a stranger without the key")
}

// The owner's dial (relayctl) repeats its Init with the cookie of a busy relay
// at once, keeps using it, and a host that answers every Init (five replies
// each) cannot make it send more than its ordinary retransmits.
func TestRelayctlDialRepeatsItsInitWithTheCookie(t *testing.T) {
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	var cs proto.CookieSecrets
	var mu sync.Mutex
	var inits []bool
	go func() {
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
			inits = append(inits, valid)
			mu.Unlock()
			if !valid {
				r := proto.AppendCookieReply(nil, proto.InitMAC1(buf[:n]), cs.Cookie(from, time.Now()))
				for i := 0; i < 5; i++ {
					c.WriteToUDPAddrPort(r, from)
				}
			}
		}
	}()
	dev := relaytest.NewDevice(t)
	host := relaytest.NewDevice(t) // the key the "relay" would have
	addr := relaywire.Address{Key: host.Key.Public, Candidates: []netip.AddrPort{c.LocalAddr().(*net.UDPAddr).AddrPort()}}
	start := time.Now()
	res := make(chan error, 1)
	go func() {
		_, err := relayctl.Dial(context.Background(), relayctl.DialConfig{Relay: &addr, Key: dev.Key, HandshakeTimeout: 1100 * time.Millisecond, PingEvery: 100 * time.Millisecond})
		res <- err
	}()
	relaytest.Eventually(t, 2*time.Second, "the Init with a cookie", func() bool { mu.Lock(); defer mu.Unlock(); return len(inits) >= 2 })
	if d := time.Since(start); d > 200*time.Millisecond {
		t.Fatalf("the Init with mac2 came after %v: it must be sent at once", d)
	}
	<-res // the handshake times out: this fake never answers
	mu.Lock()
	defer mu.Unlock()
	if inits[0] {
		t.Fatal("the first Init has no cookie")
	}
	for i, v := range inits[1:] {
		if !v {
			t.Fatalf("Init %d after the cookie reply carries no valid mac2", i+2)
		}
	}
	if len(inits) > 8 { // the first, one at once, and a retransmit every 250 ms for 1.1 s
		t.Fatalf("%d Inits: replies made the dial send more than its retransmits", len(inits))
	}
}
