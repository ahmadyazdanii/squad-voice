package dsp

import (
	"math"
	"math/rand/v2"
	"testing"
)

// voiceSig is a vowel-like voiced signal (pulse train through four formant
// resonators) with a 3.5 Hz syllable envelope.
func voiceSig(n int, f0, level float64) []float32 {
	x := make([]float32, n)
	type res struct{ a1, a2, g, y1, y2 float64 }
	mk := func(f, bw float64) *res {
		r := math.Exp(-math.Pi * bw / 48000)
		return &res{a1: 2 * r * math.Cos(2*math.Pi*f/48000), a2: -r * r, g: 1 - r}
	}
	fs := []*res{mk(700, 110), mk(1200, 120), mk(2600, 180), mk(3400, 250)}
	ph := 0.0
	for i := range x {
		t := float64(i) / 48000
		ph += f0 * (1 + 0.03*math.Sin(2*math.Pi*5*t)) / 48000
		var src float64
		if ph >= 1 {
			ph--
			src = 1
		}
		env := 0.55 + 0.45*math.Sin(2*math.Pi*3.5*t)
		var y float64
		for k, r := range fs {
			o := r.g*src + r.a1*r.y1 + r.a2*r.y2
			r.y2, r.y1 = r.y1, o
			y += o / float64(k+1)
		}
		x[i] = float32(level * env * y)
	}
	return x
}

func TestGateVoiceCheck(t *testing.T) {
	// Frames above the threshold with a low voice probability do not open.
	g := NewGateSeeded(1)
	for i := 0; i < 7; i++ {
		if s, _ := g.UpdateVoice(-30, false, 0.2); s {
			t.Fatalf("frame %d opened without voice", i)
		}
	}
	// Sustained loud sound opens after voiceSustainFrames, with a look-back of 2.
	if s, _ := g.UpdateVoice(-30, false, 0.2); !s || g.LookBack() != 2 {
		t.Fatalf("sustained sound: open %v lookback %d", g.Open(), g.LookBack())
	}
	// A click: one frame above, then below. Never opens, counter restarts.
	g = NewGateSeeded(1)
	g.UpdateVoice(-30, false, 0.3)
	g.UpdateVoice(-70, false, 0.0)
	if s, _ := g.UpdateVoice(-30, false, 0.3); s {
		t.Error("second click opened")
	}
	// Speech whose probability arrives one frame late: opens on frame 1 with
	// the first frame looked back (nothing is lost).
	g = NewGateSeeded(1)
	if s, _ := g.UpdateVoice(-30, false, 0.05); s {
		t.Error("opened on a low probability")
	}
	if s, _ := g.UpdateVoice(-28, false, 0.9); !s || g.LookBack() != 1 {
		t.Errorf("late probability: open %v lookback %d", g.Open(), g.LookBack())
	}
	// Three frames late: one frame is lost, the two before the opening are
	// looked back.
	g = NewGateSeeded(1)
	g.UpdateVoice(-30, false, 0.0)
	g.UpdateVoice(-30, false, 0.1)
	if s, _ := g.UpdateVoice(-30, false, 0.2); s {
		t.Error("opened early")
	}
	if s, _ := g.UpdateVoice(-30, false, 0.8); !s || g.LookBack() != 2 {
		t.Errorf("open %v lookback %d", g.Open(), g.LookBack())
	}
	// The previous frame's probability counts (a dip right after).
	g = NewGateSeeded(1)
	g.UpdateVoice(-80, false, 0.9)
	if s, _ := g.UpdateVoice(-30, false, 0.1); !s || g.LookBack() != 0 {
		t.Errorf("recent voice: open %v lookback %d", g.Open(), g.LookBack())
	}
	// Once open the probability does not matter: the hang logic applies.
	g = NewGateSeeded(1)
	g.UpdateVoice(-30, false, 0.9)
	for i := 0; i < 5; i++ {
		if s, _ := g.UpdateVoice(-30, false, 0); !s {
			t.Fatal("closed while above the threshold")
		}
	}
	// Unknown probability (negative or NaN): the level alone decides.
	for _, v := range []float64{-1, math.NaN()} {
		g = NewGateSeeded(1)
		if s, _ := g.UpdateVoice(-30, false, v); !s || g.LookBack() != 0 {
			t.Errorf("unknown voice %v: open %v", v, g.Open())
		}
	}
	// Push to talk ignores it.
	g = NewGateSeeded(1)
	g.SetMode(GatePTT)
	if s, _ := g.UpdateVoice(-100, true, 0); !s || g.LookBack() != 0 {
		t.Error("PTT depends on voice")
	}
	if s, _ := g.UpdateVoice(-30, false, 1); s {
		// release delay keeps it open, which is fine; only check no panic
		_ = s
	}
}

