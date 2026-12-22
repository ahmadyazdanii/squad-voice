package server

import (
	"slices"
	"testing"
	"time"

	"squadvoice/internal/proto"
)

const msNs = int64(time.Millisecond)

// pacerRig drives a videoPacer on a simulated clock.
type pacerRig struct {
	vp   *videoPacer
	now  int64
	sent map[*sess][]int64 // send time of each packet, per viewer
	size map[*sess]int     // bytes sent per viewer
}

func newPacerRig() *pacerRig {
	return &pacerRig{vp: newVideoPacer(), now: 10_000 * msNs, sent: map[*sess][]int64{}, size: map[*sess]int{}}
}

// run advances the clock in 2 ms ticks for d.
func (r *pacerRig) run(d time.Duration) {
	end := r.now + int64(d)
	for r.now < end {
		r.tick()
		r.now += 2 * msNs
	}
}

func (r *pacerRig) tick() {
	for _, it := range r.vp.drain(r.now) {
		r.sent[it.to] = append(r.sent[it.to], r.now)
		r.size[it.to] += len(it.p)
	}
}

func streamAt(kbps int) *stream {
	st := &stream{}
	st.peakBps.Store(int64(kbps) * 125)
	return st
}

func payload(n int) []byte { return make([]byte, n) }

func TestPacerSpreadsABurst(t *testing.T) {
	r := newPacerRig()
	v, st := &sess{}, streamAt(3000) // a 3 Mbit/s peak drains at 3.75 Mbit/s = 468.75 kB/s
	for i := 0; i < 100; i++ {
		if r.vp.enqueue(v, st, payload(1100)) {
			t.Fatalf("packet %d overflowed a queue that should hold the burst", i)
		}
	}
	r.tick() // the very first tick may only release a few milliseconds' worth
	if n := len(r.sent[v]); n > 6 {
		t.Fatalf("first tick released %d packets", n)
	}
	r.now += 2 * msNs
	r.run(400 * time.Millisecond)
	times := r.sent[v]
	if len(times) != 100 {
		t.Fatalf("%d of 100 packets sent", len(times))
	}
	start := times[0]
	if span := time.Duration(times[99] - start); span < 190*time.Millisecond || span > 290*time.Millisecond {
		t.Fatalf("burst spread over %v, want about 235 ms", span)
	}
	// At no point may the sent bytes run ahead of rate x elapsed + one burst window + a packet.
	rate := 468750.0
	for i, at := range times {
		allowed := rate*float64(at-start)/1e9 + rate*0.005 + 2*1100
		if float64((i+1)*1100) > allowed {
			t.Fatalf("packet %d at +%v: %d bytes sent, allowed %.0f", i, time.Duration(at-start), (i+1)*1100, allowed)
		}
	}
	if r.vp.queued.Load() != 0 {
		t.Fatal("queued counter did not return to zero")
	}
}

func TestPacerFloorRate(t *testing.T) {
	r := newPacerRig()
	v, st := &sess{}, streamAt(0) // nothing observed yet: 600 kbit/s floor = 75 kB/s
	for i := 0; i < 30; i++ {
		r.vp.enqueue(v, st, payload(1000))
	}
	r.run(200 * time.Millisecond)
	if got := r.size[v]; got < 12000 || got > 17000 {
		t.Fatalf("%d bytes in 200 ms at the floor rate, want about 15000", got)
	}
}

func TestPacerOverflowDropsOldest(t *testing.T) {
	r := newPacerRig()
	v, st := &sess{}, streamAt(0)
	overflowed := false
	for i := 0; i < maxQueuePackets+10; i++ {
		p := payload(10)
		p[0], p[1] = byte(i>>8), byte(i)
		if r.vp.enqueue(v, st, p) {
			overflowed = true
		}
	}
	if !overflowed {
		t.Fatal("no overflow reported past the packet bound")
	}
	if n := r.vp.queued.Load(); n != maxQueuePackets {
		t.Fatalf("%d queued, want %d", n, maxQueuePackets)
	}
	r.tick()
	r.now += 2 * msNs
	r.tick()
	first := r.vp.queues[qkey{v, st}].items[r.vp.queues[qkey{v, st}].head]
	if int(first[0])<<8|int(first[1]) < 10 {
		t.Fatal("the oldest packets were kept")
	}

	// The byte bound: 300 ms of the drain rate, but never below 256 KiB.
	r2 := newPacerRig()
	st2 := streamAt(0)
	for i := 0; i < 300; i++ {
		over := r2.vp.enqueue(v, st2, payload(1000))
		if i < 250 && over {
			t.Fatalf("overflow after only %d packets", i)
		}
		if i == 299 && !over {
			t.Fatal("no overflow after 300 kB queued at the floor rate")
		}
	}
}

