package rnnoise

import (
	"crypto/sha256"
	"encoding/hex"
	"flag"
	"fmt"
	"math"
	"math/cmplx"
	"math/rand/v2"
	"os"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite testdata/golden.txt")

func db(r float64) float64 { return 20 * math.Log10(math.Max(r, 1e-12)) }

func rms(x []float32) float64 {
	var s float64
	for _, v := range x {
		s += float64(v) * float64(v)
	}
	return math.Sqrt(s / math.Max(1, float64(len(x))))
}

// synthVoice is a vowel-like voiced signal: a pulse train at f0 (with vibrato)
// through four formant resonators and a 3.5 Hz syllable envelope.
func synthVoice(n int, f0, level float64) []float32 {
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

func whiteNoise(n int, rmsLevel float64, seed uint64) []float32 {
	r := rand.New(rand.NewPCG(seed, 5))
	x := make([]float32, n)
	for i := range x {
		x[i] = float32(r.NormFloat64() * rmsLevel)
	}
	return x
}

func pinkNoise(n int, rmsLevel float64, seed uint64) []float32 {
	r := rand.New(rand.NewPCG(seed, 6))
	x := make([]float32, n)
	var b0, b1, b2, b3, b4, b5, b6 float64
	for i := range x {
		w := r.NormFloat64()
		b0 = .99886*b0 + w*.0555179
		b1 = .99332*b1 + w*.0750759
		b2 = .96900*b2 + w*.1538520
		b3 = .86650*b3 + w*.3104856
		b4 = .55000*b4 + w*.5329522
		b5 = -.7616*b5 - w*.0168980
		x[i] = float32(b0 + b1 + b2 + b3 + b4 + b5 + b6 + w*.5362)
		b6 = w * .115926
	}
	g := rmsLevel / rms(x)
	for i := range x {
		x[i] *= float32(g)
	}
	return x
}

func fanNoise(n int, rmsLevel float64) []float32 {
	x := make([]float32, n)
	r := rand.New(rand.NewPCG(8, 8))
	var lp float64
	for i := range x {
		t := float64(i) / 48000
		v := 0.0
		for h := 1; h <= 6; h++ {
			v += math.Sin(2*math.Pi*60*float64(h)*t) / float64(h)
		}
		lp += 0.1 * (r.NormFloat64() - lp)
		x[i] = float32(v + 3*lp)
	}
	g := rmsLevel / rms(x)
	for i := range x {
		x[i] *= float32(g)
	}
	return x
}

// run processes x in FrameSize blocks and returns the output aligned to the
// input (the FrameSize delay removed) and the voice probability per block.
func run(x []float32) (out []float32, vad []float64) {
	d := New()
	y := append([]float32(nil), x...)
	for i := 0; i+FrameSize <= len(y); i += FrameSize {
		v, ok := d.Process(y[i:i+FrameSize], y[i:i+FrameSize])
		if !ok {
			panic("process failed")
		}
		vad = append(vad, float64(v))
	}
	out = make([]float32, len(y))
	copy(out, y[FrameSize:])
	return out, vad
}

func TestFFTMatchesDFT(t *testing.T) {
	f := newFFT(windowSize, []int{4, 4, 4, 3, 5})
	rng := rand.New(rand.NewPCG(1, 2))
	re := make([]float32, windowSize)
	im := make([]float32, windowSize)
	in := make([]complex128, windowSize)
	for i := range re {
		re[i], im[i] = float32(rng.NormFloat64()), float32(rng.NormFloat64())
		in[i] = complex(float64(re[i]), float64(im[i]))
	}
	f.transform(re, im)
	for k := 0; k < windowSize; k += 7 {
		var want complex128
		for n, v := range in {
			want += v * cmplx.Exp(complex(0, -2*math.Pi*float64(k*n%windowSize)/windowSize))
		}
		if got := complex(float64(re[k]), float64(im[k])); cmplx.Abs(got-want) > 2e-3 {
			t.Errorf("bin %d: got %v want %v", k, got, want)
		}
	}
}

func TestWeights(t *testing.T) {
	if len(weightsBin) != 87503 {
		t.Fatalf("weights.bin has %d bytes", len(weightsBin))
	}
	sum := sha256.Sum256(weightsBin)
	// Generated from rnn_data.c of RNNoise v0.1.1; a change means the weights
	// or the generator changed.
	const want = "85a2b1d85147dec0df3b05e0f05b0e041bde9974d28814fffb275b70d7740247"
	if got := hex.EncodeToString(sum[:]); got != want {
		t.Errorf("weights.bin sha256 %s, want %s", got, want)
	}
	m := loadModel()
	// First values of rnn_data.c: input_dense_weights {-10, 0, -3, ...},
	// input_dense_bias {38, -6, 127, ...}, vad_output_bias {-50}.
	if m.inputDense.w[0] != -10./256 || m.inputDense.w[2] != -3./256 || m.inputDense.bias[0] != 38./256 || m.inputDense.bias[2] != 127./256 {
		t.Error("input_dense weights do not match rnn_data.c")
	}
	if m.vadOutput.bias[0] != -50./256 || m.denoiseOutput.bias[21] != -9./256 {
		t.Error("output biases do not match rnn_data.c")
	}
	if len(m.noiseGRU.w) != 90*144 || len(m.denoiseGRU.rec) != 96*288 {
		t.Error("layer sizes")
	}
}

func TestTansigApprox(t *testing.T) {
	var worst float64
	for x := -9.0; x <= 9; x += 0.0013 {
		e := math.Abs(float64(tansigApprox(float32(x))) - math.Tanh(x))
		worst = math.Max(worst, e)
	}
	if worst > 1.5e-4 {
		t.Errorf("tansig error %g", worst)
	}
	if tansigApprox(float32(math.NaN())) != -1 && tansigApprox(float32(math.NaN())) != 1 {
		t.Error("NaN not caught")
	}
	if got := sigmoidApprox(0); got != .5 {
		t.Errorf("sigmoid(0) = %v", got)
	}
	if relu(-1) != 0 || relu(2) != 2 {
		t.Error("relu")
	}
}

// With no gain applied the analysis and synthesis must give back the input
// (high-passed), delayed by one frame: this checks the window, the FFT split
// and the scaling.
func TestAnalysisSynthesisReconstructs(t *testing.T) {
	d := New()
	x := synthVoice(FrameSize*40, 130, 0.2)
	var in, out []float32
	for i := 0; i+FrameSize <= len(x); i += FrameSize {
		var buf [FrameSize]float32
		for j := range buf {
			buf[j] = x[i+j] * pcmScale
		}
		biquad(d.x[:], &d.memHP, buf[:])
		in = append(in, d.x[:]...)
		var ex, ep, exp [numBands]float32
		d.computeFeatures(&ex, &ep, &exp)
		var o [FrameSize]float32
		d.frameSynthesis(o[:])
		out = append(out, o[:]...)
	}
	var e, p float64
	for i := FrameSize * 2; i < len(out); i++ {
		diff := float64(out[i] - in[i-FrameSize])
		e += diff * diff
		p += float64(in[i-FrameSize]) * float64(in[i-FrameSize])
	}
	if snr := 10 * math.Log10(p/e); snr < 60 {
		t.Errorf("reconstruction SNR %.1f dB", snr)
	}
}

func TestPitchEstimate(t *testing.T) {
	d := New()
	x := synthVoice(FrameSize*60, 120, 0.2)
	for i := 0; i+FrameSize <= len(x); i += FrameSize {
		d.Process(x[i:i+FrameSize], x[i:i+FrameSize])
	}
	// 48000/120 = 400 samples; a multiple or a fraction of the period is
	// what remove_doubling may settle on, so only check the family.
	p := float64(d.lastPeriod)
	if r := p / 400; math.Abs(r-math.Round(r)) > 0.04 && math.Abs(1/r-math.Round(1/r)) > 0.04 {
		t.Errorf("pitch period %d for a 400 sample period", d.lastPeriod)
	}
	if d.lastGain < 0.5 {
		t.Errorf("pitch gain %.2f on a voiced signal", d.lastGain)
	}
}

func TestCleanSpeechPassesAlmostUnchanged(t *testing.T) {
	x := synthVoice(48000*3, 120, 0.3)
	y, vad := run(x)
	a, b := x[48000:48000*3-FrameSize*2], y[48000:48000*3-FrameSize*2]
	if d := db(rms(b)) - db(rms(a)); math.Abs(d) > 1.5 {
		t.Errorf("level change %.2f dB", d)
	}
	var mean float64
	for _, v := range vad[100:] {
		mean += v
	}
	if mean /= float64(len(vad) - 100); mean < 0.9 {
		t.Errorf("mean voice probability %.2f on speech", mean)
	}
	// Spectral shape: compare band levels of input and output.
	if lsd := bandDistance(a, b); lsd > 1.5 {
		t.Errorf("spectral distance %.2f dB", lsd)
	}
}

// bandDistance is the mean absolute difference in dB of the level in 16 equal
// width bands up to 8 kHz.
func bandDistance(a, b []float32) float64 {
	const n = 1024
	f := newFFT(960, []int{4, 4, 4, 3, 5})
	spec := func(x []float32) []float64 {
		acc := make([]float64, 16)
		for off := 0; off+960 <= len(x); off += 960 {
			re := make([]float32, 960)
			im := make([]float32, 960)
			for i := range re {
				re[i] = x[off+i] * float32(0.5-0.5*math.Cos(2*math.Pi*float64(i)/960))
			}
			f.transform(re, im)
			for k := 0; k < 160; k++ { // 50 Hz bins up to 8 kHz
				acc[k/10] += float64(re[k])*float64(re[k]) + float64(im[k])*float64(im[k])
			}
		}
		return acc
	}
	sa, sb := spec(a), spec(b)
	var d float64
	for i := range sa {
		d += math.Abs(10 * math.Log10((sb[i]+1e-9)/(sa[i]+1e-9)))
	}
	_ = n
	return d / 16
}

func TestSteadyNoiseDropsInPauses(t *testing.T) {
	const sr = 48000
	noises := map[string]func(n int) []float32{
		"white": func(n int) []float32 { return whiteNoise(n, 0.01, 1) },
		"pink":  func(n int) []float32 { return pinkNoise(n, 0.01, 2) },
		"fan":   func(n int) []float32 { return fanNoise(n, 0.01) },
	}
	for name, mk := range noises {
		// 1 s of speech in noise, then 2 s of noise only.
		n := 3 * sr
		x := mk(n)
		v := synthVoice(sr, 120, 0.3)
		for i := range v {
			x[i] += v[i]
		}
		y, vad := run(x)
		a, b := x[2*sr:n-FrameSize*2], y[2*sr:n-FrameSize*2]
		if red := db(rms(a)) - db(rms(b)); red < 15 {
			t.Errorf("%s: noise reduced by only %.1f dB in the pause", name, red)
		}
		_ = vad
	}
}

// Quiet steady noise (-50 dBFS) is not voice. Louder pink noise can look like
// voice to the network, so the level is part of the claim.
func TestVoiceProbabilityLowOnNoise(t *testing.T) {
	for name, x := range map[string][]float32{
		"white": whiteNoise(48000*3, 0.003, 1),
		"pink":  pinkNoise(48000*3, 0.003, 2),
		"fan":   fanNoise(48000*3, 0.003),
	} {
		_, vad := run(x)
		var m float64
		for _, p := range vad[len(vad)-100:] {
			m += p
		}
		if m /= 100; m > 0.1 {
			t.Errorf("%s: voice probability %.2f on noise only", name, m)
		}
	}
}

func TestSilenceStaysSilent(t *testing.T) {
	d := New()
	z := make([]float32, FrameSize)
	for i := 0; i < 50; i++ {
		v, ok := d.Process(z, z)
		if !ok || v != 0 {
			t.Fatalf("vad %v ok %v on silence", v, ok)
		}
		for _, s := range z {
			if s != 0 {
				t.Fatal("silence became non-silent")
			}
		}
	}
	// A very quiet hiss stays very quiet.
	q := whiteNoise(FrameSize*50, 1e-6, 3)
	y, _ := run(q)
	if db(rms(y)) > db(rms(q))+1 {
		t.Errorf("quiet input became louder: %.1f -> %.1f dB", db(rms(q)), db(rms(y)))
	}
}

func TestBadInputIsSafe(t *testing.T) {
	d := New()
	rng := rand.New(rand.NewPCG(5, 5))
	in := make([]float32, FrameSize)
	bad := []float32{float32(math.NaN()), float32(math.Inf(1)), float32(math.Inf(-1)), 1e30, -1e30, 1e38, 0}
	check := func(label string, out []float32, vad float32, ok bool) {
		if !ok {
			t.Errorf("%s: not ok", label)
		}
		if !(vad >= 0 && vad <= 1) {
			t.Errorf("%s: vad %v", label, vad)
		}
		for _, v := range out {
			if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) || math.Abs(float64(v)) > 20 {
				t.Fatalf("%s: output %v", label, v)
			}
		}
	}
	for round := 0; round < 40; round++ {
		for i := range in {
			in[i] = float32(rng.NormFloat64() * 0.1)
			if rng.IntN(4) == 0 {
				in[i] = bad[rng.IntN(len(bad))]
			}
		}
		out := make([]float32, FrameSize)
		v, ok := d.Process(out, in)
		check(fmt.Sprint("bad round ", round), out, v, ok)
	}
	// Full scale square wave and then normal input: still sane.
	for i := range in {
		in[i] = float32(1 - 2*float64(i/20%2))
	}
	out := make([]float32, FrameSize)
	for r := 0; r < 20; r++ {
		v, ok := d.Process(out, in)
		check("square", out, v, ok)
	}
	x := synthVoice(48000, 120, 0.3)
	for i := 0; i+FrameSize <= len(x); i += FrameSize {
		v, ok := d.Process(out, x[i:i+FrameSize])
		check("recovery", out, v, ok)
	}
	if v, _ := d.Process(out, x[:FrameSize]); v < 0 {
		t.Error("vad")
	}
	// Short slices are a programming error, not a panic in the audio path
	// of the caller: Process requires FrameSize samples.
}

func TestDeterministicAndGolden(t *testing.T) {
	x := synthVoice(FrameSize*60, 110, 0.25)
	n := whiteNoise(len(x), 0.01, 9)
	for i := range x {
		x[i] += n[i]
	}
	run1, v1 := run(x)
	run2, v2 := run(x)
	for i := range run1 {
		if run1[i] != run2[i] {
			t.Fatal("two runs differ")
		}
	}
	for i := range v1 {
		if v1[i] != v2[i] {
			t.Fatal("voice probabilities differ")
		}
	}
	var sb strings.Builder
	for i := 0; i+FrameSize <= len(run1); i += FrameSize * 3 {
		fmt.Fprintf(&sb, "%.2f %.2f\n", db(rms(run1[i:i+FrameSize])), v1[i/FrameSize])
	}
	got := sb.String()
	const path = "testdata/golden.txt"
	if *update {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	wantB, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	gl, wl := strings.Fields(got), strings.Fields(string(wantB))
	if len(gl) != len(wl) {
		t.Fatalf("golden has %d values, got %d", len(wl), len(gl))
	}
	for i := range gl {
		var g, w float64
		fmt.Sscan(gl[i], &g)
		fmt.Sscan(wl[i], &w)
		tol := 0.3 // dB, or 0.03 for the probability
		if i%2 == 1 {
			tol = 0.03
		}
		if math.Abs(g-w) > tol {
			t.Errorf("golden value %d: got %v want %v", i, g, w)
		}
	}
}

func TestProcessDoesNotAllocate(t *testing.T) {
	d := New()
	x := synthVoice(FrameSize, 120, 0.2)
	out := make([]float32, FrameSize)
	d.Process(out, x)
	if n := testing.AllocsPerRun(50, func() { d.Process(out, x) }); n != 0 {
		t.Errorf("%v allocations per frame", n)
	}
}

func TestResetRestoresInitialBehaviour(t *testing.T) {
	x := synthVoice(FrameSize*30, 120, 0.2)
	a, _ := run(x)
	d := New()
	junk := whiteNoise(FrameSize*20, 0.3, 4)
	for i := 0; i+FrameSize <= len(junk); i += FrameSize {
		d.Process(junk[i:i+FrameSize], junk[i:i+FrameSize])
	}
	d.Reset()
	y := append([]float32(nil), x...)
	for i := 0; i+FrameSize <= len(y); i += FrameSize {
		d.Process(y[i:i+FrameSize], y[i:i+FrameSize])
	}
	for i := 0; i+FrameSize < len(y); i++ {
		if a[i] != y[i+FrameSize] {
			t.Fatalf("sample %d differs after Reset", i)
		}
	}
}

func BenchmarkFFT960(b *testing.B) {
	f := newFFT(windowSize, []int{4, 4, 4, 3, 5})
	re := make([]float32, windowSize)
	im := make([]float32, windowSize)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		f.transform(re, im)
	}
}

// BenchmarkProcess20ms is the cost of one 20 ms frame (two RNNoise frames) of
// speech in noise.
func BenchmarkProcess20ms(b *testing.B) {
	d := New()
	x := synthVoice(48000, 120, 0.2)
	n := whiteNoise(len(x), 0.01, 1)
	for i := range x {
		x[i] += n[i]
	}
	buf := make([]float32, 2*FrameSize)
	b.ReportAllocs()
	for i := 0; b.Loop(); i++ {
		off := (i * 2 * FrameSize) % (len(x) - 2*FrameSize)
		copy(buf, x[off:])
		d.Process(buf[:FrameSize], buf[:FrameSize])
		d.Process(buf[FrameSize:], buf[FrameSize:])
	}
}

// The noise generators of these tests are white and pink: the power per hertz
// is flat, or falls by 3 dB per octave.
func TestNoiseGeneratorsSpectra(t *testing.T) {
	f := newFFT(960, []int{4, 4, 4, 3, 5})
	density := func(x []float32) []float64 {
		acc := make([]float64, 480)
		for off := 0; off+960 <= len(x); off += 480 {
			re := make([]float32, 960)
			im := make([]float32, 960)
			for i := range re {
				re[i] = x[off+i] * float32(0.5-0.5*math.Cos(2*math.Pi*float64(i)/960))
			}
			f.transform(re, im)
			for k := range acc {
				acc[k] += float64(re[k])*float64(re[k]) + float64(im[k])*float64(im[k])
			}
		}
		var out []float64
		for lo := 4; lo*2 <= 240; lo *= 2 {
			var s float64
			for k := lo; k < lo*2; k++ {
				s += acc[k]
			}
			out = append(out, 10*math.Log10(s/float64(lo)))
		}
		return out
	}
	w := density(whiteNoise(48000*20, 0.1, 1))
	for i := range w {
		if math.Abs(w[i]-w[0]) > 1 {
			t.Errorf("white: octave %d is %.1f dB from the first", i, w[i]-w[0])
		}
	}
	p := density(pinkNoise(48000*20, 0.1, 1))
	for i := 1; i < len(p); i++ {
		if d := p[i] - p[i-1]; d > -2 || d < -4 {
			t.Errorf("pink: octave %d changes by %.1f dB, want about -3", i, d)
		}
	}
}
