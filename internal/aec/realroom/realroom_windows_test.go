//go:build windows

// Package realroom is a manual, hardware-bound check of the echo canceller in
// a real room: it plays a test signal through a loudspeaker of this PC,
// records the microphone and the loopback reference, and analyses the
// recordings through the product's real code paths (aec.Canceller and
// dsp.CaptureChain). Nothing here runs in CI: every test skips unless
// SQUADVOICE_REALROOM=1.
//
//	SQUADVOICE_REALROOM=1                      list devices, analyse existing recordings
//	SQUADVOICE_REALROOM=1 SQUADVOICE_REALROOM_RECORD=1   also play and record (about 36 s)
//	SQUADVOICE_REALROOM_DIR                    recordings directory (default: this PC's scratch folder);
//	                                           the analysis skips when it holds no recording, and
//	                                           fails when the canceller (tag "new") sends more than
//	                                           2 % of the frames of the far-end-only speech or music
//	SQUADVOICE_REALROOM_RENDER / _CAPTURE      substring of the device name to use
//
// The file only uses API that exists in v2.1.1 and in the new canceller (the
// differences are reached by reflection), so the same file runs in both trees.
package realroom

import (
	"encoding/binary"
	"fmt"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"squadvoice/internal/aec"
	"squadvoice/internal/audio"
	"squadvoice/internal/dsp"
)

const (
	fs       = 48000
	frame    = audio.FrameSamples
	totalSec = 35
	// segments (seconds): silence, speech, silence, music, silence
	tSpeech0, tSpeech1 = 3, 18
	tMusic0, tMusic1   = 21, 33
	peakLin            = 0.251 // -12 dBFS
)

func skipUnlessRealRoom(t *testing.T) {
	if os.Getenv("SQUADVOICE_REALROOM") != "1" {
		t.Skip("set SQUADVOICE_REALROOM=1 to run the real-room echo test")
	}
}

func dataDir() string {
	if d := os.Getenv("SQUADVOICE_REALROOM_DIR"); d != "" {
		return d
	}
	return `C:\Users\ahmad\AppData\Local\Temp\claude\s\164078037069\scratchpad\realroom`
}

// ---------------------------------------------------------------- WAV

func writeWAV(path string, x []float32) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	n := len(x) * 4
	h := make([]byte, 44)
	copy(h[0:], "RIFF")
	binary.LittleEndian.PutUint32(h[4:], uint32(36+n))
	copy(h[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(h[16:], 16)
	binary.LittleEndian.PutUint16(h[20:], 3) // IEEE float
	binary.LittleEndian.PutUint16(h[22:], 1)
	binary.LittleEndian.PutUint32(h[24:], fs)
	binary.LittleEndian.PutUint32(h[28:], fs*4)
	binary.LittleEndian.PutUint16(h[32:], 4)
	binary.LittleEndian.PutUint16(h[34:], 32)
	copy(h[36:], "data")
	binary.LittleEndian.PutUint32(h[40:], uint32(n))
	b := make([]byte, n)
	for i, v := range x {
		binary.LittleEndian.PutUint32(b[i*4:], math.Float32bits(v))
	}
	if _, err := f.Write(h); err != nil {
		return err
	}
	_, err = f.Write(b)
	return err
}

func readWAV(path string) ([]float32, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(b) < 44 {
		return nil, fmt.Errorf("%s: short file", path)
	}
	b = b[44:]
	x := make([]float32, len(b)/4)
	for i := range x {
		x[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[i*4:]))
	}
	return x, nil
}

// ---------------------------------------------------------------- signals

type biquad struct{ b0, a1, a2, y1, y2 float64 }

func resonator(f, bw float64) biquad {
	r := math.Exp(-math.Pi * bw / fs)
	return biquad{b0: 1 - r, a1: -2 * r * math.Cos(2*math.Pi*f/fs), a2: r * r}
}

func (b *biquad) step(x float64) float64 {
	y := b.b0*x - b.a1*b.y1 - b.a2*b.y2
	b.y2, b.y1 = b.y1, y
	return y
}