func TestPacerAggregateCap(t *testing.T) {
	r := newPacerRig()
	r.vp.limitBps.Store(100_000) // 800 kbit/s in total
	a, b, st := &sess{}, &sess{}, streamAt(20000)
	for i := 0; i < 500; i++ {
		r.vp.enqueue(a, st, payload(1000))
		r.vp.enqueue(b, st, payload(1000))
	}
	r.run(2 * time.Second)
	total := r.size[a] + r.size[b]
	if total > 2*100_000+10_000 || total < 2*100_000-10_000 {
		t.Fatalf("%d bytes in 2 s under a 100 kB/s cap", total)
	}
	if d := r.size[a] - r.size[b]; d > 4000 || d < -4000 {
		t.Fatalf("unfair split %d / %d", r.size[a], r.size[b])
	}
	// Lifting the cap releases the rest at the queues' own rates.
	r.vp.limitBps.Store(0)
	r.run(500 * time.Millisecond)
	if r.size[a]+r.size[b] <= total+50_000 {
		t.Fatal("cap not lifted")
	}
}

func TestPacerQueuesAreIndependentAndDroppable(t *testing.T) {
	r := newPacerRig()
	a, b := &sess{}, &sess{}
	s1, s2 := streamAt(0), streamAt(0)
	r.vp.enqueue(a, s1, payload(100))
	r.vp.enqueue(a, s2, payload(100))
	r.vp.enqueue(b, s1, payload(100))
	if r.vp.queued.Load() != 3 {
		t.Fatal("count")
	}
	r.vp.dropKey(a, s1)
	r.vp.dropViewer(b)
	if r.vp.queued.Load() != 1 {
		t.Fatalf("%d queued after drops", r.vp.queued.Load())
	}
	r.vp.dropStream(s2)
	if r.vp.queued.Load() != 0 || len(r.vp.queues) != 0 || len(r.vp.list) != 0 {
		t.Fatal("pacer kept state of dropped queues")
	}
	r.run(20 * time.Millisecond)
	if len(r.sent) != 0 {
		t.Fatal("dropped packets were sent")
	}
}

func TestPacerQueueRingCompacts(t *testing.T) {
	q := &vq{}
	for round := 0; round < 5; round++ {
		for i := 0; i < 1000; i++ {
			q.push(payload(1))
		}
		for q.len() > 10 {
			q.pop()
		}
	}
	if cap(q.items) > 4096 || q.bytes != q.len() {
		t.Fatalf("cap %d bytes %d len %d", cap(q.items), q.bytes, q.len())
	}
}

// A sharer's video is limited to a burst of 600 packets and a refill of 1500 a
// second; ViewerFeedback has its own bucket (50, refilling 50 a second). With
// explicit times the limiter is exact: no machine can make it let more or fewer
// through.
func TestVideoAndFeedbackBucketsAreExact(t *testing.T) {
	now := time.Unix(1_000_000, 0).UnixNano()
	take := func(v *voiceLimiter, at int64, rate, burst float64, n int) (ok int) {
		for i := 0; i < n; i++ {
			if v.allowAt(at, rate, burst) {
				ok++
			}
		}
		return
	}
	var v voiceLimiter
	if n := take(&v, now, videoRate, videoBurst, 1500); n != 600 {
		t.Fatalf("a burst of 1500 video packets let %d through, want the burst of 600", n)
	}
	// 100 ms later the bucket holds 150 tokens.
	if n := take(&v, now+int64(100*time.Millisecond), videoRate, videoBurst, 1500); n != 150 {
		t.Fatalf("after 100 ms %d packets were let through, want 150", n)
	}
	// A long pause refills it to the burst and no further.
	if n := take(&v, now+int64(time.Hour), videoRate, videoBurst, 1500); n != 600 {
		t.Fatalf("after a long pause %d packets were let through, want 600", n)
	}
	var f voiceLimiter
	if n := take(&f, now, feedbackRL, feedbackB, 300); n != 50 {
		t.Fatalf("a burst of 300 feedback messages let %d through, want 50", n)
	}
	var a voiceLimiter
	if n := take(&a, now, audioRate, audioBurst, 300); n != 50 {
		t.Fatalf("a burst of 300 share sound packets let %d through, want 50", n)
	}
}

