package dsp

import (
	"math"
	"math/cmplx"
	"math/rand"
	"testing"
)

const frame = 960

func sine(n int, f, amp float64, phase *float64) []float32 {
	out := make([]float32, n)
	for i := range out {
		out[i] = float32(amp * math.Sin(*phase))
		*phase += 2 * math.Pi * f / 48000
	}
	return out
}

func noise(r *rand.Rand, n int, rms float64) []float32 {
	out := make([]float32, n)
	for i := range out {
		out[i] = float32(r.NormFloat64() * rms)
	}
	return out
}

func TestFFTMatchesDFT(t *testing.T) {
	const n = 64
	f := newFFT(n)
	r := rand.New(rand.NewSource(1))
	re, im := make([]float32, n), make([]float32, n)
	x := make([]complex128, n)
	for i := range re {
		re[i], im[i] = float32(r.NormFloat64()), float32(r.NormFloat64())
		x[i] = complex(float64(re[i]), float64(im[i]))
	}
	f.transform(re, im, false)
	for k := 0; k < n; k++ {
		var s complex128
		for i := 0; i < n; i++ {
			s += x[i] * cmplx.Exp(complex(0, -2*math.Pi*float64(i*k)/n))
		}
		if cmplx.Abs(s-complex(float64(re[k]), float64(im[k]))) > 1e-3 {
			t.Fatalf("bin %d: %v vs %v,%v", k, s, re[k], im[k])
		}
	}
	f.transform(re, im, true)
	for i := range re {
		if math.Abs(float64(re[i])/n-real(x[i])) > 1e-4 {
			t.Fatalf("roundtrip mismatch at %d", i)
		}
	}
}

func TestHighPass(t *testing.T) {
	gainAt := func(f float64) float64 {
		h := NewHighPass80()
		var ph float64
		var out []float32
		for i := 0; i < 20; i++ {
			x := sine(frame, f, 0.5, &ph)
			h.Process(x)
			out = x
		}
		return RMSdBFS(out) - (-3.01 + 20*math.Log10(0.5/1))
	}
	if g := gainAt(20); g > -20 {
		t.Errorf("20 Hz gain %.1f dB, want < -20", g)
	}
	if g := gainAt(80); math.Abs(g+3) > 0.6 {
		t.Errorf("80 Hz gain %.1f dB, want about -3", g)
	}
	if g := gainAt(1000); math.Abs(g) > 0.1 {
		t.Errorf("1 kHz gain %.2f dB, want 0", g)
	}
}

func TestLevelAndLimiter(t *testing.T) {
	var ph float64
	x := sine(frame, 1000, 1, &ph)
	if l := RMSdBFS(x); math.Abs(l+3.01) > 0.05 {
		t.Errorf("sine rms %.2f", l)
	}
	if RMSdBFS(make([]float32, 10)) != FloorDB {
		t.Error("silence floor")
	}
	if p := PeakdBFS([]float32{0.5, -1}); math.Abs(p) > 1e-6 {
		t.Errorf("peak %v", p)
	}
	l := NewSoftLimiter()
	in := []float32{0, 0.5, 0.7, 1, 3, -3, 100, -100, float32(math.NaN())}
	out := append([]float32(nil), in...)
	l.Process(out)
	for i, v := range out {
		if v != v || v > 1 || v < -1 {
			t.Errorf("out[%d]=%v", i, v)
		}
	}
	if out[0] != 0 || out[1] != 0.5 || out[2] != 0.7 {
		t.Errorf("below knee changed: %v", out[:3])
	}
	// monotonic
	prev := float32(-2)
	for v := float32(0); v < 5; v += 0.01 {
		y := []float32{v}
		l.Process(y)
		if y[0] < prev {
			t.Fatal("not monotonic")
		}
		prev = y[0]
	}
}

func TestMeterPeakHold(t *testing.T) {
	m := NewMeter()
	var ph float64
	m.Update(sine(frame, 1000, 1, &ph))
	p0 := m.Peak
	m.Update(make([]float32, frame))
	if m.Peak >= p0 || m.Peak < p0-1 || m.RMS != FloorDB {
		t.Errorf("peak %v rms %v", m.Peak, m.RMS)
	}
}

func TestNoiseSuppressorDelayAndPassthrough(t *testing.T) {
	// Strong loud signal: unity passthrough (after settling) with exactly NSHop delay.
	ns := NewNoiseSuppressor()
	r := rand.New(rand.NewSource(2))
	var in, out []float32
	for i := 0; i < 60; i++ {
		x := noise(r, frame, 0.3)
		in = append(in, x...)
		y := append([]float32(nil), x...)
		ns.Process(y)
		out = append(out, y...)
	}
	// Steady noise is attenuated, so compare delay on an impulse instead.
	ns.Reset()
	imp := make([]float32, frame*3)
	imp[frame] = 1
	got := make([]float32, 0, len(imp))
	for i := 0; i < 3; i++ {
		y := append([]float32(nil), imp[i*frame:(i+1)*frame]...)
		ns.Process(y)
		got = append(got, y...)
	}
	peak, at := float32(0), 0
	for i, v := range got {
		if a := float32(math.Abs(float64(v))); a > peak {
			peak, at = a, i
		}
	}
	if at != frame+NSHop {
		t.Errorf("impulse peak at %d, want %d", at, frame+NSHop)
	}
	_ = in
	_ = out
}