// speech makes n samples of speech-like signal (copied from internal/aec/sim:
// voiced syllables through gliding formants, unvoiced bursts, pauses).
func speech(n int, seed int64) []float64 {
	rng := rand.New(rand.NewSource(seed))
	out := make([]float64, n)
	f0base := 85 + rng.Float64()*130
	pos := 0
	tract := 0.85 + 0.3*rng.Float64()
	for pos < n {
		pause := int((0.03 + 0.25*rng.Float64()*rng.Float64()) * fs)
		if rng.Float64() < 0.12 {
			pause += int((0.3 + 0.5*rng.Float64()) * fs)
		}
		pos += pause
		dur := int((0.08 + 0.17*rng.Float64()) * fs)
		if pos+dur > n {
			dur = n - pos
		}
		if dur <= 0 {
			break
		}
		amp := 0.3 + 0.7*rng.Float64()
		if rng.Float64() < 0.2 {
			hp := resonator(3000+3000*rng.Float64(), 2500)
			for i := 0; i < dur; i++ {
				env := math.Sin(math.Pi * float64(i) / float64(dur))
				out[pos+i] = 0.5 * amp * env * hp.step(rng.NormFloat64()) * 3
			}
		} else {
			v1 := [4]float64{300 + 500*rng.Float64(), 900 + 1500*rng.Float64(), 2400 + 600*rng.Float64(), 3500}
			v2 := [4]float64{300 + 500*rng.Float64(), 900 + 1500*rng.Float64(), 2400 + 600*rng.Float64(), 3500}
			bws := [4]float64{70, 110, 160, 220}
			var res [4]biquad
			f0 := f0base * (0.9 + 0.3*rng.Float64())
			f0end := f0 * (0.85 + 0.3*rng.Float64())
			phase, glot := 0.0, 0.0
			for i := 0; i < dur; i++ {
				a := float64(i) / float64(dur)
				if i%48 == 0 {
					for k := range res {
						f := (v1[k]*(1-a) + v2[k]*a) * tract
						res[k] = resonator(f, bws[k])
					}
				}
				f := f0 + (f0end-f0)*a
				f *= 1 + 0.01*math.Sin(2*math.Pi*5.5*float64(pos+i)/fs)
				phase += f / fs
				pulse := 0.0
				if phase >= 1 {
					phase--
					pulse = fs / f * 0.05
				}
				glot += 0.15 * (pulse - glot)
				env := math.Sqrt(math.Sin(math.Pi * a))
				var y float64
				for k := range res {
					y += res[k].step(glot)
				}
				out[pos+i] = amp * env * y
			}
		}
		pos += dur
	}
	hp := math.Exp(-2 * math.Pi * 50 / fs)
	var x1, y1 float64
	for i, x := range out {
		y := x - x1 + hp*y1
		x1, y1 = x, y
		out[i] = y
	}
	return out
}

// music makes n samples of chords (decaying harmonic tones) over a kick /
// snare / hat pattern.
func music(n int, seed int64) []float64 {
	rng := rand.New(rand.NewSource(seed))
	out := make([]float64, n)
	chords := [][]float64{{220, 277.18, 329.63}, {174.61, 220, 261.63}, {196, 246.94, 293.66}, {164.81, 207.65, 246.94}}
	beat := fs / 2 // 120 bpm
	for b := 0; b*beat < n; b++ {
		start := b * beat
		if b%4 == 0 { // chord every two seconds
			ch := chords[(b/4)%len(chords)]
			for _, f := range ch {
				for h := 1; h <= 4; h++ {
					a := 0.3 / float64(h)
					for i := 0; i < 2*fs && start+i < n; i++ {
						env := math.Exp(-float64(i)/(1.0*fs)) * math.Min(1, float64(i)/(0.01*fs))
						out[start+i] += a * env * math.Sin(2*math.Pi*f*float64(h)*float64(i)/fs)
					}
				}
			}
		}
		// kick on every beat, snare on 2 and 4, hat on the off-beats
		for i := 0; i < fs/8 && start+i < n; i++ {
			t := float64(i) / fs
			out[start+i] += 1.0 * math.Exp(-t*30) * math.Sin(2*math.Pi*(55+90*math.Exp(-t*40))*t)
			if b%2 == 1 {
				out[start+i] += 0.5 * math.Exp(-t*25) * rng.NormFloat64()
			}
		}
		h := start + beat/2
		for i := 0; i < fs/20 && h+i < n; i++ {
			t := float64(i) / fs
			out[h+i] += 0.15 * math.Exp(-t*120) * rng.NormFloat64()
		}
	}
	return out
}

func scaleToPeak(x []float64, peak float64) []float32 {
	m := 0.0
	for _, v := range x {
		m = math.Max(m, math.Abs(v))
	}
	g := 1.0
	if m > 0 {
		g = peak / m
	}
	out := make([]float32, len(x))
	for i, v := range x {
		out[i] = float32(v * g)
	}
	return out
}

