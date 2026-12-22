package server

import (
	"slices"
	"testing"
	"time"

	"squadvoice/internal/proto"
)

func TestCapsFollowEveryRoster(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		a := h.shareMember(t)
		a.waitCaps(t, proto.ShareOK)
		a.clear()
		advance(12 * time.Second) // rosters go out every 5 s (and once more 1 s after a change)
		a.mu.Lock()
		defer a.mu.Unlock()
		rosters, caps := 0, 0
		for i, g := range a.in {
			if g.p[0] != proto.MsgRoster {
				continue
			}
			rosters++
			// The answer to a ping comes from the server's reader, not from its
			// maintenance goroutine, and may land between the two.
			next := i + 1
			for next < len(a.in) && a.in[next].p[0] == proto.MsgPong {
				next++
			}
			if next < len(a.in) {
				if a.in[next].p[0] != proto.MsgCaps {
					t.Fatalf("roster followed by type %#x, want Caps", a.in[next].p[0])
				}
				caps++
			}
		}
		if rosters < 2 || caps < rosters-1 {
			t.Fatalf("%d rosters, %d caps in 12 s", rosters, caps)
		}
	})
}

func TestCapsPolicy(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		a := h.shareMember(t)
		a.waitCaps(t, proto.ShareOK)
		if h.srv.SharePolicy() != SharePolicyEveryone {
			t.Fatal("default policy is not everyone")
		}

		hostSess := func() *sess {
			for _, sc := range *h.srv.room.Load() {
				if h.srv.isHostKey(sc.key) {
					return sc
				}
			}
			t.Fatal("no host session")
			return nil
		}()

		for _, p := range []SharePolicy{SharePolicyHostOnly, SharePolicyNobody} {
			h.srv.SetSharePolicy(p)
			a.waitCaps(t, proto.ShareNotAllowed) // pushed at once, not only with the next roster
			if h.srv.SharePolicy() != p {
				t.Fatalf("policy %v", h.srv.SharePolicy())
			}
			hc := h.srv.capsFor(hostSess, time.Now().UnixNano())
			if mayHost := hc.Bits&proto.CapMayShare != 0; mayHost != (p == SharePolicyHostOnly) {
				t.Fatalf("policy %v: host may share = %v", p, mayHost)
			}
			// A denied ShareState is ignored and answered with the reason.
			a.clear()
			a.send(shareMsg(1))
			until(t, "denial caps", func() bool { return a.count(proto.MsgCaps) > 0 })
			if cp, _ := a.lastCaps(); cp.Reason != proto.ShareNotAllowed || cp.Bits&0xFF != proto.CapScreenShare {
				t.Fatalf("denial caps %+v", cp)
			}
			if h.streams() != 0 {
				t.Fatal("a denied user started sharing")
			}
		}
		h.srv.SetSharePolicy(SharePolicyEveryone)
		a.waitCaps(t, proto.ShareOK)
		h.srv.SetSharePolicy(SharePolicy(77)) // unknown values fall back to the default
		if h.srv.SharePolicy() != SharePolicyEveryone {
			t.Fatal("unknown policy accepted")
		}
	})
}

func TestCapsBusyAndRelease(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		a, b, c := h.shareMember(t), h.shareMember(t), h.shareMember(t)
		a.startShare(t, h, 1)
		b.startShare(t, h, 1)
		c.waitCaps(t, proto.ShareBusy)
		a.waitCaps(t, proto.ShareOK) // a sharer may keep sharing
		c.send(shareMsg(1))
		settle()
		if h.user(t, c.uid).Sharing || h.streams() != 2 {
			t.Fatal("a third sharer was admitted")
		}
		a.dropKeep() // else the sharer's refresh would take the freed slot back
		a.send(stopMsg(1))
		h.waitSharing(t, a.uid, false)
		c.waitCaps(t, proto.ShareOK)
	})
}

