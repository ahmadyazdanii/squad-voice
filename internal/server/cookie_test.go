package server

import (
	"math/rand"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"squadvoice/internal/client"
	"squadvoice/internal/proto"
)

// garbageInit is an Init that passes mac1 (its maker knows the host's key) and
// whose Noise message is random: the cheapest thing a stranger who knows the
// key can send, and one that costs the host a curve operation if it is let in.
func garbageInit(rng *rand.Rand, host [32]byte) []byte {
	b := make([]byte, proto.InitLen)
	rng.Read(b)
	b[0], b[1] = proto.TypeInit, proto.Version
	mk := proto.MAC1Key(host)
	copy(b[proto.InitNoiseEnd:proto.InitBodyLen], macOf(mk, b[:proto.InitNoiseEnd])[:16])
	for i := proto.InitBodyLen; i < proto.InitLen; i++ {
		b[i] = 0 // no cookie
	}
	return b
}

// floodInits feeds the handler garbage Inits with a valid mac1, rate per second:
// from the victim's own IP address (a spoofed source is simulated by giving the
// handler that address directly) and, alternately, from random loopback
// addresses. It returns a stop function that reports how many were fed.
func floodInits(t testing.TB, h *host, victim netip.Addr, rate int) (stop func() int64) {
	rd := &reader{s: h.srv, conn: h.srv.conns[0], out: make([]byte, 0, proto.MaxDatagram), dg: make([]byte, 0, proto.MaxDatagram)}
	done := make(chan struct{})
	var n atomic.Int64
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		rng := rand.New(rand.NewSource(1))
		start := time.Now()
		for {
			select {
			case <-done:
				return
			default:
			}
			for want := int64(time.Since(start).Seconds() * float64(rate)); n.Load() < want; {
				src := victim
				if n.Load()%2 == 1 {
					src = netip.AddrFrom4([4]byte{127, byte(rng.Intn(250) + 2), byte(rng.Intn(256)), byte(rng.Intn(256))})
				}
				rd.init(garbageInit(rng, h.ident.Public), netip.AddrPortFrom(src, uint16(1024+rng.Intn(60000))))
				n.Add(1)
			}
			time.Sleep(time.Millisecond)
		}
	}()
	return func() int64 { close(done); wg.Wait(); return n.Load() }
}

// A flood of Inits that know the host's key must not lock a real member out, not
// even when it comes from the member's own IP address (an attacker who spoofs
// it never sees the cookie the host sends there). The host answers at most
// 1000 Inits a second with a cookie, so the flood here is a few times that; a
// first attempt (which is a few retransmits of one Init) may be unlucky, so the
// member tries again, as its user would, and must be in within 2 s.
func TestCookieKeepsAMemberInDuringAHandshakeFlood(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		key := kp(t)
		h.mem.Add(key.Public, "m", time.Now())
		stop := floodInits(t, h, netip.MustParseAddr("127.0.0.1"), 2000)
		advance(500 * time.Millisecond) // the flood has drained every shared bucket by now
		start := time.Now()
		connected := false
		for tries := 0; !connected && time.Since(start) < 2*time.Second; tries++ {
			p := newPeerKey(t, "Member", key)
			if err := p.ConnectRoom(h.room()); err != nil {
				t.Fatal(err)
			}
			for dl := time.Now().Add(700 * time.Millisecond); time.Now().Before(dl) && time.Since(start) < 2*time.Second; advance(5 * time.Millisecond) {
				if connected = p.State() == client.StateConnected; connected {
					break
				}
			}
			if !connected {
				p.Close()
			}
		}
		if !connected {
			t.Fatal("the member could not connect within 2 s of a handshake flood")
		}
		t.Logf("connected after %v", time.Since(start))
		if n := stop(); n < 800 {
			t.Fatalf("the flood fed only %d Inits", n)
		}
	})
}

// A stranger without the host's key gets nothing at all, flood or not.
func TestStrangerWithoutTheKeyGetsNothingEvenWhenBusy(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		stop := floodInits(t, h, netip.MustParseAddr("127.0.0.1"), 4000)
		defer stop()
		advance(300 * time.Millisecond)
		c := rawSocket(t)
		rng := rand.New(rand.NewSource(9))
		wrong := kp(t).Public
		for i := 0; i < 200; i++ {
			c.WriteToUDPAddrPort(garbageInit(rng, wrong), h.addr()) // mac1 of another key
			b := make([]byte, proto.InitLen)
			rng.Read(b)
			b[0], b[1] = proto.TypeInit, proto.Version
			c.WriteToUDPAddrPort(b, h.addr())
		}
		settle() // everything the server sent has arrived: what is not queued now never comes
		c.SetReadDeadline(time.Now())
		buf := make([]byte, 2000)
		if n, _, err := c.ReadFromUDPAddrPort(buf); err == nil {
			t.Fatalf("a stranger without the key got %d bytes: % x", n, buf[:min(n, 8)])
		}
	})
}

// drainUnproven empties the shared bucket of Inits that did not prove their address.
func drainUnproven(h *host) {
	for h.srv.lim.unprovenAllow(time.Now()) {
	}
}

