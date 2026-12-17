package server

import (
	"crypto/hmac"
	"crypto/sha256"
	"math/rand"
	"net"
	"net/netip"
	"sync"
	"testing"
	"time"

	"squadvoice/internal/client"
	"squadvoice/internal/invite"
	"squadvoice/internal/proto"
	"squadvoice/internal/udpsock"
)

// rawClient speaks the wire protocol directly, so tests can do what a real
// client never would.
type rawClient struct {
	t    testing.TB
	conn *net.UDPConn
	srv  netip.AddrPort
	key  proto.Keypair
	in   *proto.Initiator
	ps   *proto.Session
	uid  uint8
}

func rawSocket(t testing.TB) *net.UDPConn {
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	// The app's buffer size: with the small system default, a test client that
	// is not scheduled for a moment loses packets a real client would keep.
	_ = c.SetReadBuffer(udpsock.ReadBufferSize)
	t.Cleanup(func() { c.Close() })
	return c
}

func newRaw(t testing.TB, srv netip.AddrPort, host proto.Keypair, key proto.Keypair, psk [32]byte, p proto.InitPayload) *rawClient {
	in, err := proto.NewInitiator(key, host.Public, psk, p)
	if err != nil {
		t.Fatal(err)
	}
	return &rawClient{t: t, conn: rawSocket(t), srv: srv, key: key, in: in}
}

func (r *rawClient) read(d time.Duration) []byte {
	r.conn.SetReadDeadline(time.Now().Add(d))
	buf := make([]byte, 2000)
	n, _, err := r.conn.ReadFromUDPAddrPort(buf)
	if err != nil {
		return nil
	}
	return buf[:n]
}

// handshake sends the Init (retransmitting) and finishes on the Response.
func (r *rawClient) handshake(wait time.Duration) bool {
	dl := time.Now().Add(wait)
	for time.Now().Before(dl) {
		r.conn.WriteToUDPAddrPort(r.in.Datagram(), r.srv)
		if d := r.read(60 * time.Millisecond); d != nil && d[0] == proto.TypeResponse {
			ps, uid, err := r.in.Finish(d)
			if err != nil {
				r.t.Fatal(err)
			}
			r.ps, r.uid = ps, uid
			return true
		}
	}
	return false
}

func (r *rawClient) send(payload []byte) {
	dg, err := r.ps.AppendData(nil, payload)
	if err != nil {
		r.t.Fatal(err)
	}
	r.conn.WriteToUDPAddrPort(dg, r.srv)
}

// drain returns the payload types received within d.
func (r *rawClient) drain(d time.Duration) map[byte]int {
	got := map[byte]int{}
	dl := time.Now().Add(d)
	for time.Now().Before(dl) {
		dg := r.read(time.Until(dl))
		if dg == nil {
			break
		}
		if pl, _, err := r.ps.Open(nil, dg); err == nil && len(pl) > 0 {
			got[pl[0]]++
		}
	}
	return got
}

func (h *host) rawInvite(t *testing.T, name string) *rawClient {
	inv, err := invite.Decode(h.invite(t, invite.Options{}))
	if err != nil {
		t.Fatal(err)
	}
	return newRaw(t, h.addr(), h.ident, kp(t), inv.Secret, proto.InitPayload{
		TimestampMs: uint64(time.Now().UnixMilli()), Mode: proto.ModeInvite, InviteID: inv.ID()})
}

func (h *host) rawMember(t testing.TB, key proto.Keypair, ts uint64) *rawClient {
	h.mem.Add(key.Public, "m", time.Now())
	return newRaw(t, h.addr(), h.ident, key, [32]byte{}, proto.InitPayload{TimestampMs: ts, Mode: proto.ModeMember})
}