func TestCapsServerMuted(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		a := h.shareMember(t)
		a.startShare(t, h, 1)
		if err := h.srv.SetServerMuted(a.uid, true); err != nil {
			t.Fatal(err)
		}
		a.waitCaps(t, proto.ShareServerMuted)
		h.waitSharing(t, a.uid, false) // muting ends a running share
		settle()
		if h.streams() != 0 {
			t.Fatal("stream survived the server-mute")
		}
		if err := h.srv.SetServerMuted(a.uid, false); err != nil {
			t.Fatal(err)
		}
		a.waitCaps(t, proto.ShareOK)
	})
}

func TestRosterFlagsAndUsers(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		a, b, c := h.shareMember(t), h.shareMember(t), h.shareMember(t)
		a.startShare(t, h, 1)
		c.waitFlags(t, a.uid, proto.FlagSharing, proto.FlagSharing)
		if f, _ := c.rosterFlags(b.uid); f&(proto.FlagSharing|proto.FlagWatching) != 0 {
			t.Fatalf("idle user has flags %#x", f)
		}
		u := h.user(t, a.uid)
		if !u.Sharing || u.SharePaused || u.ShareWidth != 1280 || u.ShareHeight != 720 || u.ShareFPS != 30 || u.ShareViewers != 0 {
			t.Fatalf("user %+v", u)
		}

		b.watch(t, h, a)
		c.waitFlags(t, b.uid, proto.FlagWatching, proto.FlagWatching)
		if h.user(t, a.uid).ShareViewers != 1 {
			t.Fatal("viewer count")
		}

		paused := shareMsg(1)
		paused[1] |= proto.SharePaused
		a.mu.Lock()
		a.keep = [][]byte{paused}
		a.mu.Unlock()
		a.send(paused)
		c.waitFlags(t, a.uid, proto.FlagSharePaused, proto.FlagSharePaused)
		if !h.user(t, a.uid).SharePaused {
			t.Fatal("paused not in Users")
		}

		// Leaving the watch clears the flag at once.
		b.mu.Lock()
		b.keep = nil
		b.mu.Unlock()
		b.send(proto.AppendWatch(nil, proto.Watch{Sharer: a.uid, On: false}))
		c.waitFlags(t, b.uid, proto.FlagWatching, 0)
	})
}

func TestWatchIgnoredForSelfAndNonSharers(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		a, b := h.shareMember(t), h.shareMember(t)
		a.startShare(t, h, 1)
		a.send(proto.AppendWatch(nil, proto.Watch{Sharer: a.uid, On: true})) // yourself
		b.send(proto.AppendWatch(nil, proto.Watch{Sharer: 99, On: true}))    // nobody
		a.send(proto.AppendWatch(nil, proto.Watch{Sharer: b.uid, On: true})) // not sharing
		settle()
		if h.user(t, a.uid).Watching || h.user(t, b.uid).Watching {
			t.Fatal("a pointless watch was accepted")
		}
	})
}

func TestForwardingOnlyToWatchers(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		a, b, c := h.shareMember(t), h.shareMember(t), h.shareMember(t)
		a.startShare(t, h, 4)
		b.watch(t, h, a)
		// c watches nothing; a must never get its own video back.
		for seq := uint16(1); seq <= 5; seq++ {
			a.sendVideo(4, seq, 500, proto.VideoKeyframe)
		}
		settled(t, "video at the watcher", func() bool { return len(b.videoSeqs(false)) == 5 })
		settle()
		if len(c.videoSeqs(false)) != 0 || a.count(proto.MsgVideoS2C) != 0 || len(c.videoSeqs(true)) != 0 {
			t.Fatal("video reached a non-watcher or the sharer")
		}
		for _, p := range b.find(proto.MsgVideoS2C, nil) {
			sharer, hd, data, err := parseVideoS2C(p)
			if err != nil || sharer != a.uid || hd.Stream != 4 || hd.Flags != proto.VideoKeyframe || len(data) != 500 || data[0] != byte(hd.Seq) {
				t.Fatalf("forwarded %d %+v %v", sharer, hd, err)
			}
		}
		if seqs := b.videoSeqs(false); !slices.Equal(seqs, []uint16{1, 2, 3, 4, 5}) {
			t.Fatalf("order %v", seqs)
		}
	})
}

