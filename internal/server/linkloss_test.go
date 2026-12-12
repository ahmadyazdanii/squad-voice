package server

import (
	"testing"
	"time"

	"squadvoice/internal/client"
	"squadvoice/internal/invite"
	"squadvoice/internal/proto"
)

// rosterLoss returns what the host's own client sees as user uid's loss.
func rosterLoss(h *host, uid uint8) (int, bool) {
	for _, e := range h.cli.Roster() {
		if e.ID == uid {
			return int(e.Loss), true
		}
	}
	return 0, false
}

// bgFrames sends frames in the background; call the result to wait for them.
func bgFrames(t *testing.T, c *client.Session, n int, start uint16) (wait func()) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		opus := make([]byte, 100)
		for i := 0; i < n; i++ {
			_ = c.SendVoice(start+uint16(i), 0, opus)
			time.Sleep(12 * time.Millisecond)
		}
	}()
	return func() { <-done }
}

// waitRosters waits until every session lists n users.
func waitRosters(t *testing.T, n int, cs ...*client.Session) {
	t.Helper()
	eventually(t, 5*time.Second, "rosters", func() bool {
		for _, c := range cs {
			if len(c.Roster()) != n {
				return false
			}
		}
		return true
	})
}

// joinVia connects p through a proxy in front of the host and admits it.
func (h *host) joinVia(t *testing.T, p *peer, px *proxy) {
	t.Helper()
	if err := p.ConnectInvite(retarget(t, h.invite(t, invite.Options{}), px.addr())); err != nil {
		t.Fatal(err)
	}
	pend := waitPending(t, h, 1)
	if err := h.srv.Allow(pend[0].ID, false); err != nil {
		t.Fatal(err)
	}
	waitState(t, p, client.StateConnected)
}

func lossOf(t *testing.T, observer *client.Session, uid uint8) int {
	t.Helper()
	for _, e := range observer.Roster() {
		if e.ID == uid {
			return int(e.Loss)
		}
	}
	t.Fatalf("user %d not in roster", uid)
	return 0
}

// A bad uplink shows only on its owner; nobody else, including the host, gets
// a loss figure for it.
func TestUplinkLossShowsOnlyOnTheAffectedPerson(t *testing.T) {
	t.Parallel()
	h := newHost(t, hostOpts{})
	pa, pb := newProxy(t, h.addr()), newProxy(t, h.addr())
	a, b := newPeer(t, "Al"), newPeer(t, "Bo")
	h.joinVia(t, a, pa)
	h.joinVia(t, b, pb)
	hostID := h.cli.Status().UserID
	aid, bid := a.Status().UserID, b.Status().UserID
	waitRosters(t, 3, h.cli, a.Session, b.Session)

	pa.impairDir(true, 0.25, 0) // only Al's upload is bad
	wa := bgFrames(t, a.Session, 150, 1)
	sendFrames(t, b.Session, 150, 1)
	wa()
	time.Sleep(slow(300 * time.Millisecond)) // let the link figures reach everyone

	for _, obs := range []*client.Session{h.cli, a.Session, b.Session} {
		if la := lossOf(t, obs, aid); la < 12 || la > 40 {
			t.Fatalf("Al's roster loss %d%%, want about 25%%", la)
		}
		for _, id := range []uint8{bid, hostID} {
			if l := lossOf(t, obs, id); l != 0 {
				t.Fatalf("user %d shows %d%% loss because of Al's link", id, l)
			}
		}
	}
	// Al's client is told about its own uplink and measures its own downlink.
	st := a.Status()
	if st.UpLossPct < 12 || st.UpLossPct > 40 || st.DownLossPct != 0 {
		t.Fatalf("Al's own view: up %d%% down %d%%", st.UpLossPct, st.DownLossPct)
	}
	// The host's own client sees loopback: nothing.
	hs := h.cli.Status()
	if hs.UpLossPct != 0 || hs.DownLossPct != 0 {
		t.Fatalf("host over loopback: up %d%% down %d%%", hs.UpLossPct, hs.DownLossPct)
	}
}