func TestServerIsSilentToGarbage(t *testing.T) {
	t.Parallel()
	h := newHost(t, hostOpts{})
	probe := rawSocket(t)
	send := func(b []byte) { probe.WriteToUDPAddrPort(b, h.addr()) }
	rng := rand.New(rand.NewSource(1))

	send(nil)
	for ty := 0; ty < 256; ty++ {
		send([]byte{byte(ty)})
		b := make([]byte, 30+rng.Intn(300))
		rng.Read(b)
		b[0] = byte(ty)
		send(b)
	}
	// right shape, wrong mac1
	b := make([]byte, proto.InitLen)
	rng.Read(b)
	b[0], b[1] = proto.TypeInit, proto.Version
	send(b)
	// right mac1, garbage Noise body
	mk := proto.MAC1Key(h.ident.Public)
	m := hmac.New(sha256.New, mk[:])
	m.Write(b[:148])
	copy(b[148:], m.Sum(nil)[:16])
	send(b)
	// fully valid Init for an invite that does not exist
	var secret [32]byte
	rng.Read(secret[:])
	unk := newRaw(t, h.addr(), h.ident, kp(t), secret, proto.InitPayload{TimestampMs: 5, Mode: proto.ModeInvite, InviteID: invite.ID(secret)})
	send(unk.in.Datagram())
	// valid Init in member mode from a stranger
	str := newRaw(t, h.addr(), h.ident, kp(t), [32]byte{}, proto.InitPayload{TimestampMs: 5, Mode: proto.ModeMember})
	send(str.in.Datagram())
	// Init addressed to another host key
	other := newRaw(t, h.addr(), kp(t), kp(t), [32]byte{}, proto.InitPayload{TimestampMs: 5, Mode: proto.ModeMember})
	send(other.in.Datagram())
	// Data for unknown and for real sessions with forged contents
	d := make([]byte, 60)
	d[0] = proto.TypeData
	send(d)
	rc := h.rawInvite(t, "z")
	if !rc.handshake(2 * time.Second) {
		t.Fatal("legit handshake failed")
	}
	good, _ := rc.ps.AppendData(nil, proto.AppendPing(nil, proto.Ping{}))
	good[len(good)-1] ^= 1
	send(good)
	probe.SetReadDeadline(time.Now().Add(400 * time.Millisecond))
	if n, from, err := probe.ReadFromUDPAddrPort(make([]byte, 2000)); err == nil {
		t.Fatalf("server answered garbage with %d bytes from %v", n, from)
	}
	// and the server still works
	if len(h.srv.Users()) != 1 {
		t.Fatal("users changed")
	}
	a := newPeer(t, "A")
	h.join(t, a, false)
}

func TestWaitingRoomIsolation(t *testing.T) {
	t.Parallel()
	h := newHost(t, hostOpts{})
	rc := h.rawInvite(t, "Eve")
	if !rc.handshake(2 * time.Second) {
		t.Fatal("handshake")
	}
	opus := make([]byte, 100)
	for i := 0; i < 30; i++ {
		rc.send(proto.AppendPing(nil, proto.Ping{TimestampMs: uint64(i)}))
		rc.send(appendVoiceC2S(uint16(i), 0, opus))
		sendFrames(t, h.cli, 1, uint16(i))
	}
	got := rc.drain(500 * time.Millisecond)
	for ty := range got {
		if ty != proto.MsgPong && ty != proto.MsgStatus {
			t.Fatalf("waiting client received message type %#x", ty)
		}
	}
	if got[proto.MsgPong] == 0 || got[proto.MsgStatus] == 0 {
		t.Fatalf("waiting client should get Pong and Status: %v", got)
	}
	if n := h.voiceFrom(2); n != 0 || len(h.cli.Roster()) != 1 {
		t.Fatal("waiting client's voice or presence leaked")
	}
	if pend := h.srv.Pending(); len(pend) != 1 || pend[0].Key != rc.key.Public {
		t.Fatal("pending", pend)
	}
}