func TestVideoFromNonSharerAndWrongEpochDropped(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		a, b, w := h.shareMember(t), h.shareMember(t), h.shareMember(t)
		a.startShare(t, h, 7)
		w.watch(t, h, a)
		b.sendVideo(7, 1, 100, 0) // b is not sharing
		a.sendVideo(6, 2, 100, 0) // stale epoch
		a.sendVideo(8, 3, 100, 0) // future epoch
		settle()
		if n := len(w.videoSeqs(false)); n != 0 {
			t.Fatalf("%d bad packets forwarded", n)
		}
		a.sendVideo(7, 4, 100, 0)
		settled(t, "good packet", func() bool { return slices.Equal(w.videoSeqs(false), []uint16{4}) })
	})
}

func TestEpochChangeResetsStream(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		a, b := h.shareMember(t), h.shareMember(t)
		a.startShare(t, h, 1)
		b.watch(t, h, a)
		a.sendVideo(1, 1, 100, 0)
		settled(t, "first packet", func() bool { return len(b.videoSeqs(false)) == 1 })
		sc := h.sessOf(t, a.uid)

		a.mu.Lock()
		a.keep = nil
		a.mu.Unlock()
		a.keepSending(shareMsg(2)) // encoder restart
		until(t, "epoch switch", func() bool {
			h.srv.sh.mu.Lock()
			defer h.srv.sh.mu.Unlock()
			return sc.sh != nil && sc.sh.epoch == 2
		})
		h.srv.sh.mu.Lock()
		cached := sc.sh.get(1)
		watchers := len(sc.sh.watchers)
		h.srv.sh.mu.Unlock()
		if cached != nil || watchers != 1 {
			t.Fatalf("cache kept (%v) or viewers lost (%d)", cached != nil, watchers)
		}
		a.sendVideo(1, 2, 100, 0) // old epoch: dropped
		a.sendVideo(2, 1, 100, 0)
		settled(t, "new epoch packet", func() bool { return len(b.videoSeqs(false)) == 2 })
		// the new epoch asks for a keyframe because the viewer needs a fresh start
		advanceUntil(t, keyframeInterval+100*time.Millisecond, 2*time.Millisecond, "keyframe request", func() bool {
			for _, f := range a.feedbacks() {
				if f.Stream == 2 && f.Flags&proto.FeedbackKeyframe != 0 {
					return true
				}
			}
			return false
		})
	})
}

func TestShareAndWatchExpiry(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		a, b := h.shareMember(t), h.shareMember(t)
		scA, scB := h.sessOf(t, a.uid), h.sessOf(t, b.uid)
		now := time.Now().UnixNano()
		h.srv.shareState(scA, proto.ShareState{Flags: proto.ShareActive, Stream: 1, Width: 640, Height: 360, FPS: 15}, now)
		h.srv.watch(scB, proto.Watch{Sharer: a.uid, On: true}, now)
		at := func(d time.Duration) int64 { return now + int64(d) }

		h.srv.sweepShares(at(2900 * time.Millisecond))
		h.srv.sh.mu.Lock()
		alive := scA.sh != nil && len(scA.sh.watchers) == 1
		h.srv.sh.mu.Unlock()
		if !alive {
			t.Fatal("share or watch expired early")
		}

		// A refresh of the share (not of the watch) keeps the share and drops the watch.
		h.srv.shareState(scA, proto.ShareState{Flags: proto.ShareActive, Stream: 1, Width: 640, Height: 360, FPS: 15}, at(2900*time.Millisecond))
		h.srv.sweepShares(at(3100 * time.Millisecond))
		h.srv.sh.mu.Lock()
		shareKept, watchers := scA.sh != nil, len(scA.sh.watchers)
		h.srv.sh.mu.Unlock()
		if !shareKept || watchers != 0 {
			t.Fatalf("share kept %v, watchers %d", shareKept, watchers)
		}

		h.srv.sweepShares(at(5950 * time.Millisecond)) // 3.05 s after the last state
		h.srv.sh.mu.Lock()
		gone := scA.sh == nil
		h.srv.sh.mu.Unlock()
		if !gone || h.streams() != 0 {
			t.Fatal("share did not expire")
		}
		// An expired share is also not reported as live by the snapshot calls.
		h.srv.sh.mu.Lock()
		scA.sh = newStream(scA, 1, now-int64(10*time.Second))
		h.srv.sh.mu.Unlock()
		u := h.user(t, a.uid)
		h.srv.sh.mu.Lock()
		scA.sh = nil
		h.srv.sh.mu.Unlock()
		if u.Sharing {
			t.Fatal("stale share shown as live")
		}
	})
}