func playedSignal() []float32 {
	n := totalSec * fs
	played := make([]float32, n)
	sp := scaleToPeak(speech((tSpeech1-tSpeech0)*fs, 7), peakLin)
	mu := scaleToPeak(music((tMusic1-tMusic0)*fs, 3), peakLin)
	fade := func(x []float32) {
		k := fs / 100
		for i := 0; i < k; i++ {
			g := float32(i) / float32(k)
			x[i] *= g
			x[len(x)-1-i] *= g
		}
	}
	fade(sp)
	fade(mu)
	copy(played[tSpeech0*fs:], sp)
	copy(played[tMusic0*fs:], mu)
	return played
}

// ---------------------------------------------------------------- devices

type renderDev struct {
	audio.DeviceInfo
	ff audio.FormFactor
}

func ffName(f audio.FormFactor) string {
	names := []string{"RemoteNetwork", "Speakers", "LineLevel", "Headphones", "Microphone", "Headset", "Handset", "UnknownDigitalPassthrough", "SPDIF", "DigitalAudioDisplayDevice(HDMI)", "Unknown"}
	if int(f) >= 0 && int(f) < len(names) {
		return names[f]
	}
	return fmt.Sprint(int(f))
}

func looksWorn(name string) bool {
	n := strings.ToLower(name)
	for _, w := range []string{"bluetooth", "wh-", "headphone", "headset", "hands-free", "handsfree", "airpods", "buds", "earphone", "earbud", "virtual", "system output", "stream input", "system input", "rode", "røde", "connect)"} {
		if strings.Contains(n, w) {
			return true
		}
	}
	return false
}

func listDevices(t *testing.T) (renders []renderDev, caps []audio.DeviceInfo) {
	rd, err := audio.ListDevices(audio.FlowRender)
	if err != nil {
		t.Fatalf("list render: %v", err)
	}
	for _, d := range rd {
		ff, err := audio.OutputFormFactor(d.ID)
		t.Logf("RENDER  %-50q default=%-5v formfactor=%s (%d) err=%v", d.Name, d.IsDefault, ffName(ff), int(ff), err)
		renders = append(renders, renderDev{d, ff})
	}
	caps, err = audio.ListDevices(audio.FlowCapture)
	if err != nil {
		t.Fatalf("list capture: %v", err)
	}
	for _, d := range caps {
		t.Logf("CAPTURE %-50q default=%-5v bluetooth/headset-looking=%v", d.Name, d.IsDefault, looksWorn(d.Name))
	}
	return
}

func pickDevices(t *testing.T) (audio.DeviceInfo, audio.DeviceInfo, bool) {
	renders, caps := listDevices(t)
	wantR, wantC := os.Getenv("SQUADVOICE_REALROOM_RENDER"), os.Getenv("SQUADVOICE_REALROOM_CAPTURE")
	var r audio.DeviceInfo
	rok := false
	for _, pass := range []audio.FormFactor{audio.FormFactorSpeakers, audio.FormFactorLineLevel} {
		for _, d := range renders {
			if d.ff == pass && !looksWorn(d.Name) && strings.Contains(d.Name, wantR) {
				r, rok = d.DeviceInfo, true
				break
			}
		}
		if rok {
			break
		}
	}
	var c audio.DeviceInfo
	cok := false
	for _, pref := range []string{"array", "microphone", ""} {
		for _, d := range caps {
			if !looksWorn(d.Name) && strings.Contains(d.Name, wantC) && strings.Contains(strings.ToLower(d.Name), pref) {
				c, cok = d, true
				break
			}
		}
		if cok {
			break
		}
	}
	if rok && cok {
		t.Logf("CHOSEN render:  %q (id %.30s...)", r.Name, r.ID)
		t.Logf("CHOSEN capture: %q (id %.30s...)", c.Name, c.ID)
	}
	return r, c, rok && cok
}

func TestRealRoomDevices(t *testing.T) {
	skipUnlessRealRoom(t)
	if _, _, ok := pickDevices(t); !ok {
		t.Log("NO suitable speaker render device and/or non-headset capture device found")
	}
}

// ---------------------------------------------------------------- recording

type lbEvent struct {
	t   time.Duration
	cum int64
}