func TestReplayedInitCannotDisplaceLiveSession(t *testing.T) {
	t.Parallel()
	// Neither the unconfirmed replacement nor the live session (which only
	// sends voice now and then) may time out on a starved machine.
	h := newHost(t, hostOpts{tm: func(tm *Timings) { tm.UnconfirmedTTL, tm.SilenceTimeout = time.Minute, time.Minute }})
	key := kp(t)
	base := uint64(time.Now().UnixMilli())
	live := h.rawMember(t, key, base)
	if !live.handshake(2 * time.Second) {
		t.Fatal("handshake")
	}
	opus := make([]byte, 100)
	live.send(proto.AppendPing(nil, proto.Ping{}))
	eventually(t, 10*time.Second, "admitted", func() bool { return len(h.srv.Users()) == 2 })
	livesID := live.ps.ID
	// voiceOK sends five frames and reports whether the host heard them, polling
	// for up to wait. It returns only once all five are counted, so no frame of
	// this call can be counted during the next one (live and fresh share a uid).
	voiceOK := func(c *rawClient, seq uint16, wait time.Duration) bool {
		before := h.voiceFrom(c.uid)
		for i := 0; i < 5; i++ {
			c.send(appendVoiceC2S(seq+uint16(i), 0, opus))
		}
		for dl := time.Now().Add(wait); time.Now().Before(dl); time.Sleep(5 * time.Millisecond) {
			if h.voiceFrom(c.uid) >= before+5 {
				return true
			}
		}
		return false
	}
	const ok, refused = 10 * time.Second, 400 * time.Millisecond
	if !voiceOK(live, 1, ok) {
		t.Fatal("live session cannot send")
	}

	// 1. exact replay from another socket: cached Response at most, no effect
	thief := rawSocket(t)
	thief.WriteToUDPAddrPort(live.in.Datagram(), h.addr())
	// 2. an Init with an older timestamp is dropped without a reply
	old := newRaw(t, h.addr(), h.ident, key, [32]byte{}, proto.InitPayload{TimestampMs: base - 1000, Mode: proto.ModeMember})
	old.conn.WriteToUDPAddrPort(old.in.Datagram(), h.addr())
	if d := old.read(300 * time.Millisecond); d != nil {
		t.Fatal("stale timestamp got a reply")
	}
	if !voiceOK(live, 100, ok) || len(h.srv.Users()) != 2 {
		t.Fatal("live session disturbed by replays")
	}

	// 3. a newer Init gets a Response but replaces nothing until confirmed
	fresh := newRaw(t, h.addr(), h.ident, key, [32]byte{}, proto.InitPayload{TimestampMs: base + 1000, Mode: proto.ModeMember})
	if !fresh.handshake(2 * time.Second) {
		t.Fatal("fresh handshake")
	}
	if fresh.ps.ID == livesID || fresh.uid != live.uid {
		t.Fatal("expected a new session ID with the same user ID")
	}
	if !voiceOK(live, 200, ok) {
		t.Fatal("unconfirmed session displaced the live one")
	}
	// 4. confirming replaces the old session
	fresh.send(proto.AppendPing(nil, proto.Ping{}))
	eventually(t, 10*time.Second, "replacement", func() bool { return h.srv.lookup(livesID) == nil })
	if !voiceOK(fresh, 1, ok) || len(h.srv.Users()) != 2 {
		t.Fatal("replacement cannot send")
	}
	if voiceOK(live, 300, refused) {
		t.Fatal("replaced session still relays")
	}
}

func TestUnconfirmedSessionLimit(t *testing.T) {
	t.Parallel()
	// A TTL long enough that no slot can expire while the nine handshakes run,
	// even on a starved machine; the test then waits for the expiry itself.
	h := newHost(t, hostOpts{tm: func(tm *Timings) { tm.UnconfirmedTTL = 6 * time.Second }})
	// The limit counts people nobody approved: here guests with an invite each.
	ok := 0
	var last *rawClient
	for i := 0; i < MaxUnconfirmed; i++ {
		c := h.rawInvite(t, "guest")
		if !c.handshake(10 * time.Second) { // must succeed: wait generously
			t.Fatalf("handshake %d did not complete", i+1)
		}
		ok++
	}
	last = h.rawInvite(t, "ninth")
	if last.handshake(400 * time.Millisecond) { // must be refused: a short wait is enough
		t.Fatalf("%d handshakes completed, want %d", ok+1, MaxUnconfirmed)
	}
	// People who are approved are outside the limit: a remembered member comes in
	// while the table is full of strangers.
	m := h.rawMember(t, kp(t), uint64(time.Now().UnixMilli()))
	if !m.handshake(5 * time.Second) {
		t.Fatal("a remembered member was kept out by unconfirmed strangers")
	}
	// unconfirmed sessions expire and free their slots
	eventually(t, 20*time.Second, "slot freed", func() bool { return last.handshake(200 * time.Millisecond) })
}