func TestNackServedOnlyToRequester(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		a, b, c, d := h.shareMember(t), h.shareMember(t), h.shareMember(t), h.shareMember(t)
		a.startShare(t, h, 3)
		b.watch(t, h, a)
		c.watch(t, h, a)
		for seq := uint16(1); seq <= 20; seq++ {
			a.sendVideo(3, seq, 100, 0)
		}
		settled(t, "all packets", func() bool { return len(b.videoSeqs(false)) == 20 && len(c.videoSeqs(false)) == 20 })
		b.clear()
		c.clear()

		d.viewerFeedback(a, 3, 0, 3) // not a watcher: ignored
		b.viewerFeedback(a, 9, 0, 3) // wrong epoch: ignored
		settle()
		if len(b.videoSeqs(true))+len(d.videoSeqs(true)) != 0 {
			t.Fatal("repair for a non-watcher or a wrong epoch")
		}

		b.viewerFeedback(a, 3, 0, 3, 4, 500) // 500 was never sent
		settled(t, "repairs", func() bool { return len(b.videoSeqs(true)) == 2 })
		settle()
		if got := b.videoSeqs(true); !slices.Equal(got, []uint16{3, 4}) {
			t.Fatalf("repairs %v", got)
		}
		if len(b.videoSeqs(false)) != 0 || c.count(proto.MsgVideoS2C) != 0 || d.count(proto.MsgVideoS2C) != 0 || a.count(proto.MsgVideoS2C) != 0 {
			t.Fatal("repair leaked to someone else")
		}
		for _, p := range b.find(proto.MsgVideoS2C, nil) {
			_, hd, data, _ := parseVideoS2C(p)
			if len(data) != 100 || data[0] != byte(hd.Seq) {
				t.Fatal("repair content differs from the original")
			}
		}
	})
}

func TestNackBudgetLimit(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		a, b := h.shareMember(t), h.shareMember(t)
		a.startShare(t, h, 3)
		b.watch(t, h, a)
		for seq := uint16(1); seq <= 100; seq++ {
			a.sendVideo(3, seq, 100, 0)
		}
		settled(t, "all packets", func() bool { return len(b.videoSeqs(false)) == 100 })
		b.clear()

		var nacks []uint16
		for q := uint16(1); q <= 64; q++ {
			nacks = append(nacks, q)
		}
		for i := 0; i < 10; i++ { // 640 requested within a few milliseconds
			b.viewerFeedback(a, 3, 0, nacks...)
		}
		advance(1500 * time.Millisecond)
		n := len(b.videoSeqs(true))
		budget := int(nackBurst) + 30 // the burst plus slack
		if n < 250 || n > budget {
			t.Fatalf("%d retransmissions served, want about %d", n, int(nackBurst))
		}
	})
}

