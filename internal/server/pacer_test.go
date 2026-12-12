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

// TestVideoBurstIsSpreadAndVoiceIsNotDelayed sends a burst of video through
// the real server while a talker's voice reaches the same viewer: the video
// must arrive spread over time, the voice without queueing behind it.
func TestVideoBurstIsSpreadAndVoiceIsNotDelayed(t *testing.T) {
	h := newHost(t, hostOpts{})
	a, w, v := h.shareMember(t), h.shareMember(t), h.shareMember(t)
	a.startShare(t, h, 1)
	w.watch(t, h, a)
	w.clear()

	const packets = 250 // 250 kB at the 7.5 Mbit/s cap takes about 270 ms
	burst := time.Now()
	for seq := uint16(1); seq <= packets; seq++ {
		a.sendVideo(1, seq, 1000, 0)
	}
	// Meanwhile v talks: 20 ms frames stamped with their send time.
	var worst time.Duration
	var sentVoice int
	for time.Since(burst) < 600*time.Millisecond {
		stamp := make([]byte, 60)
		ts := time.Now().UnixNano()
		for i := 0; i < 8; i++ {
			stamp[i] = byte(ts >> (8 * i))
		}
		sentVoice++
		v.send(proto.AppendVoiceC2S(nil, uint16(sentVoice), 0, stamp))
		time.Sleep(20 * time.Millisecond)
	}
	eventually(t, 3*time.Second, "all video", func() bool { return len(w.videoSeqs(false)) == packets })

	w.mu.Lock()
	var first, last time.Time
	voices := 0
	for _, g := range w.in {
		switch g.p[0] {
		case proto.MsgVideoS2C:
			if first.IsZero() {
				first = g.at
			}
			last = g.at
		case proto.MsgVoiceS2C:
			_, _, _, opus, err := proto.ParseVoiceS2C(g.p)
			if err != nil || len(opus) < 8 {
				continue
			}
			var ts int64
			for i := 0; i < 8; i++ {
				ts |= int64(opus[i]) << (8 * i)
			}
			voices++
			worst = max(worst, g.at.Sub(time.Unix(0, ts)))
		}
	}
	w.mu.Unlock()
	if span := last.Sub(first); span < 150*time.Millisecond {
		t.Fatalf("the %d-packet burst arrived within %v", packets, span)
	}
	if voices < sentVoice-3 {
		t.Fatalf("%d of %d voice frames arrived", voices, sentVoice)
	}
	// A measured delay, not a deadline: under -race (and on a busy runner) every
	// relay hop takes several times longer, so the bound is stretched there only.
	if worst > slow(40*time.Millisecond) {
		t.Fatalf("voice was delayed up to %v while video was queued", worst)
	}
	t.Logf("burst spread over %v, worst voice delay %v", last.Sub(first), worst)
}

func TestVideoRateLimits(t *testing.T) {
	t.Parallel()
	h := newHost(t, hostOpts{})
	a, b, w := h.shareMember(t), h.shareMember(t), h.shareMember(t)
	a.startShare(t, h, 1)
	w.watch(t, h, a)

	// A sharer is limited to a burst of 600 video packets.
	burstStart := time.Now()
	for seq := uint16(1); seq <= 900; seq++ {
		a.sendVideo(1, seq, 20, 0)
	}
	burstTook := time.Since(burstStart)
	settle()
	sc := h.sessOf(t, a.uid)
	h.srv.sh.mu.Lock()
	cached := 0
	for _, s := range sc.sh.ring {
		if s.p != nil {
			cached++
		}
	}
	h.srv.sh.mu.Unlock()
	maxCached := int(videoBurst) + 150
	if raceEnabled {
		// The bucket refills at videoRate while the send loop runs, which takes
		// much longer under -race: allow the tokens earned meanwhile.
		maxCached += int(videoRate * burstTook.Seconds())
	}
	if cached > maxCached || cached < 200 {
		t.Fatalf("%d of 900 packets accepted, want about %d", cached, int(videoBurst))
	}

	// Video from a user that does not share goes nowhere.
	for seq := uint16(1); seq <= 20; seq++ {
		b.sendVideo(1, seq, 100, 0)
	}
	settle()
	if h.streams() != 1 || h.sessOf(t, b.uid).sh != nil {
		t.Fatal("non-sharer got a stream")
	}
}