// A keyframe is asked of the sharer at most once per keyframeInterval, however
// often viewers ask; the asking is remembered until it can be sent.
func TestKeyframeRequestsOfTheSharerAreSpacedOut(t *testing.T) {
	st := &stream{epoch: 1}
	now := time.Unix(1_000_000, 0).UnixNano()
	var o fbOut
	flags := func(at int64) (byte, bool) {
		if !st.feedbackDue(at, 20, &o, 0) {
			return 0, false
		}
		f, err := proto.ParseSharerFeedback(o.buf[:o.n], nil)
		if err != nil {
			t.Fatal(err)
		}
		return f.Flags, true
	}
	st.kfWanted = true
	if f, ok := flags(now); !ok || f&proto.FeedbackKeyframe == 0 {
		t.Fatalf("first request not sent: %v %v", f, ok)
	}
	st.kfWanted = true
	if f, ok := flags(now + int64(500*time.Millisecond)); ok && f&proto.FeedbackKeyframe != 0 {
		t.Fatal("a second keyframe request within the interval")
	}
	if !st.kfWanted {
		t.Fatal("the wish was forgotten")
	}
	if f, ok := flags(now + int64(keyframeInterval)); !ok || f&proto.FeedbackKeyframe == 0 {
		t.Fatalf("the remembered request was not sent after the interval: %v %v", f, ok)
	}
}

// pacedRoom is a host with a sharer a and a watcher w (both raw clients).
func pacedRoom(t *testing.T) (*host, *sclient, *sclient) {
	h := newHost(t, hostOpts{})
	a, w := h.shareMember(t), h.shareMember(t)
	a.startShare(t, h, 1)
	w.watch(t, h, a)
	return h, a, w
}

func keyframeRequests(a *sclient) (n int) {
	for _, f := range a.feedbacks() {
		if f.Flags&proto.FeedbackKeyframe != 0 {
			n++
		}
	}
	return n
}

// TestVideoBurstIsSpreadAndVoiceIsNotDelayed sends a burst of video through
// the real server while a talker's voice reaches the same viewer: the video
// must wait in the relay's queue, the voice must not wait behind it.
//
// The relay's output is held back, so that "the video is still queued while the
// voice arrives" is a fact. Virtual time makes the voice's delay exact: it comes
// out of the relay in the very instant it went in. How fast the queue drains is
// covered with a simulated clock by the TestPacer tests above.
func TestVideoBurstIsSpreadAndVoiceIsNotDelayed(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		a, w, v := h.shareMember(t), h.shareMember(t), h.shareMember(t)
		a.startShare(t, h, 1)
		w.watch(t, h, a)
		w.clear()

		const packets = 200
		h.srv.vp.limitBps.Store(1)
		for seq := uint16(1); seq <= packets; seq++ {
			a.sendVideo(1, seq, 1000, 0)
		}
		settle()
		// The pacer lets the first few packets of a burst out before its token
		// bucket runs dry; with the output held back that is all that may leave.
		const leak = 5
		if q := h.srv.vp.queued.Load(); q < packets-leak {
			t.Fatalf("%d video packets queued, want about all %d", q, packets)
		}

		// Now v talks, with the video still waiting.
		const frames = 6
		sentAt := make([]time.Time, frames+1)
		for i := 1; i <= frames; i++ {
			sentAt[i] = time.Now()
			v.send(appendVoiceC2S(uint16(i), 0, make([]byte, 60)))
			advance(20 * time.Millisecond)
		}
		var heard []got
		w.mu.Lock()
		for _, g := range w.in {
			if g.p[0] == proto.MsgVoiceS2C {
				heard = append(heard, g)
			}
		}
		w.mu.Unlock()
		if len(heard) != frames {
			t.Fatalf("the watcher heard %d of %d voice frames", len(heard), frames)
		}
		for i, g := range heard {
			if !g.at.Equal(sentAt[i+1]) {
				t.Fatalf("voice frame %d came out %v after it went in, want no delay behind the video", i+1, g.at.Sub(sentAt[i+1]))
			}
		}
		if q := h.srv.vp.queued.Load(); q < packets-leak {
			t.Fatalf("only %d video packets were still queued when the voice arrived", q)
		}
		if n := len(w.videoSeqs(false)); n > leak {
			t.Fatalf("%d video packets came through while the output was held back", n)
		}

		// Let the video out: all of it arrives, in order, spread over time.
		h.srv.vp.limitBps.Store(0)
		released := time.Now()
		advanceUntil(t, 5*time.Second, 2*time.Millisecond, "all video", func() bool { return len(w.videoSeqs(false)) == packets })
		span := time.Since(released)
		// The queue drains at the stream's rate (the sharer's own peak, at least the
		// 75 kB/s floor, plus headroom), so 200 kB are spread over some 200 ms and
		// not delivered at once.
		if span < 150*time.Millisecond {
			t.Fatalf("200 kB of video left the relay in %v: it was not paced", span)
		}
		if !slices.IsSorted(w.videoSeqs(false)) {
			t.Fatal("video arrived out of order")
		}
	})
}