func TestRealRoomRecord(t *testing.T) {
	skipUnlessRealRoom(t)
	if os.Getenv("SQUADVOICE_REALROOM_RECORD") != "1" {
		t.Skip("set SQUADVOICE_REALROOM_RECORD=1 to play the test signal and record")
	}
	rdev, cdev, ok := pickDevices(t)
	if !ok {
		t.Fatal("no suitable devices; nothing played")
	}
	dir := dataDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	played := playedSignal()
	nFrames := totalSec * fs / frame

	pair := audio.NewRefPairer(0)
	var mu sync.Mutex
	var recording atomic.Bool
	var rendPos atomic.Int64
	var t0 time.Time
	mic := make([]float32, 0, (totalSec+2)*fs)
	ref := make([]float32, 0, (totalSec+2)*fs)
	var micT []time.Duration
	var lb []lbEvent
	var lbCum atomic.Int64
	tmp := make([]float32, frame)
	var micFramesAll atomic.Int64

	capt := audio.NewCapture(func(f []float32) {
		micFramesAll.Add(1)
		pair.Take(tmp) // the engine takes the reference of every microphone frame
		if !recording.Load() {
			return
		}
		mu.Lock()
		if len(mic) < nFrames*frame {
			mic = append(mic, f...)
			ref = append(ref, tmp...)
			micT = append(micT, time.Since(t0))
		}
		mu.Unlock()
	}, func(s audio.State) { t.Logf("capture state: %v", s) })

	loop := audio.NewLoopback(func(s []float32) {
		pair.Write(s)
		n := lbCum.Add(int64(len(s)))
		if recording.Load() {
			mu.Lock()
			lb = append(lb, lbEvent{time.Since(t0), n})
			mu.Unlock()
		}
	}, func(s audio.State) {
		live := s.Phase == audio.PhaseRunning
		pair.SetLive(live)
		pair.Reset()
		t.Logf("loopback state: %v", s)
	})

	ren := audio.NewRender(func(f []float32) {
		if !recording.Load() {
			t0 = time.Now()
			recording.Store(true)
		}
		p := int(rendPos.Add(frame)) - frame
		for i := range f {
			if p+i < len(played) {
				f[i] = played[p+i]
			} else {
				f[i] = 0
			}
		}
	}, func(s audio.State) { t.Logf("render state: %v", s) })

	capt.Start(cdev.ID)
	loop.Start(rdev.ID)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && (capt.State().Phase != audio.PhaseRunning || loop.State().Phase != audio.PhaseRunning) {
		time.Sleep(20 * time.Millisecond)
	}
	if capt.State().Phase != audio.PhaseRunning || loop.State().Phase != audio.PhaseRunning {
		capt.Close()
		loop.Close()
		t.Fatalf("streams did not start: capture %v loopback %v", capt.State(), loop.State())
	}
	time.Sleep(700 * time.Millisecond) // the reference ring primes
	t.Logf("starting playback (35 s) on %q, recording %q", rdev.Name, cdev.Name)
	ren.Start(rdev.ID)
	stop := time.Now().Add(45 * time.Second)
	for time.Now().Before(stop) && rendPos.Load() < int64(len(played)+fs/2) {
		time.Sleep(50 * time.Millisecond)
	}
	wall := time.Since(t0)
	ren.Close()
	capt.Close()
	loop.Close()

	mu.Lock()
	defer mu.Unlock()
	if len(mic) > nFrames*frame {
		mic, ref = mic[:nFrames*frame], ref[:nFrames*frame]
	}
	ps := pair.Stats()
	t.Logf("recorded %d mic frames (%.2f s) in %.2f s of wall clock; loopback delivered %d samples in total (%.2f s) ; renderer consumed %d samples",
		len(mic)/frame, float64(len(mic))/fs, wall.Seconds(), lbCum.Load(), float64(lbCum.Load())/fs, rendPos.Load())
	t.Logf("reference pairer: underruns=%d overruns=%d slips=%d fill=%d", ps.Underruns, ps.Overruns, ps.Slips, ps.Fill)
	if len(micT) > 2 {
		var maxGap time.Duration
		for i := 1; i < len(micT); i++ {
			if g := micT[i] - micT[i-1]; g > maxGap {
				maxGap = g
			}
		}
		span := micT[len(micT)-1] - micT[0]
		t.Logf("mic frame timing: %d frames over %.3f s (%.1f frames/s), largest gap %v", len(micT), span.Seconds(), float64(len(micT)-1)/span.Seconds(), maxGap)
	}
	if len(lb) > 2 {
		first, last := lb[0], lb[len(lb)-1]
		rate := float64(last.cum-first.cum) / (last.t - first.t).Seconds()
		var maxGap time.Duration
		for i := 1; i < len(lb); i++ {
			if g := lb[i].t - lb[i-1].t; g > maxGap {
				maxGap = g
			}
		}
		t.Logf("loopback: %d callbacks, %.0f samples/s over the recording, largest callback gap %v", len(lb), rate, maxGap)
	}
	for name, x := range map[string][]float32{"mic.wav": mic, "ref.wav": ref, "played.wav": played} {
		if err := writeWAV(filepath.Join(dir, name), x); err != nil {
			t.Fatal(err)
		}
	}
	meta := fmt.Sprintf("render=%s\ncapture=%s\nmicFrames=%d\nunderruns=%d overruns=%d slips=%d\n", rdev.Name, cdev.Name, len(mic)/frame, ps.Underruns, ps.Overruns, ps.Slips)
	_ = os.WriteFile(filepath.Join(dir, "meta.txt"), []byte(meta), 0o644)
}