func TestUplinkGapIsNackedTwiceThenRepaired(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		a, b := h.shareMember(t), h.shareMember(t)
		a.startShare(t, h, 1)
		b.watch(t, h, a)
		a.clear()
		for _, seq := range []uint16{1, 2, 5} {
			a.sendVideo(1, seq, 100, 0)
		}
		nackCount := func(q uint16) (n int) {
			for _, f := range a.feedbacks() {
				if slices.Contains(f.Nacks, q) {
					n++
				}
			}
			return n
		}
		settled(t, "first NACK", func() bool { return nackCount(3) >= 1 && nackCount(4) >= 1 })
		if nackCount(1) != 0 || nackCount(2) != 0 || nackCount(5) != 0 {
			t.Fatal("NACK for a packet that arrived")
		}
		settled(t, "second NACK", func() bool { return nackCount(3) == 2 })
		advance(700 * time.Millisecond)
		if nackCount(3) != 2 || nackCount(4) != 2 {
			t.Fatalf("NACK counts %d,%d, want 2 each", nackCount(3), nackCount(4))
		}

		// A repair that arrives after the server gave up is still forwarded to everyone.
		a.sendVideo(1, 3, 100, proto.VideoRetransmit)
		a.sendVideo(1, 3, 100, proto.VideoRetransmit) // duplicate: dropped
		settled(t, "repair forwarded", func() bool { return slices.Contains(b.videoSeqs(true), 3) })
		settle()
		if n := slices.Index(b.videoSeqs(true), 3); n < 0 || len(b.videoSeqs(true)) != 1 {
			t.Fatalf("repairs at viewer: %v", b.videoSeqs(true))
		}

		// A hole that is repaired in time is not asked for again.
		a.clear()
		a.sendVideo(1, 7, 100, 0) // hole at 6
		settled(t, "NACK 6", func() bool { return nackCount(6) == 1 })
		a.sendVideo(1, 6, 100, proto.VideoRetransmit)
		advance(300 * time.Millisecond)
		if nackCount(6) != 1 {
			t.Fatalf("repaired hole NACKed %d times", nackCount(6))
		}
	})
}

func TestUplinkLossAndFeedbackFields(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		h.srv.SetShareUploadLimit(6000)
		if h.srv.ShareUploadLimit() != 6000 {
			t.Fatal("limit not stored")
		}
		a, b, c := h.shareMember(t), h.shareMember(t), h.shareMember(t)
		a.startShare(t, h, 1)
		b.watch(t, h, a)
		c.watch(t, h, a)
		// Periodic feedback twice a second carries viewers and the per-viewer budget.
		a.clear()
		advance(1300 * time.Millisecond)
		fbs := a.feedbacks()
		if len(fbs) < 2 {
			t.Fatalf("%d feedbacks in 1.3 s", len(fbs))
		}
		for _, f := range fbs {
			if f.Viewers != 2 || f.BudgetKbps != 3000 || f.Stream != 1 {
				t.Fatalf("feedback %+v", f)
			}
		}
		h.srv.SetShareUploadLimit(0)
		a.clear()
		advance(700 * time.Millisecond)
		for _, f := range a.feedbacks() {
			if f.BudgetKbps != 0 {
				t.Fatalf("budget %d without a limit", f.BudgetKbps)
			}
		}

		// A viewer's report shows up as the worst loss.
		b.viewerFeedback(a, 1, 0)
		settled(t, "viewer loss", func() bool {
			fbs := a.feedbacks()
			return len(fbs) > 0 && fbs[len(fbs)-1].WorstLoss == 3
		})

		// Server-measured uplink loss: every other packet missing for over 2 s.
		h.srv.sh.mu.Lock()
		st := h.sessOf(t, a.uid).sh
		now := time.Now().UnixNano()
		for seq := uint16(100); seq < 160; seq += 2 {
			st.track(seq, now)
		}
		st.rollLoss(now + int64(3*time.Second))
		loss := st.loss
		h.srv.sh.mu.Unlock()
		if loss < 45 || loss > 55 {
			t.Fatalf("uplink loss %d%%, want about 50", loss)
		}
	})
}

func TestKeyframeRequestsAreRateLimited(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		a, b := h.shareMember(t), h.shareMember(t)
		a.startShare(t, h, 1)
		a.clear()
		b.watch(t, h, a) // a new viewer needs a keyframe
		keyframes := func() (n int) {
			for _, f := range a.feedbacks() {
				if f.Flags&proto.FeedbackKeyframe != 0 {
					n++
				}
			}
			return n
		}
		settled(t, "keyframe for a new watcher", func() bool { return keyframes() == 1 })
		for i := 0; i < 20; i++ {
			b.viewerFeedback(a, 1, proto.FeedbackKeyframe)
		}
		advance(600 * time.Millisecond)
		if n := keyframes(); n != 1 {
			t.Fatalf("%d keyframe requests within 0.6 s", n)
		}
		// The request that was held back goes out once the second is over.
		advanceUntil(t, keyframeInterval, 2*time.Millisecond, "delayed keyframe", func() bool { return keyframes() == 2 })
		advance(600 * time.Millisecond)
		if n := keyframes(); n != 2 {
			t.Fatalf("%d keyframe requests, want 2", n)
		}
	})
}