// A sharer may send 600 video packets in a burst (and 1500 a second after
// that). Time does not pass between the packets here, so the number the relay
// keeps is exactly the burst. Bucket arithmetic is in TestVideoAndFeedbackBucketsAreExact.
func TestVideoRateLimits(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		a, b, w := h.shareMember(t), h.shareMember(t), h.shareMember(t)
		a.startShare(t, h, 1)
		w.watch(t, h, a)

		const packets = 1500 // more than the burst plus a second's refill, so a bigger burst shows
		dgs := make([][]byte, packets)
		for i := range dgs {
			seq := uint16(i + 1)
			p := appendVideoC2S(proto.VideoHeader{Stream: 1, Seq: seq, Frame: seq, Frag: 0, Frags: 1, TS: uint32(seq)}, make([]byte, 20))
			dg, err := a.ps.AppendData(nil, p)
			if err != nil {
				t.Fatal(err)
			}
			dgs[i] = dg
		}
		for _, dg := range dgs {
			a.conn.WriteToUDPAddrPort(dg, a.srv)
		}
		settle()
		sc := h.sessOf(t, a.uid)
		cached := func() (n int) {
			h.srv.sh.mu.Lock()
			defer h.srv.sh.mu.Unlock()
			for _, s := range sc.sh.ring {
				if s.p != nil {
					n++
				}
			}
			return n
		}
		if n := cached(); n != int(videoBurst) {
			t.Fatalf("%d of %d packets accepted, want exactly the burst of %d", n, packets, int(videoBurst))
		}

		// Video from a user that does not share goes nowhere.
		for seq := uint16(1); seq <= 20; seq++ {
			b.sendVideo(1, seq, 100, 0)
		}
		settle()
		if h.streams() > 1 || h.sessOf(t, b.uid).sh != nil {
			t.Fatal("non-sharer got a stream")
		}
	})
}

func TestViewerFeedbackHasItsOwnBucket(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		a, b := h.shareMember(t), h.shareMember(t)
		a.startShare(t, h, 1)
		b.watch(t, h, a)
		for i := 0; i < 300; i++ {
			b.viewerFeedback(a, 1, 0)
		}
		settle()
		// The control bucket is untouched: ping, watch and share state still work at once.
		b.clear()
		b.send(proto.AppendPing(nil, proto.Ping{TimestampMs: 4242}))
		settle()
		if b.count(proto.MsgPong) == 0 {
			t.Fatal("no pong after a feedback flood")
		}
		sc := h.sessOf(t, b.uid)
		sc.cl.mu.Lock()
		tokens := sc.cl.tokens
		sc.cl.mu.Unlock()
		if tokens < ctlBurst-5 {
			t.Fatalf("control bucket down to %.1f tokens", tokens)
		}
		// and the flood itself was cut to the feedback bucket
		sc.fbl.mu.Lock()
		left := sc.fbl.tokens
		sc.fbl.mu.Unlock()
		if left >= 1 {
			t.Fatalf("feedback bucket not empty after 300 messages: %.1f tokens", left)
		}
	})
}