// ---------------------------------------------------------------- analysis

func rmsDB(x []float32) float64 {
	if len(x) == 0 {
		return -120
	}
	var s float64
	for _, v := range x {
		s += float64(v) * float64(v)
	}
	return 10 * math.Log10(s/float64(len(x))+1e-12)
}

func energy(x []float32) float64 {
	var s float64
	for _, v := range x {
		s += float64(v) * float64(v)
	}
	return s
}

func statF(s any, name string) float64 {
	f := reflect.ValueOf(s).FieldByName(name)
	if !f.IsValid() {
		return math.NaN()
	}
	switch f.Kind() {
	case reflect.Float64, reflect.Float32:
		return f.Float()
	case reflect.Bool:
		if f.Bool() {
			return 1
		}
		return 0
	}
	return math.NaN()
}

type canceller interface {
	Process(mic, ref, out []float32)
	Reset()
}

type diagPt struct {
	frame                                int
	locked                               bool
	delayMs, erle, reduction, refDB, ref float64
	evidence                             float64
	converged                            float64
}

func newCanc(async, noSupp bool) *aec.Canceller {
	cfg := aec.Config{AsyncDelay: async}
	if noSupp {
		if f := reflect.ValueOf(&cfg).Elem().FieldByName("NoSuppressor"); f.IsValid() {
			f.SetBool(true)
		}
	}
	return aec.New(cfg)
}

func snap(c *aec.Canceller, fr int) diagPt {
	st := c.Stats()
	return diagPt{frame: fr, locked: st.DelayLocked, delayMs: st.DelayMs, erle: st.ERLE, reduction: statF(st, "ReductionDB"),
		refDB: statF(st, "RefDB"), evidence: statF(st, "Evidence"), converged: statF(st, "Converged")}
}

// runBare: high-pass then canceller, as the chain does, without the rest.
func runBare(mic, ref []float32, c *aec.Canceller) (out []float32, diag []diagPt) {
	hp := dsp.NewHighPass80()
	out = make([]float32, len(mic))
	buf := make([]float32, frame)
	n := len(mic) / frame
	c.Reset()
	for i := 0; i < n; i++ {
		copy(buf, mic[i*frame:(i+1)*frame])
		hp.Process(buf)
		c.Process(buf, ref[i*frame:(i+1)*frame], out[i*frame:(i+1)*frame])
		c.Flush()
		if i%25 == 24 {
			diag = append(diag, snap(c, i))
		}
	}
	return
}

type chainRun struct {
	sent     []float32 // what would be transmitted (zeros where the gate was shut)
	send     []bool
	echoOnly []bool
	level    []float64 // pre-AGC level per frame
	diag     []diagPt
}

func runChain(mic, ref []float32, c *aec.Canceller) chainRun {
	ch := dsp.NewCaptureChain()
	ch.Noise = dsp.NoiseAI
	ch.AutoGain = true
	ch.AutoSens = true
	ch.Gate = dsp.NewGateSeeded(1)
	ch.Gate.SetMode(dsp.GateVoice)
	ch.Gate.SetThreshold(-45)
	var tn int64
	ch.Now = func() int64 { tn += 20e6; return tn }
	if f := reflect.ValueOf(ch).Elem().FieldByName("EchoRefReady"); f.IsValid() {
		f.Set(reflect.ValueOf(func() bool { return true }))
	}
	var cur []float32
	if c != nil {
		ch.SetEcho(c, func(dst []float32) { copy(dst, cur) })
	}
	n := len(mic) / frame
	r := chainRun{sent: make([]float32, len(mic)), send: make([]bool, n), echoOnly: make([]bool, n), level: make([]float64, n)}
	proc := make([]float32, len(mic))
	buf := make([]float32, frame)
	for i := 0; i < n; i++ {
		cur = ref[i*frame : (i+1)*frame]
		copy(buf, mic[i*frame:(i+1)*frame])
		send, _ := ch.Process(buf, false)
		copy(proc[i*frame:], buf)
		r.level[i] = ch.LevelDB
		if v := reflect.ValueOf(ch).Elem().FieldByName("EchoOnly"); v.IsValid() {
			r.echoOnly[i] = v.Bool()
		}
		if send {
			r.send[i] = true
			for k := 1; k <= min(ch.LookBack(), 2) && i-k >= 0; k++ {
				r.send[i-k] = true
			}
		}
		if c != nil {
			c.Flush()
			if i%25 == 24 {
				r.diag = append(r.diag, snap(c, i))
			}
		}
	}
	for i := 0; i < n; i++ {
		if r.send[i] {
			copy(r.sent[i*frame:], proc[i*frame:(i+1)*frame])
		}
	}
	return r
}