// When the shared bucket is empty an Init gets a cookie reply (smaller than the
// Init) and no curve work; repeating it with the cookie gets the Response. The
// cookie is only good for the address and port it was given to.
func TestBusyHostAnswersWithACookieAndAcceptsItOnce(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		key := kp(t)
		c := h.rawMember(t, key, uint64(time.Now().UnixMilli()))
		before := len(h.srv.sessionsSnapshot())
		drainUnproven(h)
		c.conn.WriteToUDPAddrPort(c.in.Datagram(), h.addr())
		d := c.read(2 * time.Second)
		if len(d) != proto.CookieReplyLen || d[0] != proto.TypeCookieReply || len(d) >= proto.InitLen {
			t.Fatalf("expected a cookie reply, got %d bytes", len(d))
		}
		ck, ok := c.in.AcceptCookieReply(d)
		if !ok {
			t.Fatal("the reply does not answer our Init")
		}
		if n := len(h.srv.sessionsSnapshot()); n != before {
			t.Fatalf("a busy host did handshake work: %d sessions", n)
		}
		// the Init again, with mac2
		drainUnproven(h)
		c.conn.WriteToUDPAddrPort(c.in.DatagramWithCookie(ck), h.addr())
		d = c.read(2 * time.Second)
		if len(d) != proto.ResponseLen || d[0] != proto.TypeResponse {
			t.Fatalf("expected the Response, got %d bytes", len(d))
		}
		// the same Init with that cookie from another socket (another port) proves nothing
		other := rawSocket(t)
		drainUnproven(h)
		other.WriteToUDPAddrPort(c.in.DatagramWithCookie(ck), h.addr())
		other.SetReadDeadline(time.Now().Add(2 * time.Second))
		buf := make([]byte, 2000)
		n, _, err := other.ReadFromUDPAddrPort(buf)
		if err != nil || n != proto.CookieReplyLen || buf[0] != proto.TypeCookieReply {
			t.Fatalf("a cookie from another port: %d bytes, %v", n, err)
		}
	})
}

func (s *Server) sessionsSnapshot() []uint32 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var l []uint32
	for id := range s.sessions {
		if id != 0 {
			l = append(l, id)
		}
	}
	return l
}

// The shared bucket and the reply cap are what the limiter promises, and the
// per-source table is neither used nor grown by Inits without mac2.
func TestUnprovenBucketsAndEviction(t *testing.T) {
	l := newLimiter()
	now := time.Now()
	n := 0
	for i := 0; i < 500; i++ {
		if l.unprovenAllow(now) {
			n++
		}
	}
	if n != 50 {
		t.Fatalf("unproven burst %d, want 50", n)
	}
	if !l.unprovenAllow(now.Add(100 * time.Millisecond)) { // 2 tokens at 20/s
		t.Fatal("unproven bucket does not refill")
	}
	if len(l.ips) != 0 {
		t.Fatal("a per-source table entry was made for an unproven Init")
	}
	r := 0
	for i := 0; i < 3000; i++ {
		if l.replyAllow(now) {
			r++
		}
	}
	if r != 1000 {
		t.Fatalf("reply burst %d, want 1000", r)
	}
	// a full table gives way to the newest source and does not refuse it
	e := newLimiter()
	for i := 0; i < maxLimitIPs; i++ {
		e.ips[netip.AddrFrom4([4]byte{10, byte(i >> 8), byte(i), 1})] = &bucket{tokens: perIPBurst, last: now.Add(time.Duration(i) * time.Microsecond)}
	}
	late := now.Add(time.Second / 100)
	newcomer := netip.MustParseAddr("192.0.2.77")
	if !e.allow(newcomer, late) {
		t.Fatal("a full table refused a new source")
	}
	if len(e.ips) != maxLimitIPs {
		t.Fatalf("table size %d", len(e.ips))
	}
	if _, ok := e.ips[netip.AddrFrom4([4]byte{10, 0, 0, 1})]; ok {
		t.Fatal("the oldest entry was not the one evicted")
	}
}

// An Init of another protocol version (v1 had no mac2) still gets its update
// answer, charged to the shared bucket: when that is empty it gets nothing.
func TestOtherVersionInitUsesTheSharedBucket(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		in, err := proto.NewInitiator(kp(t), h.ident.Public, [32]byte{}, proto.InitPayload{TimestampMs: 1, Mode: proto.ModeMember})
		if err != nil {
			t.Fatal(err)
		}
		mk := proto.MAC1Key(h.ident.Public)
		for _, n := range []int{proto.InitBodyLen, proto.InitLen} {
			d := append([]byte(nil), in.Datagram()[:n]...)
			d[1] = 1
			copy(d[proto.InitNoiseEnd:], macOf(mk, d[:proto.InitNoiseEnd])[:16])
			advance(time.Second) // the shared bucket drained below refills at 20 a second
			c := rawSocket(t)
			c.WriteToUDPAddrPort(d, h.addr())
			c.SetReadDeadline(time.Now().Add(2 * time.Second))
			buf := make([]byte, 2000)
			got, _, err := c.ReadFromUDPAddrPort(buf)
			if err != nil || got != proto.UpdateRequiredLen || buf[0] != proto.TypeUpdateRequired {
				t.Fatalf("v1 Init of %d bytes: %d bytes, %v", n, got, err)
			}
			drainUnproven(h)
			c.WriteToUDPAddrPort(d, h.addr())
			settle() // everything the server sent has arrived: what is not queued now never comes
			c.SetReadDeadline(time.Now())
			if got, _, err := c.ReadFromUDPAddrPort(buf); err == nil {
				t.Fatalf("a busy host answered an Init of another version with %d bytes", got)
			}
		}
	})
}
