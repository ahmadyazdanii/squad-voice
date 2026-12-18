package aec

import (
	"math"
	"math/rand"
	"testing"
)

const (
	refRMS   = 0.1   // -20 dBFS far-end speech
	nearRMS  = 0.1   // -20 dBFS near-end speech
	echoGain = 0.4   // loudspeaker + room coupling (amplitude)
	noiseRMS = 0.001 // -60 dBFS microphone noise
)

// farScene builds the far-end signal, the echo it makes at the microphone
// (reference through a room impulse response, delayed) and the microphone
// signal without anything else (echo plus noise).
func farScene(sec float64, seed int64, delayMs, rt60 float64) (ref, echo, mic []float32) {
	n := int(sec*fs) / FrameSize * FrameSize
	ref = speech(n, seed, refRMS)
	echo = convolve(ref, rir(seed+100, rt60, echoGain), int(delayMs*fs/1000))
	mic = add(echo, noise(n, seed+200, noiseRMS))
	return
}

// near returns a near-end talker, nearRMS over the time it is active, in
// [from, to) seconds of an n sample signal.
func near(n int, seed int64, from, to float64) []float32 {
	a, b := int(from*fs), min(int(to*fs), n)
	o := make([]float32, n)
	copy(o[a:b], speech(b-a, seed, nearRMS))
	return o
}

// nearGain returns how much of the clean near-end signal survives in the
// output over [from, to) seconds: the least-squares gain of out on near in dB,
// and the signal to distortion ratio in dB (near-end power over the power of
// everything else in the output). lat compensates the canceller's delay.
func nearGain(nearEnd, out []float32, lat int, from, to float64) (gainDB, sdrDB float64) {
	a, b := int(from*fs), min(int(to*fs), len(nearEnd), len(out)-lat)
	var xy, xx float64
	for i := a; i < b; i++ {
		x, y := float64(nearEnd[i]), float64(out[i+lat])
		xy += x * y
		xx += x * x
	}
	g := xy / xx
	var res float64
	for i := a; i < b; i++ {
		d := float64(out[i+lat]) - g*float64(nearEnd[i])
		res += d * d
	}
	return 20 * math.Log10(math.Abs(g)+1e-12), db(xx * g * g / (res + 1e-30))
}

func TestFarEndOnly(t *testing.T) {
	for _, delay := range []float64{10, 100, 250} {
		ref, echo, mic := farScene(14, 1, delay, 0.3)
		var linear float64
		for _, sup := range []bool{false, true} {
			c := New(Config{NoSuppressor: !sup})
			out := run(c, mic, ref)
			e := erle(echo, out, c.Latency(), 4, 14)
			st := c.Stats()
			t.Logf("delay %3.0f ms suppressor=%-5v: ERLE 2-4 s %.1f dB, 4-14 s %.1f dB; delay estimate %.2f ms, converged=%v",
				delay, sup, erle(echo, out, c.Latency(), 2, 4), e, st.DelayMs, st.Converged)
			if !sup {
				linear = e
				continue
			}
			if e < 25 {
				t.Errorf("delay %.0f ms: ERLE with suppressor %.1f dB < 25 dB", delay, e)
			}
			if linear < 20 {
				t.Errorf("delay %.0f ms: linear ERLE %.1f dB < 20 dB", delay, linear)
			}
			if e < linear {
				t.Errorf("delay %.0f ms: suppressor made ERLE worse (%.1f < %.1f)", delay, e, linear)
			}
			if math.Abs(st.DelayMs-delay) > 1 {
				t.Errorf("delay %.0f ms: estimate %.2f ms", delay, st.DelayMs)
			}
		}
	}
}