// Loss on the way down is measured by the receiving client, reported in its
// ping, and shown for that person only.
func TestDownlinkLossShowsOnlyOnTheAffectedPerson(t *testing.T) {
	t.Parallel()
	h := newHost(t, hostOpts{})
	pa := newProxy(t, h.addr())
	a, b := newPeer(t, "Al"), newPeer(t, "Bo")
	h.joinVia(t, a, pa)
	h.join(t, b, false)
	hostID := h.cli.Status().UserID
	aid, bid := a.Status().UserID, b.Status().UserID
	waitRosters(t, 3, h.cli, a.Session, b.Session)

	pa.impairDir(false, 0.3, 0) // only what Al receives is bad
	wait := bgFrames(t, h.cli, 150, 1)
	defer wait()
	eventually(t, 10*time.Second, "Al's downlink loss reaches everyone", func() bool {
		l := lossOf(t, b.Session, aid)
		return l >= 15 && l <= 45 && lossOf(t, h.cli, aid) >= 15 && a.Status().UpLossPct == 0
	})
	if l := lossOf(t, b.Session, bid); l != 0 {
		t.Fatalf("Bo shows %d%%", l)
	}
	if l := lossOf(t, b.Session, hostID); l != 0 {
		t.Fatalf("host shows %d%%", l)
	}
	st := a.Status()
	if st.DownLossPct < 15 || st.UpLossPct != 0 {
		t.Fatalf("Al's own view: up %d%% down %d%%", st.UpLossPct, st.DownLossPct)
	}
}

// Frames the server deliberately does not forward (deafened listener, muted
// speaker, server-muted speaker) are not loss for anybody.
func TestDeliberatelyDroppedVoiceIsNotLoss(t *testing.T) {
	t.Parallel()
	h := newHost(t, hostOpts{})
	a, b := newPeer(t, "Al"), newPeer(t, "Bo")
	h.join(t, a, false)
	h.join(t, b, false)
	aid, bid := a.Status().UserID, b.Status().UserID
	waitRosters(t, 3, h.cli, a.Session, b.Session)
	allZero := func(what string) {
		t.Helper()
		time.Sleep(slow(250 * time.Millisecond)) // let the figures settle
		for _, id := range []uint8{aid, bid, h.cli.Status().UserID} {
			for _, obs := range []*client.Session{h.cli, a.Session, b.Session} {
				if l := lossOf(t, obs, id); l != 0 {
					t.Fatalf("%s: user %d shows %d%% loss", what, id, l)
				}
			}
		}
		for _, c := range []*client.Session{h.cli, a.Session, b.Session} {
			if st := c.Status(); st.UpLossPct != 0 || st.DownLossPct != 0 {
				t.Fatalf("%s: own view up %d%% down %d%%", what, st.UpLossPct, st.DownLossPct)
			}
		}
	}
	// Bo is deafened while Al and the host talk, then undeafens.
	b.SetState(false, true)
	eventually(t, 2*time.Second, "deafen", func() bool {
		for _, e := range h.cli.Roster() {
			if e.ID == bid && e.Flags&proto.FlagDeafened != 0 {
				return true
			}
		}
		return false
	})
	w1 := bgFrames(t, h.cli, 60, 1)
	sendFrames(t, a.Session, 60, 1)
	w1()
	allZero("deafened")
	b.SetState(false, false)
	w2 := bgFrames(t, h.cli, 60, 100)
	sendFrames(t, a.Session, 60, 100)
	w2()
	allZero("after undeafen")
	if b.got(aid) < 40 {
		t.Fatalf("Bo heard %d of Al's frames after undeafening", b.got(aid))
	}
	// Server-muted Al talks into the void.
	if err := h.srv.SetServerMuted(aid, true); err != nil {
		t.Fatal(err)
	}
	time.Sleep(slow(150 * time.Millisecond)) // let the mute reach the server
	sendFrames(t, a.Session, 60, 300)
	allZero("server muted")
	// Al muted himself: the client sends no voice at all.
	h.srv.SetServerMuted(aid, false)
	a.SetState(true, false)
	time.Sleep(slow(300 * time.Millisecond)) // let the state reach the server
	allZero("self muted")
}

