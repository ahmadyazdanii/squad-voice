package audio

import (
	"math"
	"math/rand"
	"sync"
	"testing"
)

// ramp is the reference: sample i has value i (exact in float32 below 2^24).
// A Take then shows exactly which samples it got.
type sim struct {
	p       *RefPairer
	next    float32 // next sample the producer writes
	frames  [][]float32
	pending int // samples the device has produced but not yet delivered
}

func newSim(target int) *sim {
	p := NewRefPairer(target)
	p.SetLive(true)
	return &sim{p: p, next: 1}
}

func (s *sim) write(n int) {
	buf := make([]float32, n)
	for i := range buf {
		buf[i] = s.next
		s.next++
	}
	s.p.Write(buf)
}

func (s *sim) take() []float32 {
	f := make([]float32, FrameSamples)
	s.p.Take(f)
	s.frames = append(s.frames, f)
	return f
}

// contiguous reports whether every frame after skip is the direct continuation
// of the previous one (no sample missing or repeated).
func (s *sim) contiguous(from int) (breaks int) {
	for i := from + 1; i < len(s.frames); i++ {
		if s.frames[i][0] != s.frames[i-1][FrameSamples-1]+1 {
			breaks++
		}
	}
	return
}

func TestPairSteadyDelivery(t *testing.T) {
	s := newSim(0)
	// 10 ms packets, a Take every 20 ms, 10 s.
	for ms := 0; ms < 10000; ms += 10 {
		s.write(480)
		if ms%20 == 10 {
			s.take()
		}
	}
	st := s.p.Stats()
	if st.Underruns != 0 || st.Overruns != 0 || st.Slips != 0 {
		t.Fatalf("steady stream disturbed: %+v", st)
	}
	if st.Fill != RefTarget+480 && st.Fill != RefTarget {
		t.Logf("fill %d", st.Fill)
	}
	if b := s.contiguous(3); b != 0 {
		t.Fatalf("%d discontinuities", b)
	}
	// The first frames are zeros while priming, then real samples.
	var real int
	for _, f := range s.frames {
		if f[0] != 0 {
			real++
		}
	}
	if real < len(s.frames)-4 {
		t.Fatalf("only %d of %d frames carried reference", real, len(s.frames))
	}
}

func TestPairJitterAndBursts(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	s := newSim(0)
	// The producer delivers whatever has accumulated at random times (up to
	// 15 ms late, so bursts of 1-3 packets); the consumer is on a 20 ms grid.
	var produced, delivered int
	nextDeliver := 0
	for ms := 0; ms < 60000; ms++ {
		produced += 48
		if ms >= nextDeliver {
			s.write(produced - delivered)
			delivered = produced
			nextDeliver = ms + 5 + rng.Intn(11)
		}
		if ms%20 == 19 {
			s.take()
		}
	}
	st := s.p.Stats()
	t.Logf("%+v", st)
	if st.Underruns != 0 || st.Overruns != 0 {
		t.Fatalf("jitter within the margin was counted as trouble: %+v", st)
	}
	if b := s.contiguous(5); b > int(st.Slips) {
		t.Fatalf("%d discontinuities but only %d slips", b, st.Slips)
	}
}

func TestPairStallUnderrunAndRecovery(t *testing.T) {
	s := newSim(0)
	run := func(ms int) {
		for i := 0; i < ms; i += 10 {
			s.write(480)
			if (i/10)%2 == 1 {
				s.take()
			}
		}
	}
	run(2000)
	if st := s.p.Stats(); st.Underruns != 0 {
		t.Fatalf("before the stall: %+v", st)
	}
	// The loopback thread stalls for 300 ms: the microphone keeps asking.
	for i := 0; i < 15; i++ {
		s.take()
	}
	st := s.p.Stats()
	if st.Underruns != 1 {
		t.Fatalf("stall counted %d underruns, want 1 (then it waits to refill)", st.Underruns)
	}
	n := len(s.frames)
	// The producer catches up: its backlog arrives at once, then it carries on.
	s.write(300 * 48)
	run(2000)
	if st := s.p.Stats(); st.Underruns != 1 {
		t.Fatalf("recovery caused more underruns: %+v", st)
	}
	// After the catch-up the stream is real again and continuous.
	if b := s.contiguous(n + 3); b > int(s.p.Stats().Slips) {
		t.Fatalf("%d discontinuities after recovery", b)
	}
	last := s.frames[len(s.frames)-1]
	if last[0] == 0 {
		t.Fatal("still returning zeros after recovery")
	}
}

func TestPairUnderrunPadsZeros(t *testing.T) {
	p := NewRefPairer(0)
	p.SetLive(true)
	// Prime, then take with only part of a frame in the ring.
	p.Write(make([]float32, 3*FrameSamples))
	dst := make([]float32, FrameSamples)
	p.Take(dst) // primed; fill 2 frames left
	for i := range dst {
		dst[i] = 9
	}
	part := make([]float32, 100)
	for i := range part {
		part[i] = 0.5
	}
	p.r = p.w // empty the ring by hand
	p.Write(part)
	p.Take(dst)
	if dst[0] != 0.5 || dst[99] != 0.5 || dst[100] != 0 || dst[FrameSamples-1] != 0 {
		t.Fatalf("underrun frame wrong: %v %v %v %v", dst[0], dst[99], dst[100], dst[FrameSamples-1])
	}
	if p.Stats().Underruns != 1 {
		t.Fatalf("%+v", p.Stats())
	}
}