func TestDoubleTalk(t *testing.T) {
	const sec, from, to = 20, 8.0, 14.0
	ref, echo, _ := farScene(sec, 1, 100, 0.3)
	n := len(ref)
	nr := near(n, 2, from, to)
	mic := add(echo, nr, noise(n, 201, noiseRMS))
	for _, sup := range []bool{false, true} {
		c := New(Config{NoSuppressor: !sup})
		out := run(c, mic, ref)
		lat := c.Latency()
		g, sdr := nearGain(nr, out, lat, from+0.5, to)
		before := erle(echo, out, lat, 5, 8)
		after := erle(echo, out, lat, 16, 20)
		// What a canceller that did nothing would score, for the SDR yardstick.
		_, sdr0 := nearGain(nr, mic, 0, from+0.5, to)
		t.Logf("suppressor=%-5v: near-end gain %.2f dB, SDR %.1f dB (no AEC: %.1f dB); far-end ERLE before %.1f, after %.1f dB",
			sup, g, sdr, sdr0, before, after)
		if g < -3 {
			t.Errorf("suppressor=%v: near-end level loss %.2f dB", sup, -g)
		}
		if sdr < 10 {
			t.Errorf("suppressor=%v: near-end SDR %.1f dB", sup, sdr)
		}
		if after < 20 {
			t.Errorf("suppressor=%v: ERLE after double-talk %.1f dB: filter diverged", sup, after)
		}
	}
}

func TestNearEndOnly(t *testing.T) {
	n := 12 * fs
	nr := near(n, 2, 0, 12)
	mic := add(nr, noise(n, 201, noiseRMS))
	other := speech(n, 9, refRMS) // far-end audio that does not reach the microphone (headphones)
	for name, ref := range map[string][]float32{"silent reference": make([]float32, n), "headphones": other} {
		for _, sup := range []bool{false, true} {
			c := New(Config{NoSuppressor: !sup})
			out := run(c, mic, ref)
			g, sdr := nearGain(nr, out, c.Latency(), 3, 12)
			t.Logf("%-16s suppressor=%-5v: near-end gain %.2f dB, SDR %.1f dB", name, sup, g, sdr)
			if g < -1 || g > 1 {
				t.Errorf("%s suppressor=%v: near-end speech changed by %.2f dB", name, sup, g)
			}
		}
	}
}

// pathChange runs a scene whose room impulse response is replaced at
// 'change' seconds by h2 and returns the first time after the change (in
// 0.25 s steps) at which a 0.5 s window reaches 20 dB ERLE.
func pathChange(t *testing.T, name string, h1, h2 []float64) float64 {
	const sec, change = 18, 9.0
	n := sec * fs
	ref := speech(n, 1, refRMS)
	e1 := convolve(ref, h1, 4800)
	e2 := convolve(ref, h2, 4800)
	echo := make([]float32, n)
	for i := range echo {
		if i < int(change*fs) {
			echo[i] = e1[i]
		} else {
			echo[i] = e2[i]
		}
	}
	mic := add(echo, noise(n, 201, noiseRMS))
	c := New(Config{})
	out := run(c, mic, ref)
	lat := c.Latency()
	t.Logf("%s: ERLE before the change %.1f dB", name, erle(echo, out, lat, 6, change))
	first := -1.0
	for w := 0.0; w < 6; w += 0.25 {
		a := int((change + w) * fs)
		if energy(echo[a:a+fs/2])/(fs/2) < 1e-5 { // a pause in the far-end speech: nothing to measure
			continue
		}
		e := erle(echo, out, lat, change+w, change+w+0.5)
		if w < 3 {
			t.Logf("  %.2f-%.2f s after the change: ERLE %.1f dB", w, w+0.5, e)
		}
		if first < 0 && e >= 20 {
			first = w + 0.5
		}
	}
	t.Logf("%s: ERLE reaches 20 dB %.2f s after the change", name, first)
	return first
}

func TestEchoPathChange(t *testing.T) {
	h1 := rir(101, 0.3, echoGain)
	// A moderate change: somebody moved, the reflections changed, the direct
	// path stayed. The new response is the old one plus a new set of
	// reflections and tail at -9 dB.
	other := rir(102, 0.35, echoGain)
	h2 := make([]float64, len(other))
	copy(h2, h1)
	for i := 1; i < len(other); i++ {
		h2[i] += 0.35 * other[i]
	}
	if first := pathChange(t, "moderate change", h1, h2); first < 0 || first > 1.5 {
		t.Errorf("moderate change: reconvergence to 20 dB took %.2f s (limit 1.5 s)", first)
	}
	// A different room altogether, as after a change of the output device.
	if first := pathChange(t, "complete change", h1, other); first < 0 || first > 5 {
		t.Errorf("complete change: reconvergence to 20 dB took %.2f s (limit 5 s)", first)
	}
}

