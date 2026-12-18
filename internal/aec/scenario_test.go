package aec

import (
	"fmt"
	"testing"

	"squadvoice/internal/aec/sim"
)

// Realistic rooms: the echo is louder than the near-end talker at the
// microphone (small loudspeakers beside it, volume up), the loudspeaker is not
// linear, and the output device can change in the middle of a call. These
// scenarios report what the canceller leaves; the tests assert the targets
// below.

// minReductionDB is what the output must hold below the echo from the second
// second on, far end only (the measured range is 29 to 72 dB).
const minReductionDB = 18

const (
	scNearRMS  = 0.03   // -30.5 dBFS near-end talker at the microphone
	scNoiseRMS = 0.0003 // -70 dBFS microphone noise
	scRefRMS   = 0.1
)

type scenario struct {
	name    string
	overDB  float64 // echo level over the near-end talker at the microphone
	spk     sim.Speaker
	rt60    float64
	delayMs float64
}

var (
	spkLinear = sim.Speaker{}
	spkMild   = sim.Speaker{TiltDB: -4, Knee: 0.25, H2: 0.1, H3: 0.08}
	spkHard   = sim.Speaker{TiltDB: -6, Knee: 0.12, H2: 0.2, H3: 0.15}
)

var scenarios = []scenario{
	{"a laptop +9 dB linear", 9, spkLinear, 0.25, 40},
	{"a laptop +12 dB linear", 12, spkLinear, 0.35, 60},
	{"b nonlinear mild +9 dB", 9, spkMild, 0.25, 40},
	{"b nonlinear hard +12 dB", 12, spkHard, 0.35, 60},
}

// build makes sec seconds of far-end speech, its echo and the microphone
// signal (echo plus noise, plus a near-end talker in [nearFrom, nearTo) s).
func (s scenario) build(sec float64, seed int64, nearFrom, nearTo float64) (ref, echo, mic, nearEnd []float32) {
	n := int(sec*fs) / FrameSize * FrameSize
	echoRMS := scNearRMS * pow10(s.overDB/20)
	sc := sim.NewScene(n, seed, scRefRMS, echoRMS, s.rt60, s.delayMs, s.spk)
	nearEnd = make([]float32, n)
	if nearTo > nearFrom {
		a, b := int(nearFrom*fs), min(int(nearTo*fs), n)
		copy(nearEnd[a:b], sim.Speech(b-a, seed+7, scNearRMS))
	}
	mic = sim.Add(sc.Echo, nearEnd, sim.Noise(n, seed+200, scNoiseRMS))
	return sc.Ref, sc.Echo, mic, nearEnd
}

func pow10(x float64) float64 { return sim.Pow10(x) }

var farWindows = [][2]float64{{0, 0.5}, {0.5, 1}, {1, 2}, {2, 4}, {4, 8}}

func fmtWindows(echo, out []float32, lat int, base float64, w [][2]float64) string {
	s := ""
	for _, x := range w {
		s += fmt.Sprintf(" %.1f-%.1fs:%5.1f", x[0], x[1], erle(echo, out, lat, base+x[0], base+x[1]))
	}
	return s
}

// TestScenarioReport logs the echo reduction of every scenario (far end only,
// from the start, and after a switch of the output device at 10 s).
func TestScenarioReport(t *testing.T) {
	for _, s := range scenarios {
		ref, echo, mic, _ := s.build(14, 21, 0, 0)
		c := New(Config{})
		out := run(c, mic, ref)
		st := c.Stats()
		t.Logf("%-26s start: echo reduction dB%s  | locked %v delay %.0f ms ERLE %.1f", s.name, fmtWindows(echo, out, c.Latency(), 0, farWindows), st.DelayLocked, st.DelayMs, st.ERLE)
		for _, w := range farWindows[2:] { // the first second belongs to the warm-up, see dsp's echo_tx_test.go
			if v := erle(echo, out, c.Latency(), w[0], w[1]); v < minReductionDB {
				t.Errorf("%s: echo reduced by only %.1f dB in %.1f-%.1f s", s.name, v, w[0], w[1])
			}
		}
	}
}

// switchRun builds a call where the output switches from headphones (no echo
// path; the canceller is not running) to speakers at 10 s, and returns the
// echo and the output from the switch on.
func (s scenario) switchRun(seed int64, c *Canceller) (echo, out []float32) {
	const pre = 10.0
	ref, e, mic, _ := s.build(pre+14, seed, 0, 0)
	n0 := int(pre * fs)
	// Before the switch the microphone holds noise only (headphones).
	copy(mic[:n0], sim.Noise(n0, seed+300, scNoiseRMS))
	c.Reset()
	mic, ref, e = mic[n0:], ref[n0:], e[n0:]
	return e, run(c, mic, ref)
}

func TestScenarioSwitchReport(t *testing.T) {
	w := [][2]float64{{0, 0.5}, {0.5, 1}, {1, 2}, {2, 4}, {4, 8}}
	for _, s := range scenarios {
		c := New(Config{})
		e, out := s.switchRun(31, c)
		t.Logf("%-26s switch: echo reduction dB%s", s.name, fmtWindows(e, out, c.Latency(), 0, w))
		for _, x := range w[2:] {
			if v := erle(e, out, c.Latency(), x[0], x[1]); v < minReductionDB {
				t.Errorf("%s: after the switch, echo reduced by only %.1f dB in %.1f-%.1f s", s.name, v, x[0], x[1])
			}
		}
	}
}

// TestScenarioDoubleTalkReport: the near-end talker joins the echo.
func TestScenarioDoubleTalkReport(t *testing.T) {
	for _, s := range scenarios {
		ref, _, mic, nearEnd := s.build(24, 41, 12, 24)
		c := New(Config{})
		out := run(c, mic, ref)
		g, sdr := nearGain(nearEnd, out, c.Latency(), 14, 24)
		t.Logf("%-26s double talk 14-24 s: near-end gain %.1f dB, SDR %.1f dB", s.name, g, sdr)
		minGain := -6.0 // linear echo: the target; a nonlinear echo cannot be told from the talker as well
		if s.spk != spkLinear {
			minGain = -10
		}
		if g < minGain || sdr < -4 {
			t.Errorf("%s: near-end gain %.1f dB (min %.0f), SDR %.1f dB", s.name, g, minGain, sdr)
		}
	}
}

func TestScenarioStats(t *testing.T) {
	s := scenarios[2]
	ref, _, mic, _ := s.build(8, 21, 0, 0)
	c := New(Config{})
	run(c, mic, ref)
	st := c.Stats()
	t.Logf("stats %+v", st)
	if st.ReductionDB < 25 || st.RefDB > -10 {
		t.Errorf("stats %+v", st)
	}
}
