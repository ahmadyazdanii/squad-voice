package server

import (
	"crypto/hmac"
	"crypto/sha256"
	"math/rand"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"

	"squadvoice/internal/client"
	"squadvoice/internal/invite"
	"squadvoice/internal/memnet"
	"squadvoice/internal/proto"
	"squadvoice/internal/udpsock"
)

// rawClient speaks the wire protocol directly, so tests can do what a real
// client never would.
type rawClient struct {
	t    testing.TB
	conn *rawConn
	srv  netip.AddrPort
	key  proto.Keypair
	in   *proto.Initiator
	ps   *proto.Session
	uid  uint8
}

func newRaw(t testing.TB, srv netip.AddrPort, host proto.Keypair, key proto.Keypair, psk [32]byte, p proto.InitPayload) *rawClient {
	in, err := proto.NewInitiator(key, host.Public, psk, p)
	if err != nil {
		t.Fatal(err)
	}
	return &rawClient{t: t, conn: rawSocket(t), srv: srv, key: key, in: in}
}

// read waits up to d for one datagram (virtual time in a bubble) and returns nil
// when none came. read(0) returns what is queued now.
func (r *rawClient) read(d time.Duration) []byte {
	r.conn.SetReadDeadline(time.Now().Add(d))
	buf := make([]byte, 2000)
	n, _, err := r.conn.ReadFromUDPAddrPort(buf)
	if err != nil {
		return nil
	}
	return buf[:n]
}

// handshake sends the Init and finishes on the Response, retransmitting every
// 60 ms for up to wait.
func (r *rawClient) handshake(wait time.Duration) bool {
	dl := time.Now().Add(wait)
	for time.Now().Before(dl) {
		r.conn.WriteToUDPAddrPort(r.in.Datagram(), r.srv)
		if r.finish(r.read(60 * time.Millisecond)) {
			return true
		}
	}
	return false
}

// tryHandshake sends the Init once and reports whether the Response came back
// by the time the bubble settled (an answer takes no virtual time).
func (r *rawClient) tryHandshake() bool {
	r.conn.WriteToUDPAddrPort(r.in.Datagram(), r.srv)
	settle()
	return r.finish(r.read(0))
}

func (r *rawClient) finish(d []byte) bool {
	if d == nil || d[0] != proto.TypeResponse {
		return false
	}
	ps, uid, err := r.in.Finish(d)
	if err != nil {
		r.t.Fatal(err)
	}
	r.ps, r.uid = ps, uid
	return true
}

func (r *rawClient) send(payload []byte) {
	dg, err := r.ps.AppendData(nil, payload)
	if err != nil {
		r.t.Fatal(err)
	}
	r.conn.WriteToUDPAddrPort(dg, r.srv)
}

// drain lets d of virtual time pass and returns the payload types received
// meanwhile (everything that is queued when it ends).
func (r *rawClient) drain(d time.Duration) map[byte]int {
	advance(d)
	got := map[byte]int{}
	for {
		dg := r.read(0)
		if dg == nil {
			return got
		}
		if pl, _, err := r.ps.Open(nil, dg); err == nil && len(pl) > 0 {
			got[pl[0]]++
		}
	}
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
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		probe := rawSocket(t)
		rec := record(t)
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
		if !rc.tryHandshake() {
			t.Fatal("legit handshake failed")
		}
		good, _ := rc.ps.AppendData(nil, proto.AppendPing(nil, proto.Ping{}))
		good[len(good)-1] ^= 1
		send(good)
		settle()
		// Every probe came from one socket: nothing at all went back to it.
		if n := len(rec.sentTo(probe.addr)); n != 0 {
			t.Fatalf("server answered garbage with %d datagrams", n)
		}
		// and the server still works
		if len(h.srv.Users()) != 1 {
			t.Fatal("users changed")
		}
		a := newPeer(t, "A")
		h.join(t, a, false)
	})
}

func TestWaitingRoomIsolation(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		rc := h.rawInvite(t, "Eve")
		if !rc.tryHandshake() {
			t.Fatal("handshake")
		}
		opus := make([]byte, 100)
		for i := 0; i < 30; i++ {
			rc.send(proto.AppendPing(nil, proto.Ping{TimestampMs: uint64(i)}))
			rc.send(appendVoiceC2S(uint16(i), 0, opus))
			sendFrames(t, h.cli, 1, uint16(i))
		}
		// long enough for the waiting room's own status message (every StatusInterval)
		got := rc.drain(h.srv.tm.StatusInterval + h.srv.tm.Tick)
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
	})
}