func TestDelays(t *testing.T) {
	for _, d := range []float64{10, 100, 250} {
		ref, echo, mic := farScene(12, 3, d, 0.25)
		c := New(Config{})
		out := run(c, mic, ref)
		st := c.Stats()
		e := erle(echo, out, c.Latency(), 5, 12)
		t.Logf("delay %3.0f ms: estimate %.2f ms, ERLE(5-12 s) %.1f dB", d, st.DelayMs, e)
		if math.Abs(st.DelayMs-d) > 1 || e < 20 {
			t.Errorf("delay %.0f ms: estimate %.2f ms, ERLE %.1f dB", d, st.DelayMs, e)
		}
	}
}

func TestDelayJump(t *testing.T) {
	const sec, jump = 16, 8.0
	n := sec * fs
	ref := speech(n, 4, refRMS)
	h := rir(104, 0.3, echoGain)
	e1 := convolve(ref, h, 2400) // 50 ms
	e2 := convolve(ref, h, 2400+3840)
	echo := make([]float32, n)
	for i := range echo {
		if i < int(jump*fs) {
			echo[i] = e1[i]
		} else {
			echo[i] = e2[i]
		}
	}
	mic := add(echo, noise(n, 204, noiseRMS))
	c := New(Config{})
	out := make([]float32, n)
	found := -1.0
	for s := 0; s+FrameSize <= n; s += FrameSize {
		c.Process(mic[s:s+FrameSize], ref[s:s+FrameSize], out[s:s+FrameSize])
		ts := float64(s) / fs
		if ts > jump && found < 0 && math.Abs(c.Stats().DelayMs-130) < 1 {
			found = ts - jump
		}
	}
	lat := c.Latency()
	t.Logf("delay 50 -> 130 ms at %.0f s: re-estimated after %.2f s; ERLE before %.1f dB, 3-8 s after %.1f dB", jump, found,
		erle(echo, out, lat, 5, jump), erle(echo, out, lat, jump+3, 16))
	if found < 0 || found > 2 {
		t.Errorf("delay jump re-estimated after %.2f s (limit 2 s)", found)
	}
	if e := erle(echo, out, lat, jump+4, 16); e < 20 {
		t.Errorf("ERLE after the jump %.1f dB", e)
	}
}

func TestClockDrift(t *testing.T) {
	if testing.Short() {
		t.Skip("60 s signal")
	}
	for _, ppm := range []float64{150, -150} {
		const sec = 60
		ref, echo, mic := farScene(sec, 7, 120, 0.3)
		// The reference clock runs ppm faster (or slower) than the microphone's.
		skewed := resample(ref, ppm*1e-6)
		c := New(Config{})
		out := make([]float32, len(mic))
		var worst float64 = 99
		drift := 0.0
		for s := 0; s+FrameSize <= len(mic); s += FrameSize {
			c.Process(mic[s:s+FrameSize], skewed[s:s+FrameSize], out[s:s+FrameSize])
		}
		for w := 10; w < sec; w += 10 {
			e := erle(echo, out, c.Latency(), float64(w), float64(w+10))
			t.Logf("%+.0f ppm: ERLE %2d-%2d s: %.1f dB", ppm, w, w+10, e)
			if w >= 10 && e < worst {
				worst = e
			}
		}
		drift = c.Stats().DriftPPM
		t.Logf("%+.0f ppm: estimated drift %.1f ppm, delay %.2f ms (true start 120, end %.2f)", ppm, drift, c.Stats().DelayMs, 120+ppm*1e-6*sec*1000)
		if worst < 20 {
			t.Errorf("%+.0f ppm: ERLE fell to %.1f dB", ppm, worst)
		}
		if math.Abs(drift-ppm) > 15 {
			t.Errorf("%+.0f ppm: drift estimate %.1f ppm", ppm, drift)
		}
	}
}

func finiteBounded(t *testing.T, name string, out []float32) {
	t.Helper()
	for i, v := range out {
		if v != v || math.IsInf(float64(v), 0) || v > 1 || v < -1 {
			t.Fatalf("%s: output sample %d is %v", name, i, v)
		}
	}
}