func TestStopShareIsSticky(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		a, b := h.shareMember(t), h.shareMember(t)
		a.startShare(t, h, 1)
		b.watch(t, h, a)
		if err := h.srv.StopShare(200); err != ErrNotFound {
			t.Fatalf("unknown user: %v", err)
		}
		if err := h.srv.StopShare(b.uid); err != nil { // not sharing: nothing happens
			t.Fatal(err)
		}
		b.waitCaps(t, proto.ShareOK)
		if err := h.srv.StopShare(a.uid); err != nil {
			t.Fatal(err)
		}
		a.waitCaps(t, proto.ShareStoppedByHost)
		h.waitSharing(t, a.uid, false)
		b.waitFlags(t, a.uid, proto.FlagSharing, 0)
		if h.user(t, b.uid).Watching {
			t.Fatal("subscription to the stopped share survived")
		}

		// The client keeps announcing: still refused, still told why.
		a.clear()
		advanceUntil(t, h.srv.tm.RosterInterval+2*h.srv.tm.Tick, 50*time.Millisecond, "caps again", func() bool { _, ok := a.lastCaps(); return ok })
		if h.user(t, a.uid).Sharing {
			t.Fatal("share restarted by itself")
		}
		if cp, ok := a.lastCaps(); !ok || cp.Reason != proto.ShareStoppedByHost {
			t.Fatalf("caps %+v", cp)
		}

		// Stopping and starting again lifts it.
		a.mu.Lock()
		a.keep = nil
		a.mu.Unlock()
		a.send(stopMsg(1))
		a.waitCaps(t, proto.ShareOK)
		a.startShare(t, h, 2)
	})
}

func TestPolicyChangeStopsDisallowedSharers(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		a, b := h.shareMember(t), h.shareMember(t)
		a.startShare(t, h, 1)
		b.watch(t, h, a)
		h.srv.SetSharePolicy(SharePolicyHostOnly)
		h.waitSharing(t, a.uid, false)
		a.waitCaps(t, proto.ShareNotAllowed)
		a.sendVideo(1, 1, 100, 0)
		settle()
		if len(b.videoSeqs(false)) != 0 || h.streams() != 0 {
			t.Fatal("video relayed after the policy forbade the share")
		}
		// Not sticky: allowed again, the client may start anew. The sharer's
		// periodic ShareState would be such a new start, so silence it first (and
		// let any refresh already on the wire be refused under the old policy).
		a.dropKeep()
		settle()
		h.srv.SetSharePolicy(SharePolicyEveryone)
		a.waitCaps(t, proto.ShareOK)
		settle()
		if h.user(t, a.uid).Sharing {
			t.Fatal("share came back by itself")
		}
		// ...and the client really may start anew.
		a.startShare(t, h, 2)
	})
}

func TestCleanupWhenSharerOrViewerLeaves(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		a, b, c := h.shareMember(t), h.shareMember(t), h.shareMember(t)
		a.startShare(t, h, 1)
		b.watch(t, h, a)
		c.watch(t, h, a)
		for seq := uint16(1); seq <= 10; seq++ {
			a.sendVideo(1, seq, 1000, 0)
		}
		settled(t, "video", func() bool { return len(b.videoSeqs(false)) > 0 })
		scA := h.sessOf(t, a.uid)
		h.srv.sh.mu.Lock()
		st := scA.sh
		h.srv.sh.mu.Unlock()

		// A viewer leaving removes only its own subscription and queue.
		b.send(proto.AppendBye(nil, 0))
		until(t, "viewer gone", func() bool { return h.user(t, a.uid).ShareViewers == 1 })

		// The sharer leaving clears the stream, its cache, the subscriptions and the roster flag.
		a.send(proto.AppendBye(nil, 0))
		until(t, "stream gone", func() bool { return h.streams() == 0 })
		until(t, "sharer gone from the roster", func() bool { _, ok := c.rosterFlags(a.uid); return !ok })
		h.srv.sh.mu.Lock()
		released := st.dead && st.watchers == nil && st.get(1) == nil
		h.srv.sh.mu.Unlock()
		if !released || h.srv.vp.queued.Load() != 0 {
			t.Fatalf("stream not released (dead=%v) or packets still queued (%d)", st.dead, h.srv.vp.queued.Load())
		}
		if h.user(t, c.uid).Watching {
			t.Fatal("viewer still marked as watching")
		}
	})
}

