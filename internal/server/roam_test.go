package server

import (
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"squadvoice/internal/client"
	"squadvoice/internal/invite"
	"squadvoice/internal/proto"
)

// thirdParty is a socket that receives what the forwarder sends to an address a
// viewer's session was moved to, and counts it by payload type. With answer it
// behaves like a real client: it echoes the newest roaming token in a Ping at
// once. Without, it is someone who never asked for anything and says nothing.
type thirdParty struct {
	conn   *rawConn
	ps     *proto.Session
	mu     sync.Mutex
	types  map[byte]int
	firstV time.Time // first video datagram
	answer bool
	srv    *host
	closed atomic.Bool
}

func newThirdParty(t *testing.T, h *host, viewer *sclient, answer bool) *thirdParty {
	p := &thirdParty{conn: rawSocket(t), ps: viewer.ps, types: map[byte]int{}, answer: answer, srv: h}
	go func() {
		buf := make([]byte, 2000)
		for {
			n, _, err := p.conn.ReadFromUDPAddrPort(buf)
			if err != nil {
				return
			}
			pl, _, err := p.ps.Open(nil, buf[:n])
			if err != nil || len(pl) == 0 {
				continue
			}
			p.mu.Lock()
			p.types[pl[0]]++
			if pl[0] == proto.MsgVideoS2C && p.firstV.IsZero() {
				p.firstV = time.Now()
			}
			p.mu.Unlock()
			if _, tok, err := proto.ParsePong(pl); err == nil && p.answer {
				p.ping(tok)
			}
		}
	}()
	return p
}

func (p *thirdParty) ping(echo [proto.TokenLen]byte) {
	dg, err := p.ps.AppendData(nil, proto.AppendPing(nil, proto.Ping{TimestampMs: uint64(time.Now().UnixMilli()), Echo: echo}))
	if err == nil {
		p.conn.WriteToUDPAddrPort(dg, p.srv.addr())
	}
}

func (p *thirdParty) count(ty byte) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.types[ty]
}

// shareRoom is a sharer who sends video and a viewer who watches it.
func shareRoom(t *testing.T, h *host) (sharer, viewer *sclient) {
	sharer, viewer = h.shareMember(t), h.shareMember(t)
	sharer.startShare(t, h, 4)
	viewer.watch(t, h, sharer)
	for seq := uint16(1); seq <= 3; seq++ {
		sharer.sendVideo(4, seq, 400, proto.VideoKeyframe)
	}
	settled(t, "video at the viewer", func() bool { return len(viewer.videoSeqs(false)) >= 3 })
	return sharer, viewer
}

// pump sends video from sharer every 20 ms until stop is closed.
func pump(sharer *sclient, stop <-chan struct{}) (done func()) {
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for seq := uint16(100); ; seq++ {
			select {
			case <-stop:
				return
			case <-time.After(20 * time.Millisecond):
			}
			sharer.sendVideo(4, seq, 400, proto.VideoKeyframe)
		}
	}()
	return wg.Wait
}

// A member who holds valid keys can make the forwarder move its session to any
// address by sending a packet that claims it. The share it watches must not
// follow to an address that has not shown that it receives, and the address it
// left gets nothing either; voice and control traffic still do.
func TestRoamingCannotSendAShareToAThirdParty(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		sharer, viewer := shareRoom(t, h)
		viewer.halt() // its own socket falls silent: from now on only the "attacker" speaks
		advance(60 * time.Millisecond)
		third := newThirdParty(t, h, viewer, false)
		viewer.clear()
		stop := make(chan struct{})
		wait := pump(sharer, stop)
		// the attacker keeps the session alive with pings from the third party's address
		for i := 0; i < 12; i++ {
			third.ping([proto.TokenLen]byte{}) // it cannot know the token: the Pong goes to the third party
			advance(100 * time.Millisecond)
		}
		close(stop)
		wait()
		if got := third.count(proto.MsgVideoS2C); got != 0 {
			t.Fatalf("%d video datagrams reached an address that never answered", got)
		}
		if n := viewer.count(proto.MsgVideoS2C); n != 0 {
			t.Fatalf("the address the session left got %d video datagrams", n)
		}
		if third.count(proto.MsgPong) == 0 {
			t.Fatal("control traffic does not reach the new address")
		}
		// A guess is not an answer: nothing but the current token proves the address.
		for _, g := range [][proto.TokenLen]byte{{}, {1, 2, 3, 4, 5, 6, 7, 8}} {
			third.ping(g)
		}
		advance(200 * time.Millisecond)
		if h.sessOf(t, viewer.uid).proven.Load() {
			t.Fatal("a wrong token proved the address")
		}
	})
}