// With a quiet room (pings and rosters only) the figure still works, and
// reordering is not loss.
func TestQuietSessionAndReorderingAreNotLoss(t *testing.T) {
	t.Parallel()
	h := newHost(t, hostOpts{})
	px := newProxy(t, h.addr())
	a := newPeer(t, "Al")
	h.joinVia(t, a, px)
	aid := a.Status().UserID
	eventually(t, 5*time.Second, "figures known on a quiet link", func() bool {
		st := a.Status()
		return st.UpLossPct == 0 && st.DownLossPct == 0
	})
	px.impair(0, 0.3) // reorder both ways, ping and roster traffic only
	sendFrames(t, h.cli, 100, 1)
	time.Sleep(slow(200 * time.Millisecond)) // let the reordered traffic arrive
	px.impair(0, 0)
	time.Sleep(100 * time.Millisecond)
	for i := 0; i < 5; i++ {
		if l := lossOf(t, h.cli, aid); l != 0 {
			t.Fatalf("reordering counted as %d%% loss", l)
		}
		if st := a.Status(); st.UpLossPct != 0 || st.DownLossPct != 0 {
			t.Fatalf("own view up %d%% down %d%%", st.UpLossPct, st.DownLossPct)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// v1.0.0 clients put an old-style (per-sender sequence) figure in their ping,
// which is wrong for their own link; the server must not use it. They keep
// working, and ignore the new LinkStats message.
func TestV100ClientLossFieldIsIgnored(t *testing.T) {
	t.Parallel()
	h := newHost(t, hostOpts{})
	r := h.rawInvite(t, "Old")
	if !r.handshake(3 * time.Second) {
		t.Fatal("no handshake")
	}
	r.send(proto.AppendPing(nil, proto.Ping{TimestampMs: 1}))
	pend := waitPending(t, h, 1)
	h.srv.Allow(pend[0].ID, false)
	ping := func(state byte, loss uint8) {
		for i := 0; i < 15; i++ {
			r.send(proto.AppendPing(nil, proto.Ping{TimestampMs: uint64(i + 2), State: state, RTTMs: 9, LossPercent: loss}))
			time.Sleep(10 * time.Millisecond)
		}
	}
	ping(0, 60) // v1.0.0 layout: bit 2 clear
	time.Sleep(300 * time.Millisecond)
	if l := lossOf(t, h.cli, r.uid); l != 0 {
		t.Fatalf("an old client's own figure was used: %d%%", l)
	}
	ping(proto.PingLinkLoss, 33)
	eventually(t, 2*time.Second, "new-style downlink figure", func() bool { return lossOf(t, h.cli, r.uid) == 33 })
	types := r.drain(slow(400 * time.Millisecond)) // must see both types: a lower bound
	if types[proto.MsgLinkStats] == 0 || types[proto.MsgRoster] == 0 {
		t.Fatalf("raw client got %v", types)
	}
	// The server sends nothing of the new kind to a client that has not been admitted.
	h2 := newHost(t, hostOpts{})
	w := h2.rawInvite(t, "Waiting")
	if !w.handshake(3 * time.Second) {
		t.Fatal("no handshake")
	}
	w.send(proto.AppendPing(nil, proto.Ping{TimestampMs: 1}))
	if got := w.drain(500 * time.Millisecond); got[proto.MsgLinkStats] != 0 || got[proto.MsgRoster] != 0 {
		t.Fatalf("waiting client got %v", got)
	}
}

func TestVoiceBurstAndQosNotify(t *testing.T) {
	var v voiceLimiter
	now := time.Now().UnixNano()
	n := 0
	for i := 0; i < 200; i++ {
		if v.allow(now) {
			n++
		}
	}
	if n != 50 {
		t.Fatalf("burst allows %d voice packets, want 50", n)
	}
	// 100 packets/s afterwards: one more frame 10 ms later
	if !v.allow(now + int64(10*time.Millisecond)) {
		t.Fatal("no token after 10 ms")
	}
	// the QoS queue never blocks the voice path, even when full and unread
	s := &Server{qosQ: make(chan *sess, 2)}
	sc := &sess{}
	allocs := testing.AllocsPerRun(100, func() { s.qosNotify(sc) })
	if allocs != 0 {
		t.Fatalf("qosNotify allocates %v", allocs)
	}
	if len(s.qosQ) != 2 {
		t.Fatal(len(s.qosQ))
	}
}