func TestDegenerateInput(t *testing.T) {
	const n = 6 * fs
	zero := make([]float32, n)
	sp := speech(n, 1, refRMS)
	loud := make([]float32, n) // far beyond full scale, square wave
	clip := make([]float32, n) // clipped speech
	for i := range loud {
		loud[i] = 1e6
		if (i/50)%2 == 0 {
			loud[i] = -1e6
		}
		clip[i] = max(-1, min(1, sp[i]*40))
	}
	bad := append([]float32(nil), sp...)
	for i := 0; i < n; i += 997 {
		bad[i] = float32(math.NaN())
		bad[i+1] = float32(math.Inf(1))
		bad[i+2] = float32(math.Inf(-1))
	}
	dc := make([]float32, n)
	for i := range dc {
		dc[i] = 0.5
	}
	white := noise(n, 3, 1)
	cases := []struct {
		name     string
		mic, ref []float32
	}{
		{"digital silence", zero, zero},
		{"silent reference", sp, zero},
		{"silent microphone", zero, sp},
		{"very loud reference", sp, loud},
		{"very loud microphone", loud, sp},
		{"clipped speech", clip, clip},
		{"NaN and Inf", bad, bad},
		{"NaN and Inf reference", sp, bad},
		{"DC offset", dc, dc},
		{"full-scale noise", white, noise(n, 4, 1)},
	}
	for _, tc := range cases {
		for _, sup := range []bool{false, true} {
			c := New(Config{NoSuppressor: !sup})
			out := run(c, tc.mic, tc.ref)
			finiteBounded(t, tc.name, out)
		}
	}
	// The canceller keeps working after such input.
	ref, echo, mic := farScene(14, 1, 100, 0.3)
	c := New(Config{})
	run(c, loud, white)
	run(c, bad, bad)
	out := run(c, mic, ref)
	if e := erle(echo, out, c.Latency(), 8, 14); e < 20 {
		t.Errorf("after garbage input ERLE only %.1f dB", e)
	}
}

func TestWrongFrameSize(t *testing.T) {
	c := New(Config{})
	in := make([]float32, 100)
	in[3] = 0.5
	out := make([]float32, 100)
	c.Process(in, in, out) // passed through, no panic
	if out[3] != 0.5 {
		t.Errorf("wrong sized frame not passed through")
	}
	c.Process(nil, nil, nil)
}

func TestInPlace(t *testing.T) {
	ref, _, mic := farScene(6, 1, 100, 0.3)
	a := New(Config{})
	want := run(a, mic, ref)
	b := New(Config{})
	buf := append([]float32(nil), mic...)
	for s := 0; s+FrameSize <= len(buf); s += FrameSize {
		b.Process(buf[s:s+FrameSize], ref[s:s+FrameSize], buf[s:s+FrameSize])
	}
	for i := range want {
		if want[i] != buf[i] {
			t.Fatalf("in-place processing differs at %d", i)
		}
	}
}

func TestReset(t *testing.T) {
	ref, _, mic := farScene(8, 1, 100, 0.3)
	a := New(Config{})
	want := run(a, mic, ref)
	b := New(Config{})
	run(b, mic[:4*fs], ref[:4*fs])
	b.Reset()
	got := run(b, mic, ref)
	for i := range want {
		if want[i] != got[i] {
			t.Fatalf("Reset does not restore the initial state (sample %d)", i)
		}
	}
	if st := New(Config{}).Stats(); st.DelayLocked || st.Converged || st.DoubleTalk {
		t.Errorf("fresh canceller reports %+v", st)
	}
}

