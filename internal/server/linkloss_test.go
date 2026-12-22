package server

import (
	"testing"
	"time"

	"squadvoice/internal/client"
	"squadvoice/internal/memnet"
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
	until(t, "rosters", func() bool {
		for _, c := range cs {
			if len(c.Roster()) != n {
				return false
			}
		}
		return true
	})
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

// settleLoss lets virtual time pass until every observer's roster and every own
// view has had the chance to carry a new loss figure: a roster that only
// changed in its values goes out after RosterChangeInterval (at most
// RosterInterval), the client reports its downlink with every ping, and the
// server tells the client its uplink every LinkStatsInterval.
func settleLoss(h *host) {
	tm := h.srv.tm
	advance(tm.RosterInterval + tm.LinkStatsInterval + 2*tm.Tick)
}

// A bad uplink shows only on its owner; nobody else, including the host, gets
// a loss figure for it.
func TestUplinkLossShowsOnlyOnTheAffectedPerson(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		devA := device(t).(*memnet.Host)
		a, b := newPeerNet(t, "Al", kp(t), nil, devA), newPeer(t, "Bo")
		h.join(t, a, false)
		h.join(t, b, false)
		hostID := h.cli.Status().UserID
		aid, bid := a.Status().UserID, b.Status().UserID
		waitRosters(t, 3, h.cli, a.Session, b.Session)

		// only Al's upload is bad
		setLinks(t, devA, h.addr().Addr(), memnet.Link{Loss: 0.25}, memnet.Link{})
		wa := bgFrames(t, a.Session, 150, 1)
		sendFrames(t, b.Session, 150, 1)
		wa()
		settleLoss(h)

		if l := srvLoss(h, aid); l < 12 || l > 40 {
			t.Fatalf("the server's own figure for Al: %d%%, want about 25%%", l)
		}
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
	})
}

// Loss on the way down is measured by the receiving client, reported in its
// ping, and shown for that person only.
func TestDownlinkLossShowsOnlyOnTheAffectedPerson(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		devA := device(t).(*memnet.Host)
		a, b := newPeerNet(t, "Al", kp(t), nil, devA), newPeer(t, "Bo")
		h.join(t, a, false)
		h.join(t, b, false)
		hostID := h.cli.Status().UserID
		aid, bid := a.Status().UserID, b.Status().UserID
		waitRosters(t, 3, h.cli, a.Session, b.Session)

		// only what Al receives is bad
		setLinks(t, devA, h.addr().Addr(), memnet.Link{}, memnet.Link{Loss: 0.3})
		// Al talks too, so that the server has enough traffic to know its uplink is clean.
		wait, waitA := bgFrames(t, h.cli, 150, 1), bgFrames(t, a.Session, 150, 1)
		wait()
		waitA()
		settleLoss(h)
		if l := lossOf(t, b.Session, aid); l < 15 || l > 45 {
			t.Fatalf("Al's downlink loss as Bo sees it: %d%%, want about 30%%", l)
		}
		if l := lossOf(t, h.cli, aid); l < 15 || l > 45 {
			t.Fatalf("Al's downlink loss as the host sees it: %d%%, want about 30%%", l)
		}
		// UpLossPct is -1 while the server has too little traffic to know: not loss.
		if st := a.Status(); st.UpLossPct > 0 || st.DownLossPct < 15 || st.DownLossPct > 45 {
			t.Fatalf("Al's own view: up %d%% down %d%%", st.UpLossPct, st.DownLossPct)
		}
		if l := lossOf(t, b.Session, bid); l != 0 {
			t.Fatalf("Bo shows %d%%", l)
		}
		if l := lossOf(t, b.Session, hostID); l != 0 {
			t.Fatalf("host shows %d%%", l)
		}
	})
}

