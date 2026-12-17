package server

import (
	"slices"
	"sync"
	"sync/atomic"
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
// must leave the relay spread over time, the voice without queueing behind it.
//
// Everything is timed where the relay sends (the Tap), not where the test
// client reads: a client goroutine that was not scheduled for 100 ms reads a
// whole burst at once, which says nothing about the relay. The silence
// timeout is long because this test is about video, and on a busy machine a
// stall of the whole process longer than the 1.5 s of the other tests drops
// the viewer from the room in the middle of the burst.
func TestVideoBurstIsSpreadAndVoiceIsNotDelayed(t *testing.T) {
	var wUID atomic.Uint32
	var mu sync.Mutex
	var videoAt []time.Time // when the relay sent each video packet to the viewer
	type voiceOut struct{ stamp, at time.Time }
	var voiceOuts []voiceOut
	h := newHost(t, hostOpts{
		tm: func(tm *Timings) { tm.SilenceTimeout = 30 * time.Second },
		tap: func(toServer bool, uid uint8, p []byte) {
			if toServer || len(p) == 0 || uid != uint8(wUID.Load()) {
				return
			}
			switch p[0] {
			case proto.MsgVideoS2C:
				mu.Lock()
				videoAt = append(videoAt, time.Now())
				mu.Unlock()
			case proto.MsgVoiceS2C:
				_, _, _, opus, err := parseVoiceS2C(p)
				if err != nil || len(opus) < 8 {
					return
				}
				var ts int64
				for i := 0; i < 8; i++ {
					ts |= int64(opus[i]) << (8 * i)
				}
				mu.Lock()
				voiceOuts = append(voiceOuts, voiceOut{time.Unix(0, ts), time.Now()})
				mu.Unlock()
			}
		},
	})
	a, w, v := h.shareMember(t), h.shareMember(t), h.shareMember(t)
	wUID.Store(uint32(w.uid))
	a.startShare(t, h, 1)
	w.watch(t, h, a)
	w.clear()

	// 200 kB at the 7.5 Mbit/s cap takes about 220 ms. The whole burst fits the
	// socket buffers (256 KiB to send), so a slow machine cannot lose part of it: the
	// raw clients here do not ask for repairs as the app does.
	const packets = 200
	var maxGap atomic.Int64 // the longest time between two ticks of the canary
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		tk := time.NewTicker(videoTick)
		defer tk.Stop()
		prev := time.Now()
		for {
			select {
			case <-stop:
				return
			case now := <-tk.C:
				if g := int64(now.Sub(prev)); g > maxGap.Load() {
					maxGap.Store(g)
				}
				prev = time.Now()
			}
		}
	}()
	burst := time.Now()
	for seq := uint16(1); seq <= packets; seq++ {
		a.sendVideo(1, seq, 1000, 0)
	}
	// Meanwhile v talks: 20 ms frames stamped with their send time.
	var sentVoice int
	for time.Since(burst) < 600*time.Millisecond {
		stamp := make([]byte, 60)
		ts := time.Now().UnixNano()
		for i := 0; i < 8; i++ {
			stamp[i] = byte(ts >> (8 * i))
		}
		sentVoice++
		v.send(appendVoiceC2S(uint16(sentVoice), 0, stamp))
		time.Sleep(20 * time.Millisecond)
	}
	eventually(t, 10*time.Second, "all video", func() bool { return len(w.videoSeqs(false)) == packets })
	eventually(t, 10*time.Second, "the voice", func() bool { return w.count(proto.MsgVoiceS2C) >= sentVoice-3 })

	mu.Lock()
	defer mu.Unlock()
	if len(videoAt) < packets {
		t.Fatalf("the relay sent %d video packets, the viewer got %d", len(videoAt), packets)
	}
	first, last := videoAt[0], videoAt[len(videoAt)-1]
	// The pacer keeps its rate on average: after the process stood still for a
	// while (the machine is busy) it releases what it owed, so a stalled run can
	// send the burst faster than the cap. The canary ticks as the pacer does and
	// tells such a run apart; on a run that did not stall, a short span is a fault.
	stalled := time.Duration(maxGap.Load())
	span := last.Sub(first)
	if span < 150*time.Millisecond && stalled <= 30*time.Millisecond {
		t.Fatalf("the relay sent the %d-packet burst within %v", packets, span)
	}
	// The voice that was spoken while the video drained must have left at once. A
	// frame the sender's own goroutine sent late, or one the whole process was too
	// slow to forward, is the machine's doing, so the middle frame decides: if the
	// voice waited in the video queue, most of these frames waited with it.
	var delays []time.Duration
	for _, o := range voiceOuts {
		if o.stamp.After(first) && o.stamp.Before(last.Add(-60*time.Millisecond)) {
			delays = append(delays, o.at.Sub(o.stamp))
		}
	}
	if len(delays) < 2 {
		t.Skipf("only %d voice frames were spoken while the video drained: the machine was too busy to run this test's own talker", len(delays))
	}
	slices.Sort(delays)
	if mid := delays[len(delays)/2]; mid > 40*time.Millisecond {
		t.Fatalf("voice was delayed by %v (median of %d frames) while video was queued", mid, len(delays))
	}
	if span < 150*time.Millisecond {
		t.Skipf("the relay sent the burst within %v, but the process stood still for %v meanwhile, and the pacer pays back such a stall", span, stalled)
	}
	t.Logf("burst spread over %v, voice delay median %v worst %v of %d frames", last.Sub(first), delays[len(delays)/2], delays[len(delays)-1], len(delays))
}