func TestCleanupWhenSharerIsKickedOrSilent(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		a, b, s := h.shareMember(t), h.shareMember(t), h.shareMember(t)
		a.startShare(t, h, 1)
		s.startShare(t, h, 1)
		b.watch(t, h, a)
		a.sendVideo(1, 1, 500, 0)
		settled(t, "video", func() bool { return len(b.videoSeqs(false)) == 1 })
		if err := h.srv.Kick(a.uid); err != nil {
			t.Fatal(err)
		}
		until(t, "kicked sharer cleaned up", func() bool { return h.streams() == 1 })
		if h.srv.vp.queued.Load() != 0 {
			t.Fatal("queued packets of a dead stream")
		}
		// A silent sharer times out like any session and takes its share along.
		s.halt()
		advanceUntil(t, h.srv.tm.SilenceTimeout+2*h.srv.tm.Tick, 50*time.Millisecond, "silent sharer removed", func() bool { return h.streams() == 0 })
		if h.srv.sh.streams.Load() != 0 {
			t.Fatal("stream count")
		}
	})
}

func TestOldClientSeesNoChange(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		old, a, w := h.shareMember(t), h.shareMember(t), h.shareMember(t)
		a.startShare(t, h, 1)
		w.watch(t, h, a)
		for seq := uint16(1); seq <= 10; seq++ {
			a.sendVideo(1, seq, 300, 0)
		}
		settled(t, "video at the watcher", func() bool { return len(w.videoSeqs(false)) == 10 })
		// An old client sends no share messages: no video, no feedback, still a normal user.
		old.send([]byte{0x7F, 1, 2, 3}) // unknown types are ignored
		settle()
		if old.count(proto.MsgVideoS2C) != 0 || old.count(proto.MsgSharerFeedback) != 0 {
			t.Fatal("old client received video traffic")
		}
		if u := h.user(t, old.uid); u.Sharing || u.Watching {
			t.Fatalf("old client %+v", u)
		}
		// Voice still flows to and from it exactly as before.
		old.send(appendVoiceC2S(1, 0, make([]byte, 60)))
		a.send(appendVoiceC2S(1, 0, make([]byte, 60)))
		until(t, "voice", func() bool {
			return old.count(proto.MsgVoiceS2C) >= 1 && w.count(proto.MsgVoiceS2C) >= 2
		})
		// The roster it receives parses with the old rules (flags above bit3 are just ignored).
		advanceUntil(t, h.srv.tm.RosterInterval+2*h.srv.tm.Tick, 50*time.Millisecond, "a roster that lists a", func() bool { _, ok := old.rosterFlags(a.uid); return ok })
		if _, ok := old.rosterFlags(a.uid); !ok {
			t.Fatal("roster missing")
		}
	})
}

func TestShareMessagesFromWaitingClientsAreIgnored(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		rc := h.rawInvite(t, "Eve")
		if !rc.tryHandshake() {
			t.Fatal("handshake")
		}
		rc.send(shareMsg(1))
		rc.send(proto.AppendWatch(nil, proto.Watch{Sharer: 1, On: true}))
		rc.send(appendVideoC2S(proto.VideoHeader{Frags: 1}, []byte{1}))
		rc.send(proto.AppendViewerFeedback(nil, proto.ViewerFeedback{Sharer: 1}))
		got := rc.drain(400 * time.Millisecond)
		for ty := range got {
			if ty != proto.MsgPong && ty != proto.MsgStatus {
				t.Fatalf("waiting client received %#x", ty)
			}
		}
		if h.streams() != 0 {
			t.Fatal("a waiting client started a share")
		}
	})
}
