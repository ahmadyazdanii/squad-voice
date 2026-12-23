package engine

import (
	"math"
	"math/rand"
	"testing"

	"squadvoice/internal/aec"
	"squadvoice/internal/audio"
	"squadvoice/internal/dsp"
)

// A speech-like signal: a jittery 110-140 Hz pulse train through three formant
// resonators, switched on and off like syllables.
func speechLike(n int, seed int64, rms float64) []float32 {
	rng := rand.New(rand.NewSource(seed))
	out := make([]float64, n)
	type bq struct{ a1, a2, b0, z1, z2 float64 }
	res := func(f, bw float64) bq {
		r := math.Exp(-math.Pi * bw / audio.SampleRate)
		th := 2 * math.Pi * f / audio.SampleRate
		return bq{a1: 2 * r * math.Cos(th), a2: -r * r, b0: 1 - r}
	}
	fm := []bq{res(500, 90), res(1500, 120), res(2600, 160)}
	next, f0 := 0.0, 120.0
	env, tgt := 0.0, 1.0
	for i := 0; i < n; i++ {
		if i%(audio.SampleRate/8) == 0 {
			tgt = float64(rng.Intn(3)) / 2 // 0, 0.5 or 1
			f0 = 110 + 30*rng.Float64()
		}
		env += (tgt - env) * 0.001
		x := 0.0
		if float64(i) >= next {
			x = 1
			next += audio.SampleRate / f0 * (0.97 + 0.06*rng.Float64())
		}
		x += 0.02 * rng.NormFloat64()
		y := 0.0
		for k := range fm {
			z := fm[k].b0*x + fm[k].a1*fm[k].z1 + fm[k].a2*fm[k].z2
			fm[k].z2, fm[k].z1 = fm[k].z1, z
			y += z
		}
		out[i] = y * env
	}
	var e float64
	for _, v := range out {
		e += v * v
	}
	g := rms / math.Sqrt(e/float64(n)+1e-30)
	res32 := make([]float32, n)
	for i, v := range out {
		res32[i] = float32(v * g)
	}
	return res32
}

// echoOf plays ref through a small room: 60 ms of delay and a few reflections.
func echoOf(ref []float32, gain float64) []float32 {
	taps := []struct {
		ms  float64
		amp float64
	}{{60, 1}, {63, -0.5}, {67, 0.35}, {72, -0.25}, {80, 0.15}, {95, -0.08}}
	out := make([]float32, len(ref))
	for _, t := range taps {
		d := int(t.ms * audio.SampleRate / 1000)
		for i := d; i < len(ref); i++ {
			out[i] += float32(gain*t.amp) * ref[i-d]
		}
	}
	return out
}

func powerDB(x []float32) float64 {
	var e float64
	for _, v := range x {
		e += float64(v) * float64(v)
	}
	return 10 * math.Log10(e/float64(len(x))+1e-30)
}

type chainRun struct {
	out    []float32
	pair   audio.PairStats
	hpOnly []float32
}

// runChain feeds mic through the capture chain frame by frame. The reference
// reaches the chain through a RefPairer, written in 10 ms packets as the
// loopback thread would. When echo is true the real canceller runs (with the
// asynchronous delay estimator, waited for after every frame so the run is
// reproducible); offAt > 0 switches it off at that frame.
func runChain(mic, ref []float32, echo bool, offAt int) chainRun {
	pair := audio.NewRefPairer(0)
	pair.SetLive(true)
	ch := dsp.NewCaptureChain()
	ch.Noise, ch.AutoGain = dsp.NoiseOff, false
	ch.Gate = dsp.NewGateSeeded(1) // the default is seeded at random
	ref10 := func(i int) {         // the loopback delivers the 20 ms ending at the end of frame i
		pair.Write(ref[i*audio.FrameSamples : i*audio.FrameSamples+480])
		pair.Write(ref[i*audio.FrameSamples+480 : (i+1)*audio.FrameSamples])
	}
	var canc *aec.Canceller
	if echo {
		canc = aec.New(aec.Config{AsyncDelay: true})
		defer canc.Close()
		ch.SetEcho(canc, pair.Take)
	}
	n := len(mic) / audio.FrameSamples
	res := chainRun{out: make([]float32, len(mic))}
	// A second chain without any echo handling, for comparison.
	plain := dsp.NewCaptureChain()
	plain.Noise, plain.AutoGain = dsp.NoiseOff, false
	plain.Gate = dsp.NewGateSeeded(1)
	res.hpOnly = make([]float32, len(mic))
	frame := make([]float32, audio.FrameSamples)
	for i := 0; i < n; i++ {
		ref10(i)
		if offAt > 0 && i == offAt {
			ch.SetEcho(nil, nil)
		}
		fr := mic[i*audio.FrameSamples : (i+1)*audio.FrameSamples]
		copy(frame, fr)
		ch.Process(frame, false)
		copy(res.out[i*audio.FrameSamples:], frame)
		if canc != nil {
			canc.Flush()
		}
		copy(frame, fr)
		plain.Process(frame, false)
		copy(res.hpOnly[i*audio.FrameSamples:], frame)
	}
	res.pair = pair.Stats()
	return res
}