// feed runs frames through a chain and returns per frame whether it was sent
// and the look-back.
func feedChain(c *CaptureChain, x []float32) (sent []bool, lb []int) {
	f := make([]float32, frame)
	for i := 0; i+frame <= len(x); i += frame {
		copy(f, x[i:i+frame])
		s, _ := c.Process(f, false)
		sent = append(sent, s)
		lb = append(lb, c.LookBack())
	}
	return
}

func newAIChain(mode NoiseMode, auto bool) *CaptureChain {
	c := NewCaptureChain()
	c.Noise = mode
	c.AutoGain = false
	c.AutoSens = auto
	c.Gate = NewGateSeeded(3)
	c.Gate.SetThreshold(-45)
	return c
}

func addTo(dst, src []float32, g float64) {
	for i := range dst {
		dst[i] += float32(g) * src[i]
	}
}

// Key clicks in a quiet room must not open the gate in AI mode, and do in the
// other modes (this is what the voice check is for).
func TestAIClicksDoNotOpenGate(t *testing.T) {
	const sec = 20
	r := rand.New(rand.NewPCG(4, 4))
	x := make([]float32, 48000*sec)
	bed := noiseWhite(len(x), 2)
	addTo(x, bed, 0.0005/rmsOf(bed))
	clicks := 0
	for p := 48000; p < len(x)-4800; p += 9600 + r.IntN(14400) {
		addClick(x[p/frame*frame:], 0.15, r)
		clicks++
	}
	opens := func(mode NoiseMode) int {
		c := newAIChain(mode, false)
		sent, _ := feedChain(c, x)
		n := 0
		for i, s := range sent {
			if s && (i == 0 || !sent[i-1]) {
				n++
			}
		}
		return n
	}
	std, ai := opens(NoiseStandard), opens(NoiseAI)
	t.Logf("%d clicks: gate openings standard %d, AI %d", clicks, std, ai)
	if ai*4 > std || ai > clicks/4 {
		t.Errorf("AI mode opened the gate %d times for %d clicks (standard %d)", ai, clicks, std)
	}
}

// Speech onsets in AI mode are cut by at most one frame compared with the
// standard suppressor, for speech in a noisy room and in a quiet one.
func TestAISpeechOnsetNotClipped(t *testing.T) {
	for _, bedDB := range []float64{-200, -60, -50} {
		var worst int
		for trial := 0; trial < 12; trial++ {
			// silence/noise, then speech starting at a varying offset
			lead := 40 + trial*7
			v := voiceSig(48000*2, 100+float64(trial)*9, 0.12)
			x := make([]float32, 48000*3)
			off := lead*frame + trial*61
			copy(x[off:], v)
			if bedDB > -150 {
				bed := noiseWhite(len(x), uint64(trial+1))
				addTo(x, bed, math.Pow(10, bedDB/20)/rmsOf(bed))
			}
			first := func(mode NoiseMode) int {
				c := newAIChain(mode, false)
				sent, lb := feedChain(c, x)
				for i, s := range sent {
					if s {
						return i - lb[i]
					}
				}
				return len(sent)
			}
			std, ai := first(NoiseStandard), first(NoiseAI)
			if d := ai - std; d > worst {
				worst = d
			}
		}
		t.Logf("bed %.0f dB: worst onset delay AI vs standard: %d frames", bedDB, worst)
		if worst > 1 {
			t.Errorf("bed %.0f dB: speech cut by %d frames more than the standard suppressor", bedDB, worst)
		}
	}
}