func TestViewerFeedbackHasItsOwnBucket(t *testing.T) {
	t.Parallel()
	h := newHost(t, hostOpts{})
	a, b := h.shareMember(t), h.shareMember(t)
	a.startShare(t, h, 1)
	b.watch(t, h, a)
	for i := 0; i < 300; i++ {
		b.viewerFeedback(a, 1, 0)
	}
	// The control bucket is untouched: ping, watch and share state still work at once.
	b.clear()
	b.send(proto.AppendPing(nil, proto.Ping{TimestampMs: 4242}))
	eventually(t, time.Second, "pong after a feedback flood", func() bool { return b.count(proto.MsgPong) > 0 })
	sc := h.sessOf(t, b.uid)
	if !sc.cl.allowAt(time.Now().UnixNano(), ctlRate, ctlBurst) {
		t.Fatal("control bucket empty")
	}
	sc.cl.mu.Lock()
	tokens := sc.cl.tokens
	sc.cl.mu.Unlock()
	if tokens < ctlBurst-5 {
		t.Fatalf("control bucket down to %.1f tokens", tokens)
	}
}

func TestQueueOverflowRequestsKeyframe(t *testing.T) {
	t.Parallel()
	h := newHost(t, hostOpts{})
	a, w := h.shareMember(t), h.shareMember(t)
	a.startShare(t, h, 1)
	w.watch(t, h, a)
	keyframes := func() (n int) {
		for _, f := range a.feedbacks() {
			if f.Flags&proto.FeedbackKeyframe != 0 {
				n++
			}
		}
		return n
	}
	eventually(t, 2*time.Second, "keyframe for the new viewer", func() bool { return keyframes() == 1 })
	time.Sleep(1100 * time.Millisecond)       // let the request limiter reopen
	for seq := uint16(1); seq <= 560; seq++ { // 280 kB: more than a queue holds (256 KiB)
		a.sendVideo(1, seq, 500, 0)
	}
	eventually(t, 2*time.Second, "keyframe after the overflow", func() bool { return keyframes() == 2 })
	eventually(t, 3*time.Second, "queue drained", func() bool { return h.srv.vp.queued.Load() == 0 })
	if n := len(w.videoSeqs(false)); n >= 560 || n < 100 {
		t.Fatalf("%d packets delivered; the oldest should have been dropped", n)
	}
}

// TestPacedKeyframeAfterIdleIsNotQueuedOrDropped is the regression test for the
// keyframe storm: on a static screen the observed input rate is tiny, so a
// large keyframe that the sharer itself paces at 1.5 Mbit/s must still pass
// through the relay with no extra delay, no drops and no keyframe request.
func TestPacedKeyframeAfterIdleIsNotQueuedOrDropped(t *testing.T) {
	h := newHost(t, hostOpts{})
	a, w := h.shareMember(t), h.shareMember(t)
	a.startShare(t, h, 1)
	w.watch(t, h, a)
	keyframes := func() (n int) {
		for _, f := range a.feedbacks() {
			if f.Flags&proto.FeedbackKeyframe != 0 {
				n++
			}
		}
		return n
	}
	eventually(t, 2*time.Second, "keyframe for the new viewer", func() bool { return keyframes() == 1 })

	// A static screen: a tiny refresh per second pulls the input rate to ~0.
	seq := uint16(0)
	for i := 0; i < 3; i++ {
		seq++
		a.sendVideo(1, seq, 100, 0)
		time.Sleep(700 * time.Millisecond)
	}
	before := keyframes()
	w.clear()

	// One 150 kB keyframe, 150 fragments of 1000 bytes paced at 1.5 Mbit/s.
	const frags, size = 150, 1000
	gap := time.Duration(size) * 8 * time.Second / 1_500_000 // size*8 bits at 1.5 Mbit/s
	start := time.Now()
	sentAt := map[uint16]time.Time{}
	first := seq + 1
	for i := 0; i < frags; i++ {
		if d := time.Until(start.Add(time.Duration(i) * gap)); d > 0 {
			time.Sleep(d)
		}
		seq++
		sentAt[seq] = time.Now()
		a.sendVideo(1, seq, size, proto.VideoKeyframe)
	}
	last := seq
	eventually(t, 3*time.Second, "keyframe delivered", func() bool {
		s := w.videoSeqs(false)
		return len(s) > 0 && slices.Contains(s, last)
	})
	time.Sleep(1300 * time.Millisecond) // a keyframe request would be sent within a second
	if got := len(w.videoSeqs(false)); got != frags {
		t.Fatalf("%d of %d fragments delivered; the pacer dropped some", got, frags)
	}
	if n := keyframes() - before; n != 0 {
		t.Fatalf("%d keyframe requests caused by one normal keyframe", n)
	}
	var worst time.Duration
	w.mu.Lock()
	for _, g := range w.in {
		if g.p[0] != proto.MsgVideoS2C {
			continue
		}
		if _, hd, _, err := proto.ParseVideoS2C(g.p); err == nil && hd.Seq >= first {
			worst = max(worst, g.at.Sub(sentAt[hd.Seq]))
		}
	}
	w.mu.Unlock()
	t.Logf("worst relay delay of a paced 150 kB keyframe: %v", worst)
	// Measured delay: stretched under -race only (see the voice bound above).
	if worst > slow(120*time.Millisecond) {
		t.Fatalf("paced keyframe delayed by up to %v in the relay", worst)
	}
}