// A real change of address (the client answers the forwarder's notice with a
// Ping that echoes the token) interrupts the share for about one round trip.
func TestRoamingWithAnswerResumesTheShare(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		sharer, viewer := shareRoom(t, h)
		viewer.halt()
		advance(60 * time.Millisecond)
		third := newThirdParty(t, h, viewer, true)
		stop := make(chan struct{})
		wait := pump(sharer, stop)
		defer func() { close(stop); wait() }()
		start := time.Now()
		// the first packet from the new address is a voice frame: it asks for no answer, so
		// only the forwarder's notice can tell the client about its new token
		dg, err := viewer.ps.AppendData(nil, appendVoiceC2S(1, 0, make([]byte, 40)))
		if err != nil {
			t.Fatal(err)
		}
		third.conn.WriteToUDPAddrPort(dg, h.addr())
		settled(t, "video at the new address", func() bool { return third.count(proto.MsgVideoS2C) > 0 })
		third.mu.Lock()
		first := third.firstV.Sub(start)
		third.mu.Unlock()
		if first > 400*time.Millisecond {
			t.Fatalf("the share resumed after %v: it must take about one round trip, not wait for the next ping", first)
		}
		if !h.sessOf(t, viewer.uid).proven.Load() {
			t.Fatal("the answered address is not proven")
		}
	})
}

// A real client that changes its address answers the notice at once: with a
// ping interval of 3 s the address is proven well within one.
func TestClientAnswersANewTokenAtOnce(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		px := newRoamer(t, h.addr())
		tm := client.Timings{PingInterval: 3 * time.Second, SilenceTimeout: 10 * time.Second}
		a := newClient(t, client.Config{Key: kp(t), Name: "Al", Timings: tm, Bind4: "0.0.0.0:0", Network: device(t)})
		t.Cleanup(a.Close)
		a.ConnectInvite(retarget(t, h.invite(t, invite.Options{}), px.addr()))
		pend := waitPending(t, h, 1)
		h.srv.Allow(pend[0].ID, false)
		waitState(t, a, client.StateConnected)
		sc := h.sessOf(t, a.Status().UserID)
		until(t, "the first address is proven", func() bool { return sc.proven.Load() })
		before := sc.token()
		px.roam() // the server now sees another source address
		start := time.Now()
		for i := 0; sc.token() == before && time.Since(start) < 2*time.Second; i++ {
			_ = a.SendVoice(uint16(i), 0, []byte{1}) // a packet with a higher counter moves the server's target
			advance(10 * time.Millisecond)
		}
		if sc.token() == before {
			t.Fatal("the session did not move")
		}
		until(t, "the new address is proven", func() bool { return sc.proven.Load() })
		if d := time.Since(start); d > 1500*time.Millisecond {
			t.Fatalf("proven after %v with a 3 s ping interval: the client must answer at once", d)
		}
	})
}

func TestRoamStateRules(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		a := h.shareMember(t)
		sc := h.sessOf(t, a.uid)
		ep := sc.loc.Load()
		if !sc.proven.Load() {
			t.Fatal("the address a session was confirmed on counts as proven")
		}
		zero := [proto.TokenLen]byte{}
		if sc.token() == zero {
			t.Fatal("a zero token would be matched by a client that has seen none")
		}
		other := *ep
		other.addr = netipWithPort(ep.addr, ep.addr.Port()+1)
		sc.roamed(&other)
		if sc.proven.Load() {
			t.Fatal("a new address starts unproven")
		}
		tok := sc.token()
		sc.echoed(other.addr, zero)
		sc.echoed(other.addr, [proto.TokenLen]byte{9, 9})
		sc.echoed(ep.addr, tok) // the right token, from the address that was left
		if sc.proven.Load() {
			t.Fatal("proof from a wrong token or the wrong address was accepted")
		}
		sc.echoed(other.addr, tok)
		if !sc.proven.Load() {
			t.Fatal("the right token from the new address was refused")
		}
		// moving again makes a new token: the old one proves nothing
		third := other
		third.addr = netipWithPort(ep.addr, ep.addr.Port()+2)
		sc.roamed(&third)
		if sc.token() == tok {
			t.Fatal("the token was not renewed")
		}
		sc.echoed(third.addr, tok)
		if sc.proven.Load() {
			t.Fatal("an old token proved a new address")
		}
	})
}

func netipWithPort(a netip.AddrPort, p uint16) netip.AddrPort { return netip.AddrPortFrom(a.Addr(), p) }