// Frames the server deliberately does not forward (deafened listener, muted
// speaker, server-muted speaker) are not loss for anybody.
func TestDeliberatelyDroppedVoiceIsNotLoss(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		a, b := newPeer(t, "Al"), newPeer(t, "Bo")
		h.join(t, a, false)
		h.join(t, b, false)
		aid, bid := a.Status().UserID, b.Status().UserID
		waitRosters(t, 3, h.cli, a.Session, b.Session)
		allZero := func(what string) {
			t.Helper()
			settleLoss(h)
			for _, id := range []uint8{aid, bid, h.cli.Status().UserID} {
				for _, obs := range []*client.Session{h.cli, a.Session, b.Session} {
					if l := lossOf(t, obs, id); l != 0 {
						t.Fatalf("%s: user %d shows %d%% loss", what, id, l)
					}
				}
				if l := srvLoss(h, id); l != 0 {
					t.Fatalf("%s: the server shows %d%% loss for user %d", what, l, id)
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
		advance(time.Second)
		until(t, "deafen", func() bool {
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
		advance(time.Second)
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
		advance(150 * time.Millisecond)
		before := h.voiceFrom(aid)
		sendFrames(t, a.Session, 60, 300)
		if h.voiceFrom(aid) != before {
			t.Fatal("the server relayed the voice of a server-muted user")
		}
		allZero("server muted")
		// Al muted himself: the client sends no voice at all.
		h.srv.SetServerMuted(aid, false)
		a.SetState(true, false)
		advance(300 * time.Millisecond)
		allZero("self muted")
	})
}

// With a quiet room (pings and rosters only) the figure still works, and
// reordering is not loss.
func TestQuietSessionAndReorderingAreNotLoss(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		dev := device(t).(*memnet.Host)
		a := newPeerNet(t, "Al", kp(t), nil, dev)
		h.join(t, a, false)
		aid := a.Status().UserID
		advanceUntil(t, 2*h.srv.tm.LinkStatsInterval, 100*time.Millisecond, "figures known on a quiet link", func() bool {
			st := a.Status()
			return st.UpLossPct == 0 && st.DownLossPct == 0
		})
		// reorder both ways (every datagram delayed by 0-30 ms), ping and roster traffic and voice
		reorder := memnet.Link{Jitter: 30 * time.Millisecond}
		setLinks(t, dev, h.addr().Addr(), reorder, reorder)
		sendFrames(t, h.cli, 100, 1)
		advance(h.srv.tm.RosterInterval)
		setLinks(t, dev, h.addr().Addr(), memnet.Link{}, memnet.Link{})
		advance(h.srv.tm.RosterInterval + h.srv.tm.LinkStatsInterval)
		if l := lossOf(t, h.cli, aid); l != 0 {
			t.Fatalf("reordering counted as %d%% loss", l)
		}
		if l := srvLoss(h, aid); l != 0 {
			t.Fatalf("the server counted reordering as %d%% loss", l)
		}
		if st := a.Status(); st.UpLossPct != 0 || st.DownLossPct != 0 {
			t.Fatalf("own view up %d%% down %d%%", st.UpLossPct, st.DownLossPct)
		}
	})
}

// v1.0.0 clients put an old-style (per-sender sequence) figure in their ping,
// which is wrong for their own link; the server must not use it. They keep
// working, and ignore the new LinkStats message.
func TestV100ClientLossFieldIsIgnored(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		r := h.rawInvite(t, "Old")
		if !r.tryHandshake() {
			t.Fatal("no handshake")
		}
		r.send(proto.AppendPing(nil, proto.Ping{TimestampMs: 1}))
		pend := waitPending(t, h, 1)
		h.srv.Allow(pend[0].ID, false)
		ping := func(state byte, loss uint8) {
			for i := 0; i < 15; i++ {
				r.send(proto.AppendPing(nil, proto.Ping{TimestampMs: uint64(i + 2), State: state, RTTMs: 9, LossPercent: loss}))
				advance(10 * time.Millisecond)
			}
		}
		ping(0, 60) // v1.0.0 layout: bit 2 clear
		if l := srvLoss(h, r.uid); l != 0 {
			t.Fatalf("an old client's own figure was used: %d%%", l)
		}
		ping(proto.PingLinkLoss, 33)
		if l := srvLoss(h, r.uid); l != 33 {
			t.Fatalf("new-style downlink figure: server shows %d%%, want 33", l)
		}
		types := r.drain(h.srv.tm.LinkStatsInterval + h.srv.tm.Tick)
		if types[proto.MsgLinkStats] == 0 || types[proto.MsgRoster] == 0 {
			t.Fatalf("raw client got %v", types)
		}
		// The server sends nothing of the new kind to a client that has not been admitted.
		h2 := newHost(t, hostOpts{})
		w := h2.rawInvite(t, "Waiting")
		if !w.tryHandshake() {
			t.Fatal("no handshake")
		}
		w.send(proto.AppendPing(nil, proto.Ping{TimestampMs: 1}))
		if got := w.drain(h2.srv.tm.RosterInterval + h2.srv.tm.Tick); got[proto.MsgLinkStats] != 0 || got[proto.MsgRoster] != 0 {
			t.Fatalf("waiting client got %v", got)
		}
	})
}

// The loss shown for a user is the worse of the uplink the server measures and
// the downlink the client reports, capped at 100, and a client that reports
// nothing counts by its uplink alone.
func TestLinkLossIsTheWorseOfBothDirections(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	sc := &sess{}
	if l := sc.linkLoss(now); l != 0 {
		t.Fatalf("nothing known: %d", l)
	}
	sc.setDownLoss(33)
	if l := sc.linkLoss(now); l != 33 {
		t.Fatalf("reported downlink 33: %d", l)
	}
	sc.setDownLoss(0)
	if l := sc.linkLoss(now); l != 0 {
		t.Fatalf("reported downlink 0 means no loss: %d", l)
	}
	sc.setDownLoss(250)
	if l := sc.linkLoss(now); l != 100 {
		t.Fatalf("a figure above 100 is capped: %d", l)
	}
	sc.setDownLoss(-1) // an old client: its figure is not about its own link
	if l := sc.linkLoss(now); l != 0 {
		t.Fatalf("no figure reported: %d", l)
	}
}

func TestVoiceBurstAndQosNotify(t *testing.T) {
	var v voiceLimiter
	now := time.Unix(1_000_000, 0).UnixNano()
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
	// ... and not a second one in the same instant
	if v.allow(now + int64(10*time.Millisecond)) {
		t.Fatal("two tokens after 10 ms")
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