func echoScene(sec float64) (mic, ref, echo, near []float32) {
	n := int(sec*audio.SampleRate) / audio.FrameSamples * audio.FrameSamples
	// The reference is what the speakers play; the loopback is one frame
	// "behind" the microphone (see RefPairer), which only adds to the delay.
	ref = speechLike(n, 11, 0.1)
	echo = echoOf(ref, 0.4)
	near = make([]float32, n)
	ns := speechLike(n, 12, 0.1)
	for i := int(9 * audio.SampleRate); i < n; i++ {
		near[i] = ns[i]
	}
	rng := rand.New(rand.NewSource(13))
	mic = make([]float32, n)
	for i := range mic {
		mic[i] = echo[i] + near[i] + float32(0.001*rng.NormFloat64())
	}
	return
}

func TestCaptureChainCancelsEchoWhenOn(t *testing.T) {
	mic, ref, _, _ := echoScene(12)
	on := runChain(mic, ref, true, 0)
	off := runChain(mic, ref, false, 0)

	a, b := 4*audio.SampleRate, 8*audio.SampleRate // echo only, after convergence
	before := powerDB(off.out[a:b])
	after := powerDB(on.out[a:b])
	t.Logf("echo only 4-8 s: %.1f dB without, %.1f dB with the canceller: %.1f dB reduction; pairer %+v", before, after, before-after, on.pair)
	if before-after < 20 {
		t.Errorf("echo reduced by %.1f dB, want at least 20", before-after)
	}
	if on.pair.Underruns != 0 || on.pair.Overruns != 0 {
		t.Errorf("the reference stream was disturbed: %+v", on.pair)
	}

	// Near-end speech (9-12 s) must survive: with the echo still playing, what
	// is left is the talker, at about the level it had.
	c, d := 10*audio.SampleRate, 12*audio.SampleRate
	nearIn, nearOut := powerDB(off.out[c:d]), powerDB(on.out[c:d])
	t.Logf("double talk 10-12 s: %.1f dB in the microphone, %.1f dB out", nearIn, nearOut)
	if nearOut < nearIn-12 {
		t.Errorf("speech lost: %.1f dB -> %.1f dB", nearIn, nearOut)
	}
}

func TestCaptureChainWithoutEchoIsUntouched(t *testing.T) {
	mic, ref, _, _ := echoScene(8)
	off := runChain(mic, ref, false, 0)
	for i := range off.out {
		if off.out[i] != off.hpOnly[i] {
			t.Fatalf("sample %d differs: %v vs %v", i, off.out[i], off.hpOnly[i])
		}
	}
	// Turned off in the middle: from then on the output is what a chain that
	// never had it gives (the high-pass filter does not see the canceller).
	mid := 5 * 50
	sw := runChain(mic, ref, true, mid)
	from := (mid + 1) * audio.FrameSamples
	for i := from; i < len(sw.out); i++ {
		if sw.out[i] != sw.hpOnly[i] {
			t.Fatalf("after switching off, sample %d differs: %v vs %v", i, sw.out[i], sw.hpOnly[i])
		}
	}
	// ...and while it was on, it did something.
	if powerDB(sw.out[3*audio.SampleRate:4*audio.SampleRate]) >= powerDB(sw.hpOnly[3*audio.SampleRate:4*audio.SampleRate])-3 {
		t.Error("the canceller changed nothing while it was on")
	}
}