func TestPairOverrunDropsOldest(t *testing.T) {
	s := newSim(0)
	for i := 0; i < 5; i++ { // prime and run a little
		s.write(960)
		s.take()
	}
	// The microphone thread stalls for a second while the loopback goes on.
	for i := 0; i < 100; i++ {
		s.write(480)
	}
	f := s.take()
	st := s.p.Stats()
	if st.Overruns != 1 {
		t.Fatalf("overruns %d, want 1: %+v", st.Overruns, st)
	}
	// The frame returned is the oldest that was kept: close to the newest
	// samples, not second-old data.
	newest := s.next - 1
	if lag := newest - f[FrameSamples-1]; lag > float32(RefTarget+10) || lag < float32(RefTarget-10) {
		t.Fatalf("after an overrun the frame ends %v samples behind the newest, want about %d", lag, RefTarget)
	}
	if st.Fill > RefTarget+10 {
		t.Fatalf("fill %d after overrun", st.Fill)
	}
}

func TestPairClockDifferenceHoldsFill(t *testing.T) {
	for _, ppm := range []float64{-300, -80, 80, 300} {
		s := newSim(0)
		// The producer's clock is ppm faster than the consumer's; 10 minutes,
		// in 10 ms steps.
		acc := 0.0
		for step := 0; step < 60000; step++ {
			acc += 480 * (1 + ppm*1e-6)
			n := int(acc)
			acc -= float64(n)
			s.write(n)
			if step%2 == 1 {
				s.take()
			}
		}
		st := s.p.Stats()
		if st.Underruns != 0 || st.Overruns != 0 {
			t.Errorf("%+0.f ppm: %+v", ppm, st)
		}
		if math.Abs(float64(st.Fill-RefTarget)) > 1000 {
			t.Errorf("%+0.f ppm: fill %d drifted from %d", ppm, st.Fill, RefTarget)
		}
		// Expected slips: the clock difference over 10 minutes, in samples.
		want := math.Abs(ppm)*1e-6*48000*600 - refDeadband // the first 10 ms of drift is inside the dead band
		if got := float64(st.Slips); got < want*0.9-10 || got > want*1.1+10 {
			t.Errorf("%+0.f ppm: %d slips, expected about %.0f", ppm, st.Slips, want)
		}
	}
}

func TestPairNotLiveGivesZerosAndStartStop(t *testing.T) {
	p := NewRefPairer(0)
	dst := make([]float32, FrameSamples)
	for i := range dst {
		dst[i] = 1
	}
	p.Write(make([]float32, 5000)) // ignored while not live
	p.Take(dst)
	for _, v := range dst {
		if v != 0 {
			t.Fatal("not live: want zeros")
		}
	}
	if st := p.Stats(); st.Underruns != 0 || st.Fill != 0 || st.Live {
		t.Fatalf("%+v", st)
	}
	p.SetLive(true)
	x := make([]float32, 3*FrameSamples)
	for i := range x {
		x[i] = 1
	}
	p.Write(x)
	p.Take(dst)
	if dst[0] != 1 || p.Stats().Underruns != 0 {
		t.Fatalf("after start: %v %+v", dst[0], p.Stats())
	}
	p.SetLive(false)
	p.Take(dst)
	if dst[0] != 0 || p.Stats().Fill != 0 {
		t.Fatal("stop must empty the ring")
	}
	// A second start does not see old samples.
	p.SetLive(true)
	p.Write(x[:100])
	p.Take(dst)
	if dst[0] != 0 {
		t.Fatal("old reference leaked into a new run")
	}
	p.Reset()
	if p.Stats().Fill != 0 {
		t.Fatal("Reset left samples")
	}
}

func TestPairLateStartSkipsBacklog(t *testing.T) {
	s := newSim(0)
	s.write(20000) // 0.4 s piled up before the first Take
	f := s.take()
	if lag := s.next - 1 - f[FrameSamples-1]; lag != RefTarget {
		t.Fatalf("first frame ends %v behind the newest, want %d", lag, RefTarget)
	}
	if st := s.p.Stats(); st.Overruns != 0 || st.Underruns != 0 {
		t.Fatalf("a late start is not trouble: %+v", st)
	}
}

func TestPairConcurrent(t *testing.T) {
	p := NewRefPairer(0)
	p.SetLive(true)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		x := make([]float32, 480)
		for i := 0; i < 3000; i++ {
			p.Write(x)
		}
	}()
	go func() {
		defer wg.Done()
		d := make([]float32, FrameSamples)
		for i := 0; i < 1500; i++ {
			p.Take(d)
		}
	}()
	wg.Wait()
	_ = p.Stats()
}

func TestPairTakeDoesNotAllocate(t *testing.T) {
	p := NewRefPairer(0)
	p.SetLive(true)
	x := make([]float32, FrameSamples)
	d := make([]float32, FrameSamples)
	p.Write(make([]float32, 4*FrameSamples))
	if a := testing.AllocsPerRun(200, func() { p.Write(x); p.Take(d) }); a != 0 {
		t.Fatalf("%v allocations", a)
	}
}