type seg struct {
	name   string
	a, b   float64 // seconds
	echoOK bool    // far end plays
}

var segs = []seg{
	{"silence1", 0, tSpeech0, false},
	{"speech", tSpeech0, tSpeech1, true},
	{"silence2", tSpeech1, tMusic0, false},
	{"music", tMusic0, tMusic1, true},
	{"silence3", tMusic1, totalSec, false},
}

var wins = [][2]float64{{0, 1}, {1, 3}, {3, 8}, {8, 15}}

func fr(sec float64) int { return int(sec * fs / frame) }

// activeFrames lists frames of [a,b) frames where the reference is audible.
func refActive(ref []float32, i int) bool {
	return rmsDB(ref[i*frame:(i+1)*frame]) > -60
}

func erleWin(mic, out, ref []float32, a, b int) (erle float64, n int) {
	var em, eo float64
	for i := a; i < b; i++ {
		if !refActive(ref, i) {
			continue
		}
		em += energy(mic[i*frame : (i+1)*frame])
		eo += energy(out[i*frame : (i+1)*frame])
		n++
	}
	if n == 0 {
		return math.NaN(), 0
	}
	return 10 * math.Log10((em+1e-12)/(eo+1e-12)), n
}

func delayXcorr(mic, ref []float32, a, b float64) (ms, peak, second float64) {
	dec := 6
	n := int((b - a) * fs / float64(dec))
	m := make([]float64, n)
	r := make([]float64, n)
	o := int(a * fs)
	for i := 0; i < n; i++ {
		for k := 0; k < dec; k++ {
			m[i] += float64(mic[o+i*dec+k])
			r[i] += float64(ref[o+i*dec+k])
		}
	}
	maxLag := 500 * (fs / dec) / 1000
	var em, er float64
	for i := range m {
		em += m[i] * m[i]
		er += r[i] * r[i]
	}
	best, bl := -1.0, 0
	cs := make([]float64, maxLag)
	for l := 0; l < maxLag; l++ {
		var s float64
		for i := l; i < n; i++ {
			s += m[i] * r[i-l]
		}
		cs[l] = s / math.Sqrt(em*er+1e-30)
		if cs[l] > best {
			best, bl = cs[l], l
		}
	}
	for l := 0; l < maxLag; l++ {
		if abs(l-bl) > 8 && cs[l] > second {
			second = cs[l]
		}
	}
	return float64(bl) * 1000 / float64(fs/dec), best, second
}

func abs(a int) int {
	if a < 0 {
		return -a
	}
	return a
}