func TestReplayedInitCannotDisplaceLiveSession(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		key := kp(t)
		base := uint64(time.Now().UnixMilli())
		live := h.rawMember(t, key, base)
		if !live.tryHandshake() {
			t.Fatal("handshake")
		}
		opus := make([]byte, 100)
		live.send(proto.AppendPing(nil, proto.Ping{}))
		until(t, "admitted", func() bool { return len(h.srv.Users()) == 2 })
		livesID := live.ps.ID
		// voiceOK sends five frames and reports whether the host heard all of them.
		voiceOK := func(c *rawClient, seq uint16) bool {
			before := h.voiceFrom(c.uid)
			for i := 0; i < 5; i++ {
				c.send(appendVoiceC2S(seq+uint16(i), 0, opus))
			}
			settle()
			return h.voiceFrom(c.uid) == before+5
		}
		if !voiceOK(live, 1) {
			t.Fatal("live session cannot send")
		}

		// 1. exact replay from another socket: cached Response at most, no effect
		thief := rawSocket(t)
		thief.WriteToUDPAddrPort(live.in.Datagram(), h.addr())
		// 2. an Init with an older timestamp is dropped without a reply
		old := newRaw(t, h.addr(), h.ident, key, [32]byte{}, proto.InitPayload{TimestampMs: base - 1000, Mode: proto.ModeMember})
		old.conn.WriteToUDPAddrPort(old.in.Datagram(), h.addr())
		settle()
		if d := old.read(0); d != nil {
			t.Fatal("stale timestamp got a reply")
		}
		if !voiceOK(live, 100) || len(h.srv.Users()) != 2 {
			t.Fatal("live session disturbed by replays")
		}

		// 3. a newer Init gets a Response but replaces nothing until confirmed
		fresh := newRaw(t, h.addr(), h.ident, key, [32]byte{}, proto.InitPayload{TimestampMs: base + 1000, Mode: proto.ModeMember})
		if !fresh.tryHandshake() {
			t.Fatal("fresh handshake")
		}
		if fresh.ps.ID == livesID || fresh.uid != live.uid {
			t.Fatal("expected a new session ID with the same user ID")
		}
		if !voiceOK(live, 200) {
			t.Fatal("unconfirmed session displaced the live one")
		}
		// 4. confirming replaces the old session
		fresh.send(proto.AppendPing(nil, proto.Ping{}))
		until(t, "replacement", func() bool { return h.srv.lookup(livesID) == nil })
		if !voiceOK(fresh, 1) || len(h.srv.Users()) != 2 {
			t.Fatal("replacement cannot send")
		}
		if voiceOK(live, 300) {
			t.Fatal("replaced session still relays")
		}
	})
}

func TestUnconfirmedSessionLimit(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		ttl := h.srv.tm.UnconfirmedTTL
		// The limit counts people nobody approved: here guests with an invite each.
		for i := 0; i < MaxUnconfirmed; i++ {
			c := h.rawInvite(t, "guest")
			if !c.tryHandshake() {
				t.Fatalf("handshake %d did not complete", i+1)
			}
		}
		last := h.rawInvite(t, "ninth")
		if last.tryHandshake() {
			t.Fatalf("%d handshakes completed, want %d", MaxUnconfirmed+1, MaxUnconfirmed)
		}
		// People who are approved are outside the limit: a remembered member comes in
		// while the table is full of strangers.
		m := h.rawMember(t, kp(t), uint64(time.Now().UnixMilli()))
		if !m.tryHandshake() {
			t.Fatal("a remembered member was kept out by unconfirmed strangers")
		}
		// Unconfirmed sessions expire and free their slots: still full just before
		// the TTL, free right after it (expiry runs every Tick).
		advance(ttl - 500*time.Millisecond)
		if last.tryHandshake() {
			t.Fatal("a slot was freed before the TTL")
		}
		advance(time.Second + h.srv.tm.Tick)
		if !last.tryHandshake() {
			t.Fatal("no slot freed after the TTL")
		}
	})
}