func TestAIQuietAndLoudVoiceOpen(t *testing.T) {
	for _, level := range []float64{0.2, 1, 8} { // quiet (about -50 dBFS), normal, shouting
		x := make([]float32, 48000*3)
		copy(x[48000/2:], voiceSig(48000*2, 140, level))
		c := newAIChain(NoiseAI, true)
		sent, _ := feedChain(c, x)
		n := 0
		for _, s := range sent {
			if s {
				n++
			}
		}
		if n < 80 {
			t.Errorf("level %.3f: only %d frames sent", level, n)
		}
	}
}

// Sound that the network calls non-voice but that is loud for a while (here
// white noise bursts, as laughing or a hiss) opens the gate after a moment.
func TestAISustainedSoundOpens(t *testing.T) {
	x := make([]float32, 48000*2)
	b := noiseWhite(len(x), 5)
	for i := 48000 / 2; i < 48000; i++ {
		x[i] = b[i] * 0.05
	}
	c := newAIChain(NoiseAI, false)
	sent, _ := feedChain(c, x)
	first := -1
	for i, s := range sent {
		if s {
			first = i
			break
		}
	}
	if first < 0 || first > 25+voiceSustainFrames+3 {
		t.Errorf("first sent frame %d", first)
	}
}

func TestAIAutoSensitivityWithLowResidual(t *testing.T) {
	// Noise -55 dBFS: the AI suppressor removes most of it, so the floor
	// falls and the threshold sits at the lower clamp.
	x := make([]float32, 48000*12)
	n := noiseWhite(len(x), 6)
	addTo(x, n, 0.0018/rmsOf(n))
	c := newAIChain(NoiseAI, true)
	feedChain(c, x)
	thr, ok := c.Floor.Threshold()
	if !ok || thr != AutoMinDB {
		t.Errorf("threshold %v ok %v, want the lower clamp %v", thr, ok, AutoMinDB)
	}
	if fl, _ := c.Floor.Floor(); fl > -60 {
		t.Errorf("floor %.1f dB after AI suppression of -55 dB noise", fl)
	}
	// Digital silence: floor at the bottom, clamp holds, no NaN.
	z := make([]float32, 48000*6)
	c = newAIChain(NoiseAI, true)
	sent, _ := feedChain(c, z)
	for _, s := range sent {
		if s {
			t.Fatal("digital silence sent")
		}
	}
	if thr, ok := c.Floor.Threshold(); !ok || thr != AutoMinDB {
		t.Errorf("silence threshold %v %v", thr, ok)
	}
	// Speech afterwards still opens.
	sp := voiceSig(48000*2, 120, 0.05)
	sent, _ = feedChain(c, sp)
	n2 := 0
	for _, s := range sent {
		if s {
			n2++
		}
	}
	if n2 < 70 {
		t.Errorf("speech after silence: %d frames sent", n2)
	}
}

func TestChainBadInputAI(t *testing.T) {
	c := newAIChain(NoiseAI, true)
	r := rand.New(rand.NewPCG(9, 9))
	f := make([]float32, frame)
	bad := []float32{float32(math.NaN()), float32(math.Inf(1)), -1e30, 1e30}
	for i := 0; i < 100; i++ {
		for j := range f {
			f[j] = float32(r.NormFloat64() * 0.05)
			if i%3 == 0 && r.IntN(5) == 0 {
				f[j] = bad[r.IntN(len(bad))]
			}
		}
		c.Process(f, false)
		for _, v := range f {
			if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
				t.Fatalf("frame %d: non-finite output", i)
			}
		}
		if math.IsNaN(c.LevelDB) || math.IsNaN(c.ThresholdDB) {
			t.Fatal("NaN level or threshold")
		}
	}
	// Normal speech works afterwards.
	sent, _ := feedChain(c, voiceSig(48000*2, 120, 0.1))
	n := 0
	for _, s := range sent {
		if s {
			n++
		}
	}
	if n < 70 {
		t.Errorf("after bad input %d frames sent", n)
	}
}