func TestRealRoomAnalyze(t *testing.T) {
	skipUnlessRealRoom(t)
	dir := dataDir()
	mic, err := readWAV(filepath.Join(dir, "mic.wav"))
	if err != nil {
		t.Skipf("no recording yet: %v", err)
	}
	ref, err := readWAV(filepath.Join(dir, "ref.wav"))
	if err != nil {
		t.Fatal(err)
	}
	if len(ref) < len(mic) {
		mic = mic[:len(ref)]
	}
	n := len(mic) / frame
	tag := os.Getenv("SQUADVOICE_REALROOM_TAG")
	if tag == "" {
		tag = "new"
	}
	if meta, err := os.ReadFile(filepath.Join(dir, "meta.txt")); err == nil {
		t.Logf("recording meta:\n%s", meta)
	}
	t.Logf("==== analysis of %d frames (%.1f s), canceller under test: %q ====", n, float64(n*frame)/fs, tag)

	// levels
	floor := rmsDB(mic[fr(0.5)*frame : fr(2.9)*frame])
	t.Logf("mic noise floor (silence1, 0.5-2.9 s): %.1f dBFS; ref there %.1f dBFS", floor, rmsDB(ref[fr(0.5)*frame:fr(2.9)*frame]))
	for _, s := range segs {
		a, b := fr(s.a)*frame, min(fr(s.b)*frame, len(mic))
		if a >= b {
			continue
		}
		var micA, refA float64
		var k int
		for i := a / frame; i < b/frame; i++ {
			if refActive(ref, i) {
				micA += energy(mic[i*frame : (i+1)*frame])
				refA += energy(ref[i*frame : (i+1)*frame])
				k++
			}
		}
		if k > 0 {
			t.Logf("%-9s mic rms %.1f dBFS overall; over %d far-end-active frames mic %.1f dBFS (%.1f dB above floor), ref %.1f dBFS",
				s.name, rmsDB(mic[a:b]), k, 10*math.Log10(micA/float64(k*frame)), 10*math.Log10(micA/float64(k*frame))-floor, 10*math.Log10(refA/float64(k*frame)))
		} else {
			t.Logf("%-9s mic rms %.1f dBFS (ref silent)", s.name, rmsDB(mic[a:b]))
		}
	}
	for _, s := range segs {
		if s.echoOK && fr(s.a) < n {
			ms, pk, sec := delayXcorr(mic, ref, s.a+1, min(s.b, float64(n*frame)/fs)-0.5)
			t.Logf("cross-correlation delay (mic behind paired ref) in %s: %.1f ms, corr %.3f (second peak %.3f)", s.name, ms, pk, sec)
		}
	}

	// standalone canceller: ERLE per window, linear-only and full
	for _, v := range []struct {
		name          string
		async, noSupp bool
	}{{"full (async off)", false, false}, {"linear only (no suppressor)", false, true}, {"full (async on, as the app)", true, false}} {
		c := newCanc(v.async, v.noSupp)
		out, diag := runBare(mic, ref, c)
		c.Close()
		if v.noSupp {
			if f := reflect.ValueOf(aec.Config{}).FieldByName("NoSuppressor"); !f.IsValid() {
				t.Logf("[%s] %s: n/a in this version", tag, v.name)
				continue
			}
		}
		t.Logf("[%s] canceller %s: ERLE (mic vs output energy over far-end-active frames), output level vs mic noise floor", tag, v.name)
		for _, s := range segs {
			if !s.echoOK {
				continue
			}
			line := fmt.Sprintf("   %-7s", s.name)
			for _, w := range wins {
				a, b := fr(s.a+w[0]), min(fr(s.b), fr(s.a+w[1]))
				if a >= n || a >= b {
					continue
				}
				e, k := erleWin(mic, out, ref, a, min(b, n))
				var oe float64
				for i := a; i < min(b, n); i++ {
					if refActive(ref, i) {
						oe += energy(out[i*frame : (i+1)*frame])
					}
				}
				ol := 10 * math.Log10(oe/float64(max(k, 1)*frame)+1e-12)
				line += fmt.Sprintf(" | %g-%gs: ERLE %5.1f dB, out %5.1f dBFS (floor%+5.1f) n=%d", w[0], w[1], e, ol, ol-floor, k)
			}
			t.Log(line)
		}
		lock, conv := -1, -1
		for _, d := range diag {
			if lock < 0 && d.locked {
				lock = d.frame
			}
			if conv < 0 && d.converged == 1 {
				conv = d.frame
			}
		}
		t.Logf("   delay lock at frame %d (%.2f s from the start, %.2f s after the speech began), converged(ERLE>=10) at frame %d (%.2f s)", lock, float64(lock*frame)/fs, float64(lock*frame)/fs-tSpeech0, conv, float64(conv*frame)/fs)
		if !v.noSupp {
			for _, d := range diag {
				sec := float64(d.frame+1) * frame / fs
				if int(sec*10)%50 == 0 || d.frame+1 == n { // every 5 s
					t.Logf("   diag @%5.1fs locked=%v delay=%.1fms erle=%.1f reduction=%.1f refDB=%.1f evidence=%v", sec, d.locked, d.delayMs, d.erle, d.reduction, d.refDB, d.evidence == 1)
				}
			}
		}
		if v.name == "full (async off)" {
			_ = writeWAV(filepath.Join(dir, "aec_only_"+tag+".wav"), out)
		}
	}

	// the whole capture chain: echo off, and the canceller under test
	type variant struct {
		name string
		c    *aec.Canceller
	}
	vs := []variant{{"echo OFF", nil}, {"echo ON " + tag + " (async off)", newCanc(false, false)}, {"echo ON " + tag + " (async on, as the app)", newCanc(true, false)}}
	for vi, v := range vs {
		r := runChain(mic, ref, v.c)
		if v.c != nil {
			v.c.Close()
		}
		t.Logf("[%s] capture chain (AI suppression, AGC, voice gate -45 dB + auto sensitivity), %s:", tag, v.name)
		for _, s := range segs {
			a, b := fr(s.a), min(fr(s.b), n)
			var sentN, tot, actN, actSent int
			var sentE, micE float64
			for i := a; i < b; i++ {
				tot++
				act := refActive(ref, i)
				if act {
					actN++
				}
				if r.send[i] {
					sentN++
					sentE += energy(r.sent[i*frame : (i+1)*frame])
					micE += energy(mic[i*frame : (i+1)*frame])
					if act {
						actSent++
					}
				}
			}
			rel := "-"
			lv := "-"
			if sentN > 0 {
				lv = fmt.Sprintf("%.1f dBFS", 10*math.Log10(sentE/float64(sentN*frame)+1e-12))
				rel = fmt.Sprintf("%+.1f dB vs mic (mic %.1f dBFS)", 10*math.Log10((sentE+1e-12)/(micE+1e-12)), 10*math.Log10(micE/float64(sentN*frame)+1e-12))
			}
			if v.c != nil && tag == "new" && (s.name == "speech" || s.name == "music") && sentN*50 > tot {
				// The regression this recording pins down: the far end alone
				// (the user silent) must not be transmitted, whatever its sound.
				t.Errorf("[%s] %s: %d of %d frames of far-end-only %s were sent (at most 2%% allowed)", v.name, s.name, sentN, tot, s.name)
			}
			t.Logf("   %-9s frames sent %4d of %4d (%.0f%%); of far-end-active frames %d of %d sent; sent level %s; sent/mic %s", s.name, sentN, tot, 100*float64(sentN)/float64(max(tot, 1)), actSent, actN, lv, rel)
			if s.echoOK {
				line := "      per window sent frames:"
				for _, w := range wins {
					wa, wb := fr(s.a+w[0]), min(fr(s.b), min(fr(s.a+w[1]), n))
					if wa >= wb {
						continue
					}
					c := 0
					for i := wa; i < wb; i++ {
						if r.send[i] {
							c++
						}
					}
					line += fmt.Sprintf(" %g-%gs: %d/%d", w[0], w[1], c, wb-wa)
				}
				t.Log(line)
			}
		}
		if v.c != nil && tag == "new" {
			// The first 1.6 s after the music ended: the room's tail only.
			a, b := fr(tMusic1), min(fr(tMusic1+1.6), n)
			tail := 0
			for i := a; i < b; i++ {
				if r.send[i] {
					tail++
				}
			}
			t.Logf("   music tail (%d-%.1f s): %d of %d frames sent", tMusic1, tMusic1+1.6, tail, b-a)
			if tail*50 > b-a {
				t.Errorf("[%s] %d of %d frames of the music's tail were sent", v.name, tail, b-a)
			}
		}
		var eo int
		for _, b := range r.echoOnly {
			if b {
				eo++
			}
		}
		if vi == 1 {
			line := "   per second [sent/echoOnly of 50, mean pre-AGC level dBFS]:"
			for sec := 0; sec*50+50 <= n; sec++ {
				var sn, eo int
				var lv float64
				for i := sec * 50; i < sec*50+50; i++ {
					if r.send[i] {
						sn++
					}
					if r.echoOnly[i] {
						eo++
					}
					lv += r.level[i]
				}
				line += fmt.Sprintf(" %d:[%d/%d,%.0f]", sec, sn, eo, lv/50)
			}
			t.Log(line)
		}
		t.Logf("   frames the chain took for residual echo (EchoOnly): %d of %d", eo, n)
		if vi == 1 || (vi == 2 && v.c != nil) {
			for _, d := range r.diag {
				sec := float64(d.frame+1) * frame / fs
				if int(sec*10)%100 == 0 { // every 10 s
					t.Logf("   diagnostic @%5.1fs: locked=%v delay=%.1f ms reduction=%.1f dB erle=%.1f ref=%.1f dB evidence=%v", sec, d.locked, d.delayMs, d.reduction, d.erle, d.refDB, d.evidence == 1)
				}
			}
		}
		if vi == 0 {
			_ = writeWAV(filepath.Join(dir, "sent_off.wav"), r.sent)
		}
		if vi == 1 {
			_ = writeWAV(filepath.Join(dir, "sent_"+tag+".wav"), r.sent)
		}
	}
}