func TestStats(t *testing.T) {
	const from, to = 12.0, 18.0
	ref, echo, _ := farScene(20, 1, 100, 0.3)
	nr := near(len(ref), 2, from, to)
	mic := add(echo, nr, noise(len(ref), 201, noiseRMS))
	c := New(Config{})
	out := make([]float32, len(mic))
	dtSeen, dtFalse := 0, 0
	conv := false
	for s := 0; s+FrameSize <= len(mic); s += FrameSize {
		c.Process(mic[s:s+FrameSize], ref[s:s+FrameSize], out[s:s+FrameSize])
		ts := float64(s) / fs
		st := c.Stats()
		if ts > 6 && ts < 11 && st.Converged {
			conv = true
		}
		if ts > from+1 && ts < to && st.DoubleTalk {
			dtSeen++
		}
		if ts > 6 && ts < from-0.5 && st.DoubleTalk {
			dtFalse++
		}
	}
	frames := int((to - from - 1) * fs / FrameSize)
	t.Logf("converged flag set before double-talk: %v; double-talk flagged in %d of %d frames of double-talk, %d false alarms in far-end only", conv, dtSeen, frames, dtFalse)
	if !conv {
		t.Errorf("never reported converged")
	}
	if dtSeen < frames/2 {
		t.Errorf("double-talk flagged in only %d of %d frames", dtSeen, frames)
	}
	if dtFalse > 10 {
		t.Errorf("%d false double-talk alarms in far-end only speech", dtFalse)
	}
}

func FuzzProcess(f *testing.F) {
	for seed := int64(0); seed < 6; seed++ {
		f.Add(seed, uint8(seed))
	}
	f.Fuzz(func(t *testing.T, seed int64, mode uint8) {
		rng := rand.New(rand.NewSource(seed))
		c := New(Config{NoSuppressor: mode&1 == 1})
		mic := make([]float32, FrameSize)
		ref := make([]float32, FrameSize)
		out := make([]float32, FrameSize)
		scales := []float64{0, 1e-12, 1e-4, 0.01, 0.3, 1, 3, 1e3, 1e9}
		for fr := 0; fr < 400; fr++ {
			sm, sr := scales[rng.Intn(len(scales))], scales[rng.Intn(len(scales))]
			for i := range mic {
				mic[i] = float32(rng.NormFloat64() * sm)
				ref[i] = float32(rng.NormFloat64() * sr)
				switch rng.Intn(500) {
				case 0:
					mic[i] = float32(math.NaN())
				case 1:
					ref[i] = float32(math.Inf(1 - 2*rng.Intn(2)))
				}
			}
			if rng.Intn(50) == 0 {
				c.Reset()
			}
			c.Process(mic, ref, out)
			finiteBounded(t, "fuzz", out)
		}
	})
}

func TestNoAllocations(t *testing.T) {
	ref, _, mic := farScene(4, 1, 100, 0.3)
	c := New(Config{})
	out := make([]float32, FrameSize)
	// Warm up past the first delay lock, which re-aligns the filter.
	run(c, mic, ref)
	i := 0
	allocs := testing.AllocsPerRun(200, func() {
		o := (i % (len(mic)/FrameSize - 1)) * FrameSize
		c.Process(mic[o:o+FrameSize], ref[o:o+FrameSize], out)
		i++
	})
	if allocs != 0 {
		t.Errorf("Process allocates %.1f times per frame", allocs)
	}
}

func BenchmarkProcess(b *testing.B) {
	for _, sup := range []bool{true, false} {
		name := "suppressor"
		if !sup {
			name = "linear"
		}
		b.Run(name, func(b *testing.B) {
			ref, _, mic := farScene(10, 1, 100, 0.3)
			c := New(Config{NoSuppressor: !sup})
			run(c, mic, ref) // converge, lock the delay
			out := make([]float32, FrameSize)
			frames := len(mic)/FrameSize - 1
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				o := (i % frames) * FrameSize
				c.Process(mic[o:o+FrameSize], ref[o:o+FrameSize], out)
			}
		})
	}
}

// TestRoomVariants runs other reverberation times, talkers and delays than
// TestFarEndOnly, so the tuning is not specific to one scene.
func TestRoomVariants(t *testing.T) {
	for _, rt := range []float64{0.2, 0.4} {
		for i, d := range []float64{10, 100, 250} {
			seed := int64(10 + i)
			ref, echo, mic := farScene(12, seed, d, rt)
			c := New(Config{})
			out := run(c, mic, ref)
			e := erle(echo, out, c.Latency(), 4, 12)
			t.Logf("RT60 %.1f s, delay %3.0f ms, talker %d: ERLE (4-12 s) %.1f dB", rt, d, seed, e)
			if e < 22 {
				t.Errorf("RT60 %.1f, delay %.0f ms: ERLE %.1f dB < 22 dB", rt, d, e)
			}
		}
	}
}
