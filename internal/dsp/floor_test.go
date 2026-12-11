package dsp

import (
	"math"
	"math/rand"
	"testing"
)

const fps = 1000 / FrameMs // frames per second

// speechGen makes a voiced, formant-shaped signal (150 Hz pitch) with a 3.5 Hz
// syllable envelope that dips about 26 dB, so frame levels move like speech.
type speechGen struct {
	n      int // samples produced
	period [320]float64
	scale  float64
}

func newSpeech(peakRMSdB float64) *speechGen {
	s := &speechGen{}
	var p float64
	for h := 1; h <= 25; h++ {
		a := formant(150*float64(h)) / float64(h)
		p += a * a / 2
		for i := range s.period {
			s.period[i] += a * math.Sin(2*math.Pi*float64(h*i)/float64(len(s.period)))
		}
	}
	s.scale = math.Pow(10, peakRMSdB/20) / math.Sqrt(p)
	return s
}

func formant(f float64) float64 {
	return math.Exp(-math.Pow((f-700)/400, 2)) + 0.6*math.Exp(-math.Pow((f-1500)/500, 2)) + 0.2*math.Exp(-math.Pow((f-2600)/600, 2))
}

func (s *speechGen) frame(out []float32) {
	for i := range out {
		t := float64(s.n) / 48000
		env := 0.05 + 0.95*math.Pow(math.Abs(math.Sin(math.Pi*3.5*t)), 1.5)
		out[i] = float32(env * s.period[s.n%len(s.period)] * s.scale)
		s.n++
	}
}

// rig runs a capture chain on synthetic input.
type rig struct {
	c    *CaptureChain
	r    *rand.Rand
	f    []float32
	tmp  []float32
	fr   int // frames processed
	sent int
}

func newRig(auto, ns bool, manualDB float64) *rig {
	c := NewCaptureChain()
	c.Noise = NoiseOff
	if ns {
		c.Noise = NoiseStandard
	}
	c.AutoGain, c.AutoSens = false, auto
	c.Gate = NewGateSeeded(7)
	c.Gate.SetThreshold(manualDB)
	return &rig{c: c, r: rand.New(rand.NewSource(11)), f: make([]float32, frame), tmp: make([]float32, frame)}
}

// step feeds one frame of noise at noiseDB plus optional speech, and reports
// whether it was sent.
func (g *rig) step(noiseDB float64, sp *speechGen) bool {
	sd := math.Pow(10, noiseDB/20)
	for i := range g.f {
		g.f[i] = float32(g.r.NormFloat64() * sd)
	}
	if sp != nil {
		sp.frame(g.tmp)
		for i := range g.f {
			g.f[i] += g.tmp[i]
		}
	}
	send, _ := g.c.Process(g.f, false)
	g.fr++
	if send {
		g.sent++
	}
	return send
}

func (g *rig) run(frames int, noiseDB float64, sp *speechGen) (sent int) {
	for i := 0; i < frames; i++ {
		if g.step(noiseDB, sp) {
			sent++
		}
	}
	return sent
}

func TestFloorQuietNoiseNeverTransmits(t *testing.T) {
	for _, ns := range []bool{false, true} {
		t.Logf("noise suppression %v: duty cycle of pure noise after 5 s settling", ns)
		t.Logf("%8s %14s %14s", "noise", "manual -45", "automatic")
		for _, nd := range []float64{-80, -70, -60, -50, -45, -40} {
			man, auto := newRig(false, ns, -45), newRig(true, ns, -45)
			man.run(5*fps, nd, nil)
			auto.run(5*fps, nd, nil)
			const n = 20 * fps
			ms, as := man.run(n, nd, nil), auto.run(n, nd, nil)
			t.Logf("%5.0f dB %13.0f%% %13.0f%%", nd, 100*float64(ms)/n, 100*float64(as)/n)
			if as != 0 {
				t.Errorf("ns=%v noise %v dBFS: automatic gate sent %d of %d noise frames", ns, nd, as, n)
			}
			if nd >= -44 && ms != n {
				t.Errorf("sanity: manual -45 should send all noise at %v dB, sent %d", nd, ms)
			}
		}
	}
}

