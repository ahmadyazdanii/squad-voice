package share

import (
	"bytes"
	"errors"
	"runtime"
	"testing"
	"time"

	"squadvoice/internal/proto"
	"squadvoice/internal/screen"
	"squadvoice/internal/vcodec"
)

type sharerRig struct {
	t    *testing.T
	link *fakeLink
	src  *fakeSource
	encs *encoders
	clk  *fakeClock
	sh   *Sharer
	end  chan EndReason
}

func newRig(t *testing.T, srcW, srcH int, quality uint8, tweak func(*SharerConfig)) *sharerRig {
	t.Helper()
	r := &sharerRig{t: t, link: &fakeLink{}, src: &fakeSource{w: srcW, h: srcH},
		encs: &encoders{size: 2500}, clk: newClock(), end: make(chan EndReason, 4)}
	cfg := SharerConfig{
		Link: r.link, Source: r.src, Quality: quality, NewEncoder: r.encs.factory, Now: r.clk.Now,
		ControlInterval: 5 * time.Millisecond, StateInterval: 20 * time.Millisecond,
		OnEnd: func(reason EndReason, err error) { r.end <- reason },
	}
	if tweak != nil {
		tweak(&cfg)
	}
	sh, err := StartSharer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	r.sh = sh
	t.Cleanup(sh.Stop)
	return r
}

// deliver pushes frames the way the capture thread does, advancing the clock.
func (r *sharerRig) deliver(n int, every time.Duration) {
	w, h := r.encs.last().w, r.encs.last().h
	for i := 0; i < n; i++ {
		r.clk.Advance(every)
		r.src.frame(w, h, false)
	}
}

func TestSharerSendsKeyframeFirstAndAnnounces(t *testing.T) {
	r := newRig(t, 1280, 720, 0, nil)
	st, ok := r.link.lastState()
	if !ok || !st.Active() || st.Paused() || st.Width != 1280 || st.Height != 720 || st.FPS != 30 || !st.Valid() {
		t.Fatalf("first state %+v", st)
	}
	r.deliver(3, 33*time.Millisecond)
	waitUntil(t, "packets", func() bool { return len(r.link.videos()) >= 3*3 })
	vs := r.link.videos()
	if vs[0].Flags&proto.VideoKeyframe == 0 || vs[0].Frag != 0 || vs[0].Frags != 3 {
		t.Fatalf("first packet %+v", vs[0])
	}
	for _, h := range vs {
		if h.Stream != st.Stream {
			t.Fatalf("stream %d, announced %d", h.Stream, st.Stream)
		}
	}
	// Frames 1 and 2 are delta frames.
	for _, h := range vs {
		if h.Frame > 0 && h.Flags&proto.VideoKeyframe != 0 {
			t.Fatalf("unexpected keyframe %+v", h)
		}
	}
	// The state is repeated.
	waitUntil(t, "repeated states", func() bool { r.link.mu.Lock(); defer r.link.mu.Unlock(); return len(r.link.states) >= 3 })
	s := r.sh.Stats()
	if !s.Active || s.Frames != 3 || s.Keyframes != 1 || s.Encoder.Name != "fake" || s.Source.Name != "Fake window" {
		t.Fatalf("stats %+v", s)
	}
}

func TestSharerDecimatesToTargetFPS(t *testing.T) {
	for _, tc := range []struct {
		quality uint8
		want    int // pictures encoded per second of capture time at 100 fps input
	}{{0, 30}, {1, 15}} {
		r := newRig(t, 1280, 720, tc.quality, nil)
		r.deliver(200, 10*time.Millisecond) // 2 s of virtual time
		pics, _ := r.encs.last().counts()
		// The spacing check allows 10% early frames, so a 100 fps input
		// yields up to a fifth above the target.
		if pics < 2*tc.want-4 || pics > 2*tc.want*6/5+2 {
			t.Fatalf("quality %d: %d pictures in 2 s, want about %d", tc.quality, pics, 2*tc.want)
		}
		r.sh.Stop()
	}
}

func TestSharerSkipsRepeatsUnlessKeyframeWanted(t *testing.T) {
	r := newRig(t, 640, 360, 0, nil)
	r.deliver(1, 40*time.Millisecond)
	e := r.encs.last()
	for i := 0; i < 3; i++ { // 750 ms: too early for the refresh
		r.clk.Advance(250 * time.Millisecond)
		r.src.frame(e.w, e.h, true)
	}
	if pics, _ := e.counts(); pics != 1 {
		t.Fatalf("static repeats were encoded: %d pictures", pics)
	}
	r.sh.Feedback(proto.SharerFeedback{Stream: r.link.mustStream(t), Flags: proto.FeedbackKeyframe, Viewers: 1})
	waitUntil(t, "keyframe wanted", func() bool { return r.sh.keyReq.Load() })
	r.clk.Advance(250 * time.Millisecond)
	r.src.frame(e.w, e.h, true)
	if pics, keys := e.counts(); pics != 2 || keys != 2 {
		t.Fatalf("pictures %d keyframes %d, want the repeat encoded as a keyframe", pics, keys)
	}
}