func TestHandshakeLimiter(t *testing.T) {
	l := newLimiter()
	now := time.Unix(1_000_000, 0)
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

// roamer is a middlebox between a client and the server (a NAT): it forwards
// both ways, and roam() moves its server side to a new address, as a phone does
// when it leaves wifi for mobile data. Loss and reordering are not its job: they
// are memnet link rules.
type roamer struct {
	t      testing.TB
	l      *lab
	front  *rawConn
	srv    netip.AddrPort
	client atomic.Pointer[netip.AddrPort]
	up     atomic.Pointer[rawConn]
}

func newRoamer(t testing.TB, srv netip.AddrPort) *roamer {
	r := &roamer{t: t, l: labOf(t), front: rawSocket(t), srv: srv}
	r.roam()
	go func() {
		buf := make([]byte, 2000)
		for {
			n, from, err := r.front.ReadFromUDPAddrPort(buf)
			if err != nil {
				return
			}
			r.client.Store(&from)
			r.up.Load().WriteToUDPAddrPort(buf[:n], srv)
		}
	}()
	return r
}

func (r *roamer) addr() netip.AddrPort { return r.front.addr }

// roam gives the server side a new socket on a new host: a new source address.
func (r *roamer) roam() {
	up := rawSocket(r.t)
	if old := r.up.Swap(up); old != nil {
		old.Close()
	}
	go func() {
		buf := make([]byte, 2000)
		for {
			n, _, err := up.ReadFromUDPAddrPort(buf)
			if err != nil {
				return
			}
			if to := r.client.Load(); to != nil {
				r.front.WriteToUDPAddrPort(buf[:n], *to)
			}
		}
	}()
}

// setLinks sets the loss and jitter (reordering) of the path between a device and
// the server: up is device to server, down the other way.
func setLinks(t testing.TB, dev udpsock.Network, srv netip.Addr, up, down memnet.Link) {
	nw := labOf(t).nw
	ip := dev.(*memnet.Host).IP()
	nw.SetLink(ip, srv, up)
	nw.SetLink(srv, ip, down)
}

func TestVoiceThroughLossyReorderingNetwork(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		dev := device(t)
		a := newPeerNet(t, "Al", kp(t), nil, dev)
		h.join(t, a, false)
		hostID := h.cli.Status().UserID

		// reordering alone must not look like loss: every datagram is delayed by a
		// random 0-30 ms, so frames 12 ms apart overtake each other
		reorder := memnet.Link{Jitter: 30 * time.Millisecond}
		setLinks(t, dev, h.addr().Addr(), reorder, reorder)
		sendFrames(t, h.cli, 80, 1000)
		advance(time.Second)
		if got := a.got(hostID); got != 80 {
			t.Fatalf("reorder-only: received %d/80", got)
		}
		if lp, _ := a.DownLoss(); lp != 0 {
			t.Fatalf("reordering counted as %d%% loss", lp)
		}

		// 5% loss plus reordering, both directions
		lossy := memnet.Link{Loss: 0.05, Jitter: 20 * time.Millisecond}
		setLinks(t, dev, h.addr().Addr(), lossy, lossy)
		base := a.got(hostID)
		const n = 200
		wait := bgFrames(t, a.Session, n, 1)
		sendFrames(t, h.cli, n, 5000)
		wait()
		advance(time.Second)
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
	})
}

func TestRoamingAdoptsNewAddress(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		px := newRoamer(t, h.addr())
		a := newPeer(t, "Al")
		a.ConnectInvite(retarget(t, h.invite(t, invite.Options{}), px.addr()))
		pend := waitPending(t, h, 1)
		h.srv.Allow(pend[0].ID, false)
		waitState(t, a, client.StateConnected)
		hostID := h.cli.Status().UserID // not read from h.cli.Roster(), which may not have the host entry yet
		uid := a.Status().UserID
		px.roam()                       // the server now sees a different source address
		sendFrames(t, a.Session, 10, 1) // a packet with a higher counter moves the server's target
		settle()
		if n := h.voiceFrom(uid); n != 10 {
			t.Fatalf("host heard %d of 10 frames of the roamed client", n)
		}
		before := a.got(hostID)
		sendFrames(t, h.cli, 20, 1)
		settle()
		if n := a.got(hostID) - before; n != 20 {
			t.Fatalf("client heard %d of 20 frames after the roam", n)
		}
		if a.State() != client.StateConnected {
			t.Fatal("roaming dropped the session")
		}
	})
}