func TestFloorSpeechBurstsDetected(t *testing.T) {
	for _, ns := range []bool{false, true} {
		for _, nd := range []float64{-80, -70, -60, -50, -42} {
			auto := newRig(true, ns, -45)
			// "Correct" manual threshold for this noise level.
			want := math.Min(AutoMaxDB, math.Max(AutoMinDB, nd+AutoMarginDB))
			man := newRig(false, ns, want)
			peak := math.Min(-10, math.Max(nd+30, -40))
			auto.run(6*fps, nd, nil)
			man.run(6*fps, nd, nil)
			sa, sm := newSpeech(peak), newSpeech(peak)
			late, covered, total := 0, 0, 0
			for burst := 0; burst < 5; burst++ {
				// 1.5 s of speech, 2 s of pause
				ao, mo := -1, -1
				for i := 0; i < 75; i++ {
					if auto.step(nd, sa) {
						covered++
						if ao < 0 {
							ao = i
						}
					}
					if man.step(nd, sm) && mo < 0 {
						mo = i
					}
					total++
				}
				if ao < 0 {
					t.Errorf("ns=%v noise %v: burst %d not detected", ns, nd, burst)
					continue
				}
				if mo >= 0 && ao > mo+1 {
					late += ao - mo
					t.Errorf("ns=%v noise %v: burst %d opened at frame %d, manual at %d", ns, nd, burst, ao, mo)
				}
				auto.run(100, nd, nil)
				man.run(100, nd, nil)
			}
			if float64(covered) < 0.95*float64(total) {
				t.Errorf("ns=%v noise %v: only %d of %d speech frames sent", ns, nd, covered, total)
			}
			_ = late
		}
	}
}

func TestFloorFanSwitchingOn(t *testing.T) {
	for _, tc := range []struct{ before, fan float64 }{{-70, -50}, {-70, -62}, {-80, -45}, {-60, -42}} {
		g := newRig(true, false, -45)
		g.run(10*fps, tc.before, nil)
		if s := g.run(5*fps, tc.before, nil); s != 0 {
			t.Fatalf("quiet room transmitted %d frames", s)
		}
		// Fan on. It may transmit while adapting; after 5 s it must not.
		early := g.run(5*fps, tc.fan, nil)
		late := g.run(10*fps, tc.fan, nil)
		t.Logf("%v -> %v dBFS: sent %d frames in the first 5 s, %d afterwards", tc.before, tc.fan, early, late)
		if late != 0 {
			t.Errorf("%v -> %v: still transmitting the fan after 5 s (%d frames)", tc.before, tc.fan, late)
		}
		// Speech over the fan still gets through.
		if s := g.run(50, tc.fan, newSpeech(math.Min(-12, tc.fan+30))); s < 40 {
			t.Errorf("%v -> %v: speech over the fan sent %d of 50", tc.before, tc.fan, s)
		}
	}
}

func TestFloorLongSpeechWithoutPausesDoesNotRaiseFloor(t *testing.T) {
	g := newRig(true, true, -45)
	g.run(8*fps, -70, nil)
	f0, _ := g.c.Floor.Floor()
	sp := newSpeech(-30)
	const n = 90 * fps // 90 s of speech, no pause
	sent := 0
	for i := 0; i < n; i++ {
		if g.step(-70, sp) && i > fps {
			sent++
		}
	}
	f1, _ := g.c.Floor.Floor()
	t.Logf("floor before %.1f dBFS, after 90 s of speech %.1f dBFS, sent %.1f%%", f0, f1, 100*float64(sent)/float64(n-fps))
	if f1 > f0+4 {
		t.Errorf("floor rose from %.1f to %.1f during speech", f0, f1)
	}
	if sent < (n-fps)*99/100 {
		t.Errorf("speech cut: %d of %d frames sent", sent, n-fps)
	}
	if thr, _ := g.c.Floor.Threshold(); thr > -50 {
		t.Errorf("threshold %.1f after long speech", thr)
	}
}

func TestFloorQuietTalker(t *testing.T) {
	g := newRig(true, true, -45)
	g.run(8*fps, -75, nil)
	sp := newSpeech(-48) // 27 dB above the noise, 3 dB under the old default threshold
	for burst := 0; burst < 4; burst++ {
		if s := g.run(100, -75, sp); s < 90 {
			t.Errorf("burst %d: quiet talker sent %d of 100 frames", burst, s)
		}
		g.run(150, -75, nil)
	}
	if thr, _ := g.c.Floor.Threshold(); thr > -60 {
		t.Errorf("threshold %.1f for a -75 dB room", thr)
	}
}

func TestFloorDigitalSilence(t *testing.T) {
	g := newRig(true, true, -45)
	zero := make([]float32, frame)
	for i := 0; i < 15*fps; i++ {
		copy(g.f, zero)
		if s, _ := g.c.Process(g.f, false); s {
			t.Fatal("transmitted digital silence")
		}
	}
	thr, ok := g.c.Floor.Threshold()
	if !ok || thr != AutoMinDB || math.IsNaN(thr) {
		t.Fatalf("threshold after silence = %v %v", thr, ok)
	}
	// Speech out of silence is heard at once.
	if s := g.run(50, -120, newSpeech(-35)); s < 45 {
		t.Errorf("speech after silence: %d of 50 sent", s)
	}
	for i := 0; i < 5*fps; i++ {
		g.step(-120, nil)
	}
	// Noise appears: the floor adapts in about 4 s, and the open gate then
	// needs its hang time to close, so allow 7 s.
	g.run(7*fps, -55, nil)
	if s := g.run(10*fps, -55, nil); s != 0 {
		t.Errorf("noise after silence transmitted %d frames after 7 s", s)
	}
}