func TestQueueOverflowRequestsKeyframe(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h, a, w := pacedRoom(t)
		advanceUntil(t, 100*time.Millisecond, 2*time.Millisecond, "keyframe for the new viewer", func() bool { return keyframeRequests(a) == 1 })
		advance(keyframeInterval) // let the request limiter reopen
		// Hold the relay's output back while the burst comes in: a queue overflows
		// only when packets arrive faster than the pacer releases them.
		h.srv.vp.limitBps.Store(1)
		for seq := uint16(1); seq <= 560; seq++ { // 280 kB: more than a queue holds (256 KiB)
			a.sendVideo(1, seq, 500, 0)
		}
		advanceUntil(t, 100*time.Millisecond, 2*time.Millisecond, "keyframe after the overflow", func() bool { return keyframeRequests(a) == 2 })
		h.srv.vp.limitBps.Store(0)
		advanceUntil(t, 10*time.Second, 10*time.Millisecond, "queue drained", func() bool { return h.srv.vp.queued.Load() == 0 })
		if n := len(w.videoSeqs(false)); n >= 560 || n < 100 {
			t.Fatalf("%d packets delivered; the oldest should have been dropped", n)
		}
	})
}

// TestPacedKeyframeAfterIdleIsNotQueuedOrDropped is the regression test for the
// keyframe storm: on a static screen the observed input rate is tiny, so a
// large keyframe that the sharer itself paces at 1.5 Mbit/s must still pass
// through the relay with no extra delay, no drops and no keyframe request.
func TestPacedKeyframeAfterIdleIsNotQueuedOrDropped(t *testing.T) {
	bubble(t, func(t *testing.T) {
		_, a, w := pacedRoom(t)
		advanceUntil(t, 100*time.Millisecond, 2*time.Millisecond, "keyframe for the new viewer", func() bool { return keyframeRequests(a) == 1 })

		// A static screen: a tiny refresh per second pulls the input rate to ~0.
		seq := uint16(0)
		for i := 0; i < 3; i++ {
			seq++
			a.sendVideo(1, seq, 100, 0)
			advance(700 * time.Millisecond)
		}
		before := keyframeRequests(a)
		w.clear()

		// One 150 kB keyframe, 150 fragments of 1000 bytes paced at 1.5 Mbit/s.
		const frags, size = 150, 1000
		gap := time.Duration(size) * 8 * time.Second / 1_500_000 // size*8 bits at 1.5 Mbit/s
		sentAt := map[uint16]time.Time{}
		first := seq + 1
		for i := 0; i < frags; i++ {
			seq++
			sentAt[seq] = time.Now()
			a.sendVideo(1, seq, size, proto.VideoKeyframe)
			advance(gap)
		}
		advance(keyframeInterval + 300*time.Millisecond) // a keyframe request would be sent within a second
		if got := len(w.videoSeqs(false)); got != frags {
			t.Fatalf("%d of %d fragments delivered; the pacer dropped some", got, frags)
		}
		if n := keyframeRequests(a) - before; n != 0 {
			t.Fatalf("%d keyframe requests caused by one normal keyframe", n)
		}
		var worst time.Duration
		w.mu.Lock()
		for _, g := range w.in {
			if g.p[0] != proto.MsgVideoS2C {
				continue
			}
			if _, hd, _, err := parseVideoS2C(g.p); err == nil && hd.Seq >= first {
				worst = max(worst, g.at.Sub(sentAt[hd.Seq]))
			}
		}
		w.mu.Unlock()
		t.Logf("worst relay delay of a paced 150 kB keyframe: %v", worst)
		if worst > 5*videoTick { // 10 ms of virtual time; the old test allowed 120 ms of a busy machine
			t.Fatalf("paced keyframe delayed by up to %v in the relay", worst)
		}
	})
}