func TestHandshakeLimiter(t *testing.T) {
	t.Parallel()
	l := newLimiter()
	now := time.Now()
	ip := netip.MustParseAddr("203.0.113.1")
	allowed := 0
	for i := 0; i < 50; i++ {
		if l.allow(ip, now) {
			allowed++
		}
	}
	if allowed != 10 {
		t.Fatalf("burst allowed %d, want 10", allowed)
	}
	if !l.allow(ip, now.Add(400*time.Millisecond)) { // 2 tokens refilled
		t.Fatal("no refill")
	}
	// global cap of proven Inits: many IPs share 500/s
	g := newLimiter()
	total := 0
	for i := 0; i < 800; i++ {
		if g.allow(netip.AddrFrom4([4]byte{10, 0, byte(i >> 8), byte(i)}), now) {
			total++
		}
	}
	if total != 500 {
		t.Fatalf("global burst %d, want 500", total)
	}
	// table is bounded
	b := newLimiter()
	b.global.tokens = 1e9
	for i := 0; i < maxLimitIPs+300; i++ {
		b.allow(netip.AddrFrom4([4]byte{byte(i >> 16), byte(i >> 8), byte(i), 1}), now)
	}
	if len(b.ips) > maxLimitIPs {
		t.Fatal("limiter table unbounded")
	}
}

// ---- in-test UDP proxy for loss, reordering and roaming ----

type proxy struct {
	t      testing.TB
	front  *net.UDPConn
	srv    netip.AddrPort
	mu     sync.Mutex
	up     *net.UDPConn
	client netip.AddrPort
	rng    *rand.Rand
	drop   [2]float64 // index 1: client to server, 0: server to client
	swap   [2]float64
	held   map[bool][]byte
	closed bool
}

func newProxy(t testing.TB, srv netip.AddrPort) *proxy {
	p := &proxy{t: t, front: rawSocket(t), srv: srv, rng: rand.New(rand.NewSource(7)), held: map[bool][]byte{}}
	p.roam()
	go p.fromClient()
	t.Cleanup(func() { p.mu.Lock(); p.closed = true; p.up.Close(); p.mu.Unlock() })
	return p
}

func (p *proxy) addr() netip.AddrPort {
	return p.front.LocalAddr().(*net.UDPAddr).AddrPort()
}

func (p *proxy) impair(drop, swap float64) {
	p.impairDir(true, drop, swap)
	p.impairDir(false, drop, swap)
}

// impairDir impairs one direction only (up: client to server).
func (p *proxy) impairDir(up bool, drop, swap float64) {
	i := b2i(up)
	p.mu.Lock()
	p.drop[i], p.swap[i] = drop, swap
	p.mu.Unlock()
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// roam switches the proxy's server-facing socket (a new source port).
func (p *proxy) roam() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.up != nil {
		p.up.Close()
	}
	p.up = rawSocket(p.t)
	go p.fromServer(p.up)
}

// forward applies loss and swap-reordering, then delivers via send.
func (p *proxy) forward(dir bool, d []byte, send func([]byte)) {
	p.mu.Lock()
	if p.rng.Float64() < p.drop[b2i(dir)] {
		p.mu.Unlock()
		return
	}
	if h := p.held[dir]; h != nil {
		p.held[dir] = nil
		p.mu.Unlock()
		send(d)
		send(h) // the earlier packet arrives after the later one
		return
	}
	if p.rng.Float64() < p.swap[b2i(dir)] {
		p.held[dir] = append([]byte(nil), d...)
		p.mu.Unlock()
		time.AfterFunc(20*time.Millisecond, func() {
			p.mu.Lock()
			h := p.held[dir]
			p.held[dir] = nil
			p.mu.Unlock()
			if h != nil {
				send(h)
			}
		})
		return
	}
	p.mu.Unlock()
	send(d)
}