func TestFloorNoiseSuppressionToggle(t *testing.T) {
	g := newRig(true, true, -45)
	ns := true
	for k := 0; k < 6; k++ {
		g.c.Noise = NoiseOff
		if ns {
			g.c.Noise = NoiseStandard
		}
		g.run(5*fps, -48, nil)
		if s := g.run(6*fps, -48, nil); s != 0 {
			t.Errorf("toggle %d (ns=%v): %d noise frames sent after settling", k, ns, s)
		}
		if thr, _ := g.c.Floor.Threshold(); math.IsNaN(thr) || thr < AutoMinDB || thr > AutoMaxDB {
			t.Fatalf("threshold %v", thr)
		}
		ns = !ns
	}
	// Speech still passes after the last toggle.
	if s := g.run(60, -48, newSpeech(-25)); s < 55 {
		t.Errorf("speech after toggles: %d of 60", s)
	}
}

func TestFloorFollowsInputGain(t *testing.T) {
	g := newRig(true, false, -45)
	g.run(10*fps, -75, nil)
	before, _ := g.c.Floor.Floor()
	g.c.InputGainDB = 12
	g.run(1, -75, nil) // the gain only applies to new frames; noise generated unscaled
	after, _ := g.c.Floor.Floor()
	if math.Abs((after-before)-12) > 0.5 {
		t.Fatalf("floor moved %.1f dB for a 12 dB gain change", after-before)
	}
	// Noise at the new, higher level: still quiet.
	if s := g.run(10*fps, -75, nil); s != 0 {
		t.Errorf("transmitted %d noise frames after a gain change", s)
	}
}

func TestAutoSensDoesNotAffectPTT(t *testing.T) {
	g := newRig(true, false, -45)
	g.c.Gate.SetMode(GatePTT)
	g.run(10*fps, -70, nil)
	if s := g.run(50, -70, nil); s != 0 {
		t.Fatalf("PTT sent %d frames without the key", s)
	}
	n := 0
	for i := 0; i < 20; i++ {
		for j := range g.f {
			g.f[j] = float32(g.r.NormFloat64() * 1e-4)
		}
		if s, _ := g.c.Process(g.f, true); s {
			n++
		}
	}
	if n != 20 {
		t.Fatalf("PTT held sent %d of 20 frames", n)
	}
	if got := g.c.Gate.Threshold(); got != -45 {
		t.Errorf("PTT: gate threshold changed to %v", got)
	}
}

func TestAutoSensOffKeepsManualThreshold(t *testing.T) {
	g := newRig(false, false, -33)
	g.run(10*fps, -70, nil)
	if got := g.c.Gate.Threshold(); got != -33 || g.c.ThresholdDB != -33 {
		t.Fatalf("manual threshold became %v / %v", got, g.c.ThresholdDB)
	}
}

func TestNoiseFloorResetAndHold(t *testing.T) {
	var n NoiseFloor
	if _, ok := n.Threshold(); ok {
		t.Fatal("estimate before data")
	}
	for i := 0; i < 100; i++ {
		n.Update(-65, false)
	}
	f, ok := n.Floor()
	if !ok || math.Abs(f+65) > 0.01 {
		t.Fatalf("floor %v %v", f, ok)
	}
	n.Reset(true)
	if thr, ok := n.Threshold(); !ok || math.Abs(thr-(-53)) > 0.01 {
		t.Fatalf("held threshold %v %v", thr, ok)
	}
	n.Reset(false)
	if _, ok := n.Threshold(); ok {
		t.Fatal("estimate survived Reset(false)")
	}
}

func TestFloorAllocatesNothing(t *testing.T) {
	g := newRig(true, true, -45)
	g.run(2*fps, -60, nil)
	src := make([]float32, frame)
	for i := range src {
		src[i] = float32(g.r.NormFloat64() * 0.001)
	}
	work := make([]float32, frame)
	if a := testing.AllocsPerRun(500, func() {
		copy(work, src)
		g.c.Process(work, false)
	}); a != 0 {
		t.Fatalf("chain with automatic sensitivity allocates %.1f per frame", a)
	}
}

func BenchmarkNoiseFloorUpdate(b *testing.B) {
	var n NoiseFloor
	r := rand.New(rand.NewSource(1))
	lv := make([]float64, 256)
	for i := range lv {
		lv[i] = -60 + 10*r.Float64()
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		n.Update(lv[i&255], i&1023 < 100)
	}
}

func BenchmarkCaptureChainAutoSens(b *testing.B) {
	c := NewCaptureChain()
	c.AutoSens = true
	r := rand.New(rand.NewSource(6))
	src := noise(r, frame, 0.002)
	work := make([]float32, frame)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		copy(work, src)
		c.Process(work, false)
	}
}