// A static source must still produce a picture about once a second, else the
// viewer takes the silence for a poor connection.
func TestSharerRefreshesStaticSource(t *testing.T) {
	r := newRig(t, 640, 360, 0, nil)
	r.deliver(1, 40*time.Millisecond)
	e := r.encs.last()
	for i := 0; i < 12; i++ { // 3 s of repeats
		r.clk.Advance(250 * time.Millisecond)
		r.src.frame(e.w, e.h, true)
	}
	pics, keys := e.counts()
	if pics < 3 || pics > 5 || keys != 1 {
		t.Fatalf("pictures %d keyframes %d after 3 s of static source, want about one picture a second and no new keyframe", pics, keys)
	}
}

func (l *fakeLink) mustStream(t *testing.T) uint8 {
	t.Helper()
	st, ok := l.lastState()
	if !ok {
		t.Fatal("no state yet")
	}
	return st.Stream
}

func TestSharerRetransmitsOnNack(t *testing.T) {
	r := newRig(t, 640, 360, 0, nil)
	r.deliver(2, 33*time.Millisecond) // seq 0..5
	waitUntil(t, "sent", func() bool { return len(r.link.videos()) >= 6 })
	before := len(r.link.videos())
	stream := r.link.mustStream(t)
	r.sh.Feedback(proto.SharerFeedback{Stream: stream, Viewers: 1, Nacks: []uint16{1, 4, 999}})
	waitUntil(t, "retransmissions", func() bool { return len(r.link.videos()) >= before+2 })
	time.Sleep(30 * time.Millisecond)
	vs := r.link.videos()[before:]
	if len(vs) != 2 {
		t.Fatalf("%d retransmissions, want 2 (unknown seq ignored)", len(vs))
	}
	for i, want := range []uint16{1, 4} {
		if vs[i].Seq != want || vs[i].Flags&proto.VideoRetransmit == 0 {
			t.Fatalf("retransmission %d: %+v", i, vs[i])
		}
	}
	// The repair copy carries the original bytes.
	var orig, rep []byte
	r.link.mu.Lock()
	for _, p := range r.link.payloads {
		if h, d, err := proto.ParseVideoC2S(p); err == nil && h.Seq == 4 {
			if h.Flags&proto.VideoRetransmit != 0 {
				rep = d
			} else {
				orig = d
			}
		}
	}
	r.link.mu.Unlock()
	if len(orig) == 0 || !bytes.Equal(orig, rep) {
		t.Fatal("retransmission differs from the original")
	}
	// Feedback of an older stream is ignored.
	r.sh.Feedback(proto.SharerFeedback{Stream: stream + 1, Nacks: []uint16{2}})
	time.Sleep(40 * time.Millisecond)
	if n := len(r.link.videos()); n != before+2 {
		t.Fatalf("stale feedback acted on: %d packets", n)
	}
}

func TestSharerPauseStopsPicturesAndResumesWithKeyframe(t *testing.T) {
	r := newRig(t, 640, 360, 0, nil)
	r.deliver(2, 40*time.Millisecond)
	e := r.encs.last()
	r.sh.SetPaused(true)
	waitUntil(t, "paused state", func() bool { st, _ := r.link.lastState(); return st.Paused() && st.Active() })
	pics, _ := e.counts()
	r.deliver(10, 40*time.Millisecond)
	if p2, _ := e.counts(); p2 != pics {
		t.Fatalf("encoded %d pictures while paused", p2-pics)
	}
	if !r.sh.Stats().Paused {
		t.Fatal("stats do not show the pause")
	}
	r.sh.SetPaused(false)
	waitUntil(t, "resumed state", func() bool { st, _ := r.link.lastState(); return !st.Paused() })
	_, keys := e.counts()
	r.deliver(1, 40*time.Millisecond)
	if _, k2 := e.counts(); k2 != keys+1 {
		t.Fatal("no keyframe after resume")
	}
}

func TestSharerDropsFramesWhileDisconnected(t *testing.T) {
	r := newRig(t, 640, 360, 0, nil)
	r.deliver(1, 40*time.Millisecond)
	e := r.encs.last()
	r.link.down.Store(true)
	r.deliver(5, 40*time.Millisecond)
	if p, _ := e.counts(); p != 1 {
		t.Fatalf("%d pictures encoded while the link was down", p)
	}
	r.link.down.Store(false)
	r.sh.Resync()
	r.deliver(1, 40*time.Millisecond)
	if p, k := e.counts(); p != 2 || k != 2 {
		t.Fatalf("after reconnect: %d pictures, %d keyframes", p, k)
	}
	waitUntil(t, "announce after resync", func() bool { _, ok := r.link.lastState(); return ok })
}