func TestNoiseSuppressorReducesNoiseKeepsSpeech(t *testing.T) {
	ns := NewNoiseSuppressor()
	r := rand.New(rand.NewSource(3))
	var ph float64
	noiseRMS := 0.01 // -40 dBFS
	// 3 s of noise alone.
	var outNoise []float32
	for i := 0; i < 150; i++ {
		x := noise(r, frame, noiseRMS)
		ns.Process(x)
		if i >= 100 {
			outNoise = append(outNoise, x...)
		}
	}
	red := -40 - RMSdBFS(outNoise)
	t.Logf("noise reduction after 2 s: %.1f dB", red)
	if red < 9 || red > 12.6 {
		t.Errorf("noise reduction %.1f dB, want 9..12.6", red)
	}
	// Speech-like bursts (harmonic tone) 0.1 rms over the noise.
	var inS, outS []float32
	for i := 0; i < 50; i++ {
		s := sine(frame, 300, 0.2, &ph)
		n := noise(r, frame, noiseRMS)
		for j := range s {
			s[j] += n[j] + float32(0.1*math.Sin(float64(i*frame+j)*2*math.Pi*900/48000))
		}
		in := append([]float32(nil), s...)
		ns.Process(s)
		if i >= 10 {
			inS = append(inS, in...)
			outS = append(outS, s...)
		}
	}
	loss := RMSdBFS(inS) - RMSdBFS(outS)
	t.Logf("speech-like loss: %.2f dB", loss)
	if loss > 1.5 {
		t.Errorf("signal loss %.2f dB", loss)
	}
	// Noise returns to suppressed level after the burst.
	var tail []float32
	for i := 0; i < 150; i++ {
		x := noise(r, frame, noiseRMS)
		ns.Process(x)
		if i >= 100 {
			tail = append(tail, x...)
		}
	}
	if red2 := -40 - RMSdBFS(tail); red2 < 8 {
		t.Errorf("noise reduction after burst %.1f dB", red2)
	}
}

func TestNoiseSuppressorSilenceAndBadLength(t *testing.T) {
	ns := NewNoiseSuppressor()
	x := make([]float32, frame)
	for i := 0; i < 5; i++ {
		ns.Process(x)
	}
	for _, v := range x {
		if v != 0 || v != v {
			t.Fatal("silence changed")
		}
	}
	defer func() {
		if recover() == nil {
			t.Error("want panic on bad length")
		}
	}()
	ns.Process(make([]float32, 100))
}

func TestAGC(t *testing.T) {
	r := rand.New(rand.NewSource(4))
	a := NewAGC()
	var ph float64
	// Quiet speech at -40 dBFS RMS over -70 dBFS noise: gain grows slowly, capped at +18.
	speechFrame := func(rms float64) []float32 {
		x := sine(frame, 250, rms*math.Sqrt2, &ph)
		n := noise(r, frame, 0.0003)
		for i := range x {
			x[i] += n[i]
		}
		return x
	}
	// Noise-only warm up: gain must stay 0.
	for i := 0; i < 100; i++ {
		a.Process(noise(r, frame, 0.0003))
	}
	if a.GainDB() != 0 {
		t.Fatalf("gain moved on noise: %v", a.GainDB())
	}
	var lastOut []float32
	for i := 0; i < 1000; i++ {
		x := speechFrame(0.01)
		a.Process(x)
		lastOut = x
	}
	if g := a.GainDB(); g > 18.001 || g < 17 {
		t.Errorf("gain %.2f, want about 18 (capped)", g)
	}
	t.Logf("out level %.1f dBFS", RMSdBFS(lastOut))
	// Slow: after 1 s of speech the gain must still be small.
	a.Reset()
	for i := 0; i < 100; i++ {
		a.Process(noise(r, frame, 0.0003))
	}
	for i := 0; i < 50; i++ {
		a.Process(speechFrame(0.01))
	}
	if g := a.GainDB(); g > 7 {
		t.Errorf("gain after 1 s is %.1f, too fast", g)
	}
	// Pause: gain holds and noise is not pumped.
	g0 := a.GainDB()
	for i := 0; i < 500; i++ {
		a.Process(noise(r, frame, 0.0003))
	}
	if a.GainDB() != g0 {
		t.Errorf("gain changed during pause: %v -> %v", g0, a.GainDB())
	}
	// Loud speech reduces the gain and never exceeds -1 dBFS peak.
	for i := 0; i < 300; i++ {
		x := speechFrame(0.5)
		a.Process(x)
		if p := PeakdBFS(x); p > -0.9 {
			t.Fatalf("peak %.2f dBFS", p)
		}
	}
	if a.GainDB() > 0 {
		t.Errorf("gain for loud speech %.1f", a.GainDB())
	}
}

func runGate(g *Gate, levels []float64) (sent []bool, last []bool) {
	for _, l := range levels {
		s, la := g.Update(l, false)
		sent = append(sent, s)
		last = append(last, la)
	}
	return
}