func TestVideoRateLimits(t *testing.T) {
	t.Parallel()
	var aUID atomic.Uint32
	var mu sync.Mutex
	var seen int // video packets of the sharer the relay has looked at
	var firstAt, lastAt time.Time
	h := newHost(t, hostOpts{tap: func(toServer bool, uid uint8, p []byte) {
		if toServer && uid == uint8(aUID.Load()) && len(p) > 0 && p[0] == proto.MsgVideoC2S {
			mu.Lock()
			if seen == 0 {
				firstAt = time.Now()
			}
			seen++
			lastAt = time.Now()
			mu.Unlock()
		}
	}})
	a, b, w := h.shareMember(t), h.shareMember(t), h.shareMember(t)
	aUID.Store(uint32(a.uid))
	a.startShare(t, h, 1)
	w.watch(t, h, a)

	// A sharer is limited to a burst of 600 video packets, and the bucket refills
	// at 1500 a second. How many of 1500 packets it lets through therefore depends on
	// how long the relay took to look at them, which on a busy machine is longer than
	// the few milliseconds of an idle one: 217 more than the burst got through on a
	// CI runner. So the expected count is computed from the time the relay itself
	// saw between the first and the last packet (its Tap runs right where it reads
	// the clock), and the packets are sealed beforehand to keep that time short.
	// The documented limits, written out so that a change of the constants in the
	// code under test is not followed by the test.
	const burst, rate = 600.0, 1500.0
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
	h.srv.sh.mu.Lock()
	cached := 0
	for _, s := range sc.sh.ring {
		if s.p != nil {
			cached++
		}
	}
	h.srv.sh.mu.Unlock()
	mu.Lock()
	n, span := seen, lastAt.Sub(firstAt)
	mu.Unlock()
	// The ring remembers 1024 packets, so that is the most that can be counted.
	countable := min(n, ringSize)
	want := min(float64(countable), burst+rate*span.Seconds())
	// The relay's clock and the Tap's differ by what runs between the two lines.
	slack := 0.03 * rate
	if float64(cached) > want+slack || float64(cached) < want-slack {
		t.Fatalf("%d of %d packets accepted, want about %.0f (burst %d plus %.0f a second for the %v the relay took)",
			cached, n, want, int(burst), rate, span)
	}

	// Video from a user that does not share goes nowhere.
	for seq := uint16(1); seq <= 20; seq++ {
		b.sendVideo(1, seq, 100, 0)
	}
	settle()
	if h.streams() > 1 || h.sessOf(t, b.uid).sh != nil {
		t.Fatal("non-sharer got a stream")
	}
	if want > float64(countable)-2*slack {
		t.Skipf("the relay took %v for the burst, long enough to refill the bucket for all of it; this run cannot tell a limiter from none", span)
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
	eventually(t, 10*time.Second, "pong after a feedback flood", func() bool { return b.count(proto.MsgPong) > 0 })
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
	// Not about silence: a stall of the whole test process longer than the usual
	// 1.5 s must not drop the viewer from the room and with it its queue.
	h := newHost(t, hostOpts{tm: func(tm *Timings) { tm.SilenceTimeout = 30 * time.Second }})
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
	eventually(t, 10*time.Second, "keyframe for the new viewer", func() bool { return keyframes() == 1 })
	time.Sleep(1100 * time.Millisecond) // let the request limiter reopen
	// Hold the relay's output back while the burst comes in. A queue overflows only
	// when packets arrive faster than the pacer releases them (up to 7.5 Mbit/s,
	// about 1.8 packets a millisecond here), so whether 560 packets overflow it
	// depended on the sending loop finishing within some 30 ms: on a busy machine it
	// is slower, the pacer keeps up, nothing overflows and no keyframe is asked for.
	// With the output held back, the overflow no longer depends on the speed of the test.
	h.srv.vp.limitBps.Store(1)
	for seq := uint16(1); seq <= 560; seq++ { // 280 kB: more than a queue holds (256 KiB)
		a.sendVideo(1, seq, 500, 0)
	}
	eventually(t, 10*time.Second, "keyframe after the overflow", func() bool { return keyframes() == 2 })
	h.srv.vp.limitBps.Store(0)
	eventually(t, 10*time.Second, "queue drained", func() bool { return h.srv.vp.queued.Load() == 0 })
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
	eventually(t, 10*time.Second, "keyframe for the new viewer", func() bool { return keyframes() == 1 })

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
	eventually(t, 10*time.Second, "keyframe delivered", func() bool {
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
		if _, hd, _, err := parseVideoS2C(g.p); err == nil && hd.Seq >= first {
			worst = max(worst, g.at.Sub(sentAt[hd.Seq]))
		}
	}
	w.mu.Unlock()
	t.Logf("worst relay delay of a paced 150 kB keyframe: %v", worst)
	if worst > 120*time.Millisecond {
		t.Fatalf("paced keyframe delayed by up to %v in the relay", worst)
	}
}