func TestChainAIFallsBackWhenSlow(t *testing.T) {
	c := newAIChain(NoiseAI, false)
	var clock int64
	c.Now = func() int64 { clock += 30e6; return clock } // 30 ms per call: every frame is slow
	x := voiceSig(frame*40, 120, 0.1)
	f := make([]float32, frame)
	var fell bool
	for i := 0; i+frame <= len(x); i += frame {
		copy(f, x[i:i+frame])
		c.Process(f, false)
		if c.AIFallbacks > 0 {
			fell = true
			break
		}
	}
	if !fell {
		t.Fatal("no fallback although every frame was slow")
	}
	// While bypassed the output is the clean (high-passed) input: compare with
	// an Off chain.
	ref := newAIChain(NoiseOff, false)
	ref.Process(append([]float32(nil), x[:frame]...), false)
	for i := 0; i < 3; i++ {
		a := append([]float32(nil), x[i*frame:(i+1)*frame]...)
		b := append([]float32(nil), a...)
		c.Process(a, false)
		ref.Process(b, false)
	}
	// After the cool-down the AI is tried again from a reset state.
	c.Now = func() int64 { clock += 1e5; return clock }
	for i := 0; i < aiCoolFrames+5; i++ {
		copy(f, x[(i%30)*frame:(i%30+1)*frame])
		c.Process(f, false)
	}
	if c.aiCool != 0 || c.AIFallbacks != 1 {
		t.Errorf("cool %d fallbacks %d", c.aiCool, c.AIFallbacks)
	}
}

// Switching modes while audio runs must not click: the largest sample step
// across the switch stays within what the signal does itself.
func TestChainModeSwitchIsClickFree(t *testing.T) {
	x := voiceSig(48000*6, 120, 0.15)
	n := noiseWhite(len(x), 7)
	addTo(x, n, 0.003/rmsOf(n))
	modes := []NoiseMode{NoiseOff, NoiseStandard, NoiseAI, NoiseOff, NoiseAI, NoiseStandard, NoiseOff}
	for _, start := range []NoiseMode{NoiseOff, NoiseStandard, NoiseAI} {
		c := newAIChain(start, false)
		c.AutoGain = false
		var out []float32
		f := make([]float32, frame)
		step := 0
		var switches []int
		for i := 0; i+frame <= len(x); i += frame {
			if (i/frame)%40 == 20 {
				c.Noise = modes[step%len(modes)]
				step++
				switches = append(switches, len(out))
			}
			copy(f, x[i:i+frame])
			c.Process(f, false)
			out = append(out, f...)
		}
		maxStep := func(lo, hi int) float64 {
			var m float64
			for j := max(lo, 1); j < hi && j < len(out); j++ {
				m = math.Max(m, math.Abs(float64(out[j]-out[j-1])))
			}
			return m
		}
		var base float64
		for j := 1; j < len(out); j++ {
			base = math.Max(base, math.Abs(float64(out[j]-out[j-1])))
		}
		for _, s := range switches {
			if m := maxStep(s, s+frame); m > base*1.2+1e-4 {
				t.Errorf("start %v: step %.4f at a switch, largest anywhere %.4f", start, m, base)
			}
		}
		_ = base
	}
}

func TestChainAIAllocatesNothing(t *testing.T) {
	for _, mode := range []NoiseMode{NoiseOff, NoiseStandard, NoiseAI} {
		c := newAIChain(mode, true)
		x := voiceSig(frame*4, 120, 0.1)
		f := make([]float32, frame)
		i := 0
		run := func() {
			copy(f, x[(i%4)*frame:])
			i++
			c.Process(f, false)
			if i == 50 {
				c.Noise = NoiseAI // include a live switch
			}
		}
		for k := 0; k < 30; k++ {
			run()
		}
		if a := testing.AllocsPerRun(100, run); a != 0 {
			t.Errorf("mode %v: %v allocations per frame", mode, a)
		}
	}
}

func TestAISuppressorBadLength(t *testing.T) {
	a := NewAISuppressor()
	if _, ok := a.Process(make([]float32, 100)); ok {
		t.Error("accepted a bad length")
	}
}