func (p *proxy) fromClient() {
	buf := make([]byte, 2000)
	for {
		n, from, err := p.front.ReadFromUDPAddrPort(buf)
		if err != nil {
			return
		}
		p.mu.Lock()
		p.client = from
		up := p.up
		p.mu.Unlock()
		p.forward(true, buf[:n], func(b []byte) { up.WriteToUDPAddrPort(b, p.srv) })
	}
}

func (p *proxy) fromServer(up *net.UDPConn) {
	buf := make([]byte, 2000)
	for {
		n, _, err := up.ReadFromUDPAddrPort(buf)
		if err != nil {
			return
		}
		p.mu.Lock()
		to := p.client
		p.mu.Unlock()
		if to.IsValid() {
			p.forward(false, buf[:n], func(b []byte) { p.front.WriteToUDPAddrPort(b, to) })
		}
	}
}

func TestVoiceThroughLossyReorderingNetwork(t *testing.T) {
	t.Parallel()
	h := newHost(t, hostOpts{})
	px := newProxy(t, h.addr())
	a := newPeer(t, "Al")
	if err := a.ConnectInvite(retarget(t, h.invite(t, invite.Options{}), px.addr())); err != nil {
		t.Fatal(err)
	}
	pend := waitPending(t, h, 1)
	h.srv.Allow(pend[0].ID, false)
	waitState(t, a, client.StateConnected)
	hostID := h.cli.Status().UserID

	// reordering alone must not look like loss
	px.impair(0, 0.3)
	sendFrames(t, h.cli, 80, 1000)
	eventually(t, 10*time.Second, "all reordered frames", func() bool { return a.got(hostID) >= 80 })
	if got := a.got(hostID); got != 80 {
		t.Fatalf("reorder-only: received %d/80", got)
	}
	if lp, _ := a.DownLoss(); lp != 0 {
		t.Fatalf("reordering counted as %d%% loss", lp)
	}

	// 5% loss plus reordering, both directions
	px.impair(0.05, 0.2)
	base := a.got(hostID)
	const n = 200
	done := make(chan struct{})
	go func() { sendFrames(t, a.Session, n, 1); close(done) }()
	sendFrames(t, h.cli, n, 5000)
	<-done
	// The last frames may still be in flight (or held by the proxy): wait
	// until the count stops growing instead of for a fixed time.
	var prev, steady = -1, 0
	eventually(t, 10*time.Second, "received count to settle", func() bool {
		if c := a.got(hostID); c == prev {
			steady++
		} else {
			prev, steady = c, 0
		}
		return steady >= 20 // 100 ms without news
	})
	got := a.got(hostID) - base
	if got < n*85/100 || got > n {
		t.Fatalf("received %d/%d under 5%% loss", got, n)
	}
	if lp, ok := a.DownLoss(); !ok || lp < 1 || lp > 12 {
		t.Fatalf("estimated loss %d%% (known %v), expected about 5%%", lp, ok)
	}
	if up := h.voiceFrom(a.Status().UserID); up < n*85/100 {
		t.Fatalf("host heard %d/%d", up, n)
	}
	if a.State() != client.StateConnected {
		t.Fatal("session dropped under loss")
	}
}

func TestRoamingAdoptsNewAddress(t *testing.T) {
	t.Parallel()
	h := newHost(t, hostOpts{})
	px := newProxy(t, h.addr())
	a := newPeer(t, "Al")
	a.ConnectInvite(retarget(t, h.invite(t, invite.Options{}), px.addr()))
	pend := waitPending(t, h, 1)
	h.srv.Allow(pend[0].ID, false)
	waitState(t, a, client.StateConnected)
	hostID := h.cli.Status().UserID // not read from h.cli.Roster(), which may not have the host entry yet
	uid := a.Status().UserID
	px.roam()                       // the server now sees a different source port
	sendFrames(t, a.Session, 10, 1) // a packet with a higher counter moves the server's target
	eventually(t, 10*time.Second, "host hears roamed client", func() bool { return h.voiceFrom(uid) >= 10 })
	before := a.got(hostID)
	sendFrames(t, h.cli, 20, 1)
	eventually(t, 10*time.Second, "client hears host after roam", func() bool { return a.got(hostID)-before >= 20 })
	if a.State() != client.StateConnected {
		t.Fatal("roaming dropped the session")
	}
}