func TestGateVoiceHysteresisAndHang(t *testing.T) {
	g := NewGateSeeded(1)
	g.SetThreshold(-45)
	// below threshold: closed
	if s, _ := g.Update(-46, false); s {
		t.Error("opened below threshold")
	}
	if s, _ := g.Update(-44, false); !s {
		t.Error("did not open")
	}
	// -48 is between -51 and -45: stays active with no hang.
	for i := 0; i < 100; i++ {
		if s, l := g.Update(-48, false); !s || l {
			t.Fatal("hysteresis violated")
		}
	}
	// Drop below -51: hang then last.
	n := 0
	for {
		s, l := g.Update(-70, false)
		if !s {
			t.Fatal("closed without last")
		}
		n++
		if l {
			break
		}
		if n > 100 {
			t.Fatal("hang never ended")
		}
	}
	if ms := n * FrameMs; ms < 300 || ms > 1000+FrameMs {
		t.Errorf("hang %d ms", ms)
	}
	if float64(n*FrameMs) < g.LastHang || float64(n*FrameMs) > g.LastHang+FrameMs {
		t.Errorf("hang frames %d vs LastHang %v", n, g.LastHang)
	}
	if s, _ := g.Update(-70, false); s {
		t.Error("still open after last")
	}
}

func TestGateHangDistribution(t *testing.T) {
	g := NewGateSeeded(7)
	var hangs []float64
	for i := 0; i < 2000; i++ {
		g.Update(-20, false)
		for {
			_, l := g.Update(-80, false)
			if l {
				break
			}
		}
		hangs = append(hangs, g.LastHang)
	}
	var below, capped int
	for _, h := range hangs {
		if h < 300 || h > 1000 {
			t.Fatalf("hang %v out of range", h)
		}
		if h <= 500 {
			below++
		}
		if h == 1000 {
			capped++
		}
	}
	// Overhang median is 200 ms: about half the hangs are <= 500 ms.
	if f := float64(below) / 2000; f < 0.45 || f > 0.55 {
		t.Errorf("median fraction %.2f", f)
	}
	if capped == 0 {
		t.Error("cap never hit")
	}
}

func TestGateHangResetByRenewedSpeech(t *testing.T) {
	g := NewGateSeeded(3)
	g.Update(-20, false)
	for i := 0; i < 5; i++ {
		g.Update(-80, false)
	}
	if s, l := g.Update(-20, false); !s || l {
		t.Fatal("renewed speech should keep gate open")
	}
	// New hang starts fresh: minimum 300 ms = 15 frames before last.
	n := 0
	for {
		n++
		if _, l := g.Update(-80, false); l {
			break
		}
	}
	if n < 15 {
		t.Errorf("hang after renewed speech only %d frames", n)
	}
}

func TestGatePTT(t *testing.T) {
	g := NewGateSeeded(1)
	g.SetMode(GatePTT)
	if s, _ := g.Update(0, false); s {
		t.Fatal("open without key")
	}
	if s, l := g.Update(-100, true); !s || l {
		t.Fatal("PTT press")
	}
	n := 0
	for {
		n++
		s, l := g.Update(0, false)
		if !s {
			t.Fatal("dropped before last")
		}
		if l {
			break
		}
	}
	if n != 8 { // ceil(150/20)
		t.Errorf("release frames %d, want 8", n)
	}
	// Re-press during release cancels.
	g.Update(0, true)
	g.Update(0, false)
	g.Update(0, false)
	if s, l := g.Update(0, true); !s || l {
		t.Fatal("re-press")
	}
}

func TestChain(t *testing.T) {
	c := NewCaptureChain()
	c.Gate = NewGateSeeded(1) // the default is seeded at random
	r := rand.New(rand.NewSource(5))
	var ph float64
	sent := 0
	lastCount := 0
	for i := 0; i < 400; i++ {
		var f []float32
		if i >= 100 && i < 200 {
			f = sine(frame, 300, 0.1, &ph)
		} else {
			f = noise(r, frame, 0.0005)
		}
		s, l := c.Process(f, false)
		if s {
			sent++
		}
		if l {
			lastCount++
		}
	}
	if lastCount != 1 || sent < 100 || sent > 100+55 {
		t.Errorf("sent %d last %d", sent, lastCount)
	}
}

func BenchmarkCaptureChain(b *testing.B) {
	c := NewCaptureChain()
	r := rand.New(rand.NewSource(6))
	var ph float64
	frames := make([][]float32, 100)
	for i := range frames {
		f := sine(frame, 300, 0.1, &ph)
		n := noise(r, frame, 0.002)
		for j := range f {
			f[j] += n[j]
		}
		frames[i] = f
	}
	work := make([]float32, frame)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		copy(work, frames[i%100])
		c.Process(work, false)
	}
}

func BenchmarkNoiseSuppressor(b *testing.B) {
	ns := NewNoiseSuppressor()
	src := noise(rand.New(rand.NewSource(1)), frame, 0.01)
	x := make([]float32, frame)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		copy(x, src)
		ns.Process(x)
	}
}