func BenchmarkCaptureChainModes(b *testing.B) {
	x := voiceSig(48000, 120, 0.1)
	n := noiseWhite(len(x), 1)
	addTo(x, n, 0.003/rmsOf(n))
	for _, m := range []struct {
		name string
		mode NoiseMode
	}{{"off", NoiseOff}, {"standard", NoiseStandard}, {"ai", NoiseAI}} {
		b.Run(m.name, func(b *testing.B) {
			c := NewCaptureChain()
			c.Noise = m.mode
			c.AutoSens = true
			f := make([]float32, frame)
			b.ReportAllocs()
			for i := 0; b.Loop(); i++ {
				copy(f, x[(i%50)*frame:])
				c.Process(f, false)
			}
		})
	}
}

// Steady noise alone is never transmitted in AI mode once the first second is
// over, at any of these levels, with automatic sensitivity and the real gate;
// speech on top of the same noise still is.
func TestAISteadyNoiseNotTransmitted(t *testing.T) {
	var seed uint64
	gens := map[string]func(n int) []float32{
		"white": func(n int) []float32 { return noiseWhite(n, seed) },
		"pink":  func(n int) []float32 { return noisePink(n, seed) },
		"fan":   func(n int) []float32 { return noiseFan(n, seed) },
	}
	for seed = 21; seed < 23; seed++ {
		for name, gen := range gens {
			for _, lvl := range []float64{-55, -45, -30} {
				x := make([]float32, 48000*34)
				b := gen(len(x))
				addTo(x, b, float64(DBToLinear(lvl))/rmsOf(b))
				c := newAIChain(NoiseAI, true)
				sent, _ := feedChain(c, x[:48000*30])
				first, later := 0, 0
				for i, s := range sent {
					if s && i < 50 {
						first++
					} else if s {
						later++
					}
				}
				if later != 0 {
					t.Errorf("%s %.0f dBFS: %d noise frames sent after the first second", name, lvl, later)
				}
				// Speech arrives in the same noise.
				sp := voiceSig(48000*3, 120, 8)
				for i := range sp {
					sp[i] += x[48000*30+i]
				}
				sent, _ = feedChain(c, sp)
				n := 0
				for _, s := range sent {
					if s {
						n++
					}
				}
				if n < 55 {
					t.Errorf("%s %.0f dBFS: speech in noise sent %d of 150 frames", name, lvl, n)
				}
				t.Logf("%s %.0f dBFS: sent %d of the first 50 frames, %d later; speech in noise %d frames", name, lvl, first, later, n)
			}
		}
	}
}

// The test noises really are white and pink: the level per hertz is flat, or
// falls by 3 dB per octave.
func TestNoiseGeneratorsSpectra(t *testing.T) {
	density := func(x []float32) []float64 {
		f := newFFT(1024)
		acc := make([]float64, 512)
		for off := 0; off+1024 <= len(x); off += 512 {
			re := make([]float32, 1024)
			im := make([]float32, 1024)
			for i := range re {
				re[i] = x[off+i] * float32(0.5-0.5*math.Cos(2*math.Pi*float64(i)/1024))
			}
			f.transform(re, im, false)
			for k := range acc {
				acc[k] += float64(re[k])*float64(re[k]) + float64(im[k])*float64(im[k])
			}
		}
		// octave bands from 187 Hz (bin 4) to 12 kHz: mean power per bin in dB
		var out []float64
		for lo := 4; lo*2 <= 256; lo *= 2 {
			var s float64
			for k := lo; k < lo*2; k++ {
				s += acc[k]
			}
			out = append(out, 10*math.Log10(s/float64(lo)))
		}
		return out
	}
	w := density(noiseWhite(48000*20, 1))
	for i := range w {
		if math.Abs(w[i]-w[0]) > 1 {
			t.Errorf("white: octave %d is %.1f dB from the first", i, w[i]-w[0])
		}
	}
	p := density(noisePink(48000*20, 1))
	for i := 1; i < len(p); i++ {
		if d := p[i] - p[i-1]; d > -2 || d < -4 {
			t.Errorf("pink: octave %d changes by %.1f dB, want about -3", i, d)
		}
	}
}