func TestSharerAbortReleasesEverythingAndSaysInactive(t *testing.T) {
	r := newRig(t, 640, 360, 0, nil)
	r.deliver(1, 40*time.Millisecond)
	r.sh.Abort(EndStoppedByHost)
	select {
	case reason := <-r.end:
		if reason != EndStoppedByHost {
			t.Fatalf("reason %v", reason)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("OnEnd not called")
	}
	if !r.encs.last().closed {
		t.Fatal("encoder not closed")
	}
	r.src.mu.Lock()
	stops := r.src.stops
	r.src.mu.Unlock()
	if stops != 1 {
		t.Fatalf("capture stopped %d times", stops)
	}
	r.link.mu.Lock()
	n := len(r.link.states)
	tail := r.link.states[max(0, n-3):]
	r.link.mu.Unlock()
	for _, s := range tail {
		if s.Active() {
			t.Fatalf("last three states must be inactive: %+v", tail)
		}
	}
	r.sh.Stop() // after a self-end: no deadlock, no second OnEnd
	r.sh.Stop()
	select {
	case <-r.end:
		t.Fatal("OnEnd twice")
	default:
	}
	if st := r.sh.Stats(); st.Active || st.End != EndStoppedByHost {
		t.Fatalf("stats %+v", st)
	}
}

func TestSharerUserStopSendsInactiveThriceWithoutOnEnd(t *testing.T) {
	r := newRig(t, 640, 360, 0, nil)
	r.link.mu.Lock()
	r.link.states = nil
	r.link.mu.Unlock()
	r.sh.Stop()
	r.link.mu.Lock()
	var inactive int
	for _, s := range r.link.states {
		if !s.Active() {
			inactive++
		}
	}
	r.link.mu.Unlock()
	if inactive != 3 {
		t.Fatalf("%d inactive states, want 3", inactive)
	}
	select {
	case <-r.end:
		t.Fatal("OnEnd after a user stop")
	default:
	}
	if st := r.sh.Stats(); st.End != EndUser {
		t.Fatalf("end %v", st.End)
	}
}

func TestSharerEndsWhenSourceCloses(t *testing.T) {
	r := newRig(t, 640, 360, 0, nil)
	r.src.handler().OnState(screen.StateEnded, nil)
	select {
	case reason := <-r.end:
		if reason != EndSourceClosed {
			t.Fatalf("reason %v", reason)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("OnEnd not called")
	}
}

func TestSharerMinimizedSourceAnnouncesPaused(t *testing.T) {
	r := newRig(t, 640, 360, 0, nil)
	r.src.handler().OnState(screen.StatePaused, nil)
	waitUntil(t, "paused by source", func() bool { st, _ := r.link.lastState(); return st.Paused() })
	r.src.handler().OnState(screen.StateRunning, nil)
	waitUntil(t, "running again", func() bool { st, _ := r.link.lastState(); return !st.Paused() })
}

func TestSharerEndsAfterRepeatedEncoderFailures(t *testing.T) {
	r := newRig(t, 640, 360, 0, nil)
	r.deliver(1, 40*time.Millisecond)
	r.encs.last().failEncodes.Store(true)
	for i := 0; i < maxEncodeErrors+2; i++ {
		r.deliver(1, 40*time.Millisecond)
	}
	select {
	case reason := <-r.end:
		if reason != EndError {
			t.Fatalf("reason %v", reason)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("OnEnd not called")
	}
}

func TestSharerRestartsOnSourceResize(t *testing.T) {
	r := newRig(t, 1280, 720, 0, nil)
	r.deliver(2, 40*time.Millisecond)
	first, _ := r.link.lastState()
	r.src.resize(800, 600)
	// A frame of the new size reaches the encoder callback.
	r.src.frame(800, 600, false)
	waitUntil(t, "restart", func() bool { return r.encs.count() == 2 })
	waitUntil(t, "new epoch announced", func() bool {
		st, _ := r.link.lastState()
		return st.Stream != first.Stream && st.Width == 800 && st.Height == 600
	})
	if !r.encs.list[0].closed {
		t.Fatal("old encoder not closed")
	}
	r.src.mu.Lock()
	o := r.src.starts[len(r.src.starts)-1]
	r.src.mu.Unlock()
	if o.MaxW != 800 || o.MaxH != 600 {
		t.Fatalf("capture restarted with %+v", o)
	}
	// Pictures flow at the new size, starting with a keyframe of the new epoch.
	waitUntil(t, "running again", func() bool { return r.sh.running.Load() })
	r.deliver(1, 40*time.Millisecond)
	st, _ := r.link.lastState()
	waitUntil(t, "new epoch video", func() bool {
		for _, h := range r.link.videos() {
			if h.Stream == st.Stream && h.Flags&proto.VideoKeyframe != 0 {
				return true
			}
		}
		return false
	})
	if r.sh.Stats().Restarts != 1 {
		t.Fatalf("restarts %d", r.sh.Stats().Restarts)
	}
}

func TestSharerLowersBitrateOnLossAndHonoursBudget(t *testing.T) {
	r := newRig(t, 1280, 720, 0, nil)
	r.deliver(1, 40*time.Millisecond)
	start := r.sh.Stats().TargetKbps
	if start != 1500 {
		t.Fatalf("start target %d", start)
	}
	stream := r.link.mustStream(t)
	for i := 0; i < 4; i++ {
		r.clk.Advance(1100 * time.Millisecond)
		r.sh.Feedback(proto.SharerFeedback{Stream: stream, Viewers: 1, WorstLoss: 20})
		waitUntil(t, "tick", func() bool { return r.sh.Stats().TargetKbps < start || i > 0 })
		time.Sleep(25 * time.Millisecond)
	}
	got := r.sh.Stats().TargetKbps
	if got >= start*3/4 {
		t.Fatalf("target %d after heavy loss, started at %d", got, start)
	}
	e := r.encs.last()
	e.mu.Lock()
	n := len(e.bitrates)
	e.mu.Unlock()
	if n == 0 {
		t.Fatal("encoder bitrate never changed")
	}
	// A host budget caps the target. The heavy loss may have made the sharer
	// start a new stream (a smaller picture), so the feedback names the stream
	// that is current now; feedback about a replaced stream is ignored.
	waitUntil(t, "budget applied", func() bool {
		if r.sh.Stats().TargetKbps <= 300 {
			return true
		}
		r.clk.Advance(1100 * time.Millisecond)
		r.sh.Feedback(proto.SharerFeedback{Stream: r.link.mustStream(t), Viewers: 1, WorstLoss: 0, BudgetKbps: 300})
		time.Sleep(25 * time.Millisecond)
		return false
	})
}

func TestSharerIdlesWithoutViewers(t *testing.T) {
	r := newRig(t, 640, 360, 0, nil)
	stream := r.link.mustStream(t)
	r.sh.Feedback(proto.SharerFeedback{Stream: stream, Viewers: 0})
	time.Sleep(30 * time.Millisecond)
	r.clk.Advance(2500 * time.Millisecond)
	r.sh.Feedback(proto.SharerFeedback{Stream: stream, Viewers: 0})
	waitUntil(t, "idle", func() bool { return r.sh.Stats().Idle })
	r.deliver(100, 10*time.Millisecond) // 1 s of capture time
	pics, _ := r.encs.last().counts()
	if pics > 4 {
		t.Fatalf("%d pictures in 1 s while idle", pics)
	}
	// A viewer appears: full rate at once.
	r.sh.Feedback(proto.SharerFeedback{Stream: stream, Viewers: 1, Flags: proto.FeedbackKeyframe})
	waitUntil(t, "active", func() bool { return !r.sh.Stats().Idle || r.sh.minGap.Load() < int64(100*time.Millisecond) })
	before, _ := r.encs.last().counts()
	r.deliver(100, 10*time.Millisecond)
	after, _ := r.encs.last().counts()
	if after-before < 20 {
		t.Fatalf("only %d pictures in 1 s after a viewer appeared", after-before)
	}
}

func TestSharerFailsToStartCleanly(t *testing.T) {
	src := &fakeSource{w: 640, h: 360, failing: true}
	_, err := StartSharer(SharerConfig{Link: &fakeLink{}, Source: src, NewEncoder: (&encoders{size: 100}).factory})
	if err == nil {
		t.Fatal("capture failure not reported")
	}
	src.failing = false
	bad := func(vcodec.EncoderConfig) (Encoder, error) { return nil, errors.New("no encoder") }
	_, err = StartSharer(SharerConfig{Link: &fakeLink{}, Source: src, NewEncoder: bad})
	if err == nil {
		t.Fatal("encoder failure not reported")
	}
	if src.stops != 1 {
		t.Fatalf("capture left running after an encoder failure (%d stops)", src.stops)
	}
}

func TestSharerGoroutinesEnd(t *testing.T) {
	base := runtime.NumGoroutine()
	var rigs []*sharerRig
	for i := 0; i < 3; i++ {
		r := newRig(t, 640, 360, 0, nil)
		r.deliver(3, 40*time.Millisecond)
		rigs = append(rigs, r)
	}
	for _, r := range rigs {
		r.sh.Stop()
	}
	deadline := time.Now().Add(2 * time.Second)
	for runtime.NumGoroutine() > base && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n := runtime.NumGoroutine(); n > base {
		t.Fatalf("%d goroutines left (base %d)", n-base, base)
	}
}
