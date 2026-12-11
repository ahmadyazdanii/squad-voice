package dsp

import (
	"encoding/binary"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"sort"
	"testing"

	"squadvoice/internal/rnnoise"
)

// This file measures the AI suppressor against the standard one on a speech
// recording mixed with synthetic noise. It runs only when SQUADVOICE_EVAL_WAV
// names a 48 kHz mono 16-bit WAV file with speech; SQUADVOICE_EVAL_OUT, if
// set, receives before/after WAV files.

func readWAV16(path string) ([]float32, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(b) < 12 || string(b[:4]) != "RIFF" || string(b[8:12]) != "WAVE" {
		return nil, fmt.Errorf("not a WAV file")
	}
	p := 12
	for p+8 <= len(b) {
		id, n := string(b[p:p+4]), int(binary.LittleEndian.Uint32(b[p+4:]))
		p += 8
		if id == "data" {
			if p+n > len(b) {
				n = len(b) - p
			}
			out := make([]float32, n/2)
			for i := range out {
				out[i] = float32(int16(binary.LittleEndian.Uint16(b[p+2*i:]))) / 32768
			}
			return out, nil
		}
		p += n + n&1
	}
	return nil, fmt.Errorf("no data chunk")
}

func writeWAV16(path string, x []float32) error {
	b := make([]byte, 44+2*len(x))
	copy(b, "RIFF")
	binary.LittleEndian.PutUint32(b[4:], uint32(36+2*len(x)))
	copy(b[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(b[16:], 16)
	binary.LittleEndian.PutUint16(b[20:], 1)
	binary.LittleEndian.PutUint16(b[22:], 1)
	binary.LittleEndian.PutUint32(b[24:], 48000)
	binary.LittleEndian.PutUint32(b[28:], 96000)
	binary.LittleEndian.PutUint16(b[32:], 2)
	binary.LittleEndian.PutUint16(b[34:], 16)
	copy(b[36:], "data")
	binary.LittleEndian.PutUint32(b[40:], uint32(2*len(x)))
	for i, v := range x {
		s := math.Max(-1, math.Min(1, float64(v)))
		binary.LittleEndian.PutUint16(b[44+2*i:], uint16(int16(math.Round(s*32767))))
	}
	return os.WriteFile(path, b, 0o644)
}

// Synthetic noises, deterministic.

func noiseWhite(n int, seed uint64) []float32 {
	r := rand.New(rand.NewPCG(seed, 11))
	x := make([]float32, n)
	for i := range x {
		x[i] = float32(r.NormFloat64())
	}
	return x
}

// noisePink uses Paul Kellet's filter.
func noisePink(n int, seed uint64) []float32 {
	r := rand.New(rand.NewPCG(seed, 12))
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
	return x
}

// noiseFan is a PC fan: a hum at 60 Hz with harmonics, blade-pass tones with
// slow drift and low-passed broadband air noise.
func noiseFan(n int, seed uint64) []float32 {
	r := rand.New(rand.NewPCG(seed, 13))
	x := make([]float32, n)
	var lp1, lp2 float64
	for i := range x {
		t := float64(i) / 48000
		v := 0.0
		for h := 1; h <= 8; h++ {
			v += math.Sin(2*math.Pi*60*float64(h)*t) / float64(h)
		}
		blade := 1 + 0.02*math.Sin(2*math.Pi*0.3*t)
		v += 0.5 * math.Sin(2*math.Pi*180*blade*t)
		v += 0.3 * math.Sin(2*math.Pi*1450*blade*t)
		w := r.NormFloat64()
		lp1 += 0.08 * (w - lp1)
		lp2 += 0.08 * (lp1 - lp2)
		x[i] = float32(0.6*v + 6*lp2)
	}
	return x
}

// clickTimes returns the start samples of the keyboard clicks.
func noiseKeyboard(n int, seed uint64) (x []float32, onsets []int) {
	r := rand.New(rand.NewPCG(seed, 14))
	x = make([]float32, n)
	pos := 48000 / 2
	for pos < n-4800 {
		// Burst of typing: 4-10 keys 90-220 ms apart, then a pause.
		keys := 4 + r.IntN(7)
		for k := 0; k < keys && pos < n-4800; k++ {
			amp := 0.6 + 0.8*r.Float64()
			onsets = append(onsets, pos)
			addClick(x[pos:], amp, r)
			// key release, quieter, 60-120 ms later
			if rel := pos + 2900 + r.IntN(2900); rel < n-2400 {
				addClick(x[rel:], amp*0.4, r)
			}
			pos += 4300 + r.IntN(6200)
		}
		pos += 48000 + r.IntN(96000)
	}
	return x, onsets
}

// addClick adds a key click: a very short broadband tick, a damped noise resonance
// of the key cap and a low "thock" of the case, all noise driven (no steady
// tones), about 15 ms long.
func addClick(x []float32, amp float64, r *rand.Rand) {
	res := func(f, tau float64) (a1, a2, g float64) {
		rr := math.Exp(-1 / (tau * 48000))
		return 2 * rr * math.Cos(2*math.Pi*f/48000), -rr * rr, math.Sqrt(1 - rr)
	}
	k1, k2, g1 := res(1500+2500*r.Float64(), 0.003)
	l1, l2, g2 := res(120+150*r.Float64(), 0.006)
	var y1, y2, z1, z2 float64
	for i := 0; i < 2400 && i < len(x); i++ {
		t := float64(i) / 48000
		w := r.NormFloat64()
		y := g1*w + k1*y1 + k2*y2
		y2, y1 = y1, y
		z := g2*w + l1*z1 + l2*z2
		z2, z1 = z1, z
		v := 0.8*w*math.Exp(-t/0.0006) + 1.6*y*math.Exp(-t/0.003) + 2.5*z*math.Exp(-t/0.006)
		x[i] += float32(amp * v)
	}
}

func rmsOf(x []float32) float64 {
	var s float64
	for _, v := range x {
		s += float64(v) * float64(v)
	}
	return math.Sqrt(s / math.Max(1, float64(len(x))))
}

func db(r float64) float64 { return 20 * math.Log10(math.Max(r, 1e-9)) }

// frames are 20 ms.
const evalFrame = 960

func frameRMS(x []float32) []float64 {
	n := len(x) / evalFrame
	out := make([]float64, n)
	for i := range out {
		out[i] = rmsOf(x[i*evalFrame : (i+1)*evalFrame])
	}
	return out
}

type evalRun struct {
	out []float32
	vad []float64 // per 20 ms frame, max of the two 10 ms values
	ns  float64   // microseconds per 20 ms frame
}

// runStd returns the standard suppressor output aligned to the input (its
// 5 ms delay removed).
func runStd(x []float32) []float32 {
	ns := NewNoiseSuppressor()
	y := append([]float32(nil), x...)
	for i := 0; i+evalFrame <= len(y); i += evalFrame {
		ns.Process(y[i : i+evalFrame])
	}
	return alignDelay(y, NSHop)
}

// runAI is the AI mode of the chain for quiet rooms (the network on the raw
// input); runAIOpt(x, true) is the variant with the standard suppressor in
// front, used by the chain while steady noise is loud.
func runAI(x []float32) evalRun { return runAIOpt(x, false) }

func runAIOpt(x []float32, withStd bool) evalRun {
	d := rnnoise.New()
	ns := NewNoiseSuppressor()
	y := append([]float32(nil), x...)
	r := evalRun{vad: make([]float64, len(x)/evalFrame)}
	delay := rnnoise.FrameSize
	if withStd {
		delay += NSHop
	}
	for i := 0; i+evalFrame <= len(y); i += evalFrame {
		if withStd {
			ns.Process(y[i : i+evalFrame])
		}
		v1, _ := d.Process(y[i:i+480], y[i:i+480])
		v2, _ := d.Process(y[i+480:i+960], y[i+480:i+960])
		r.vad[i/evalFrame] = math.Max(float64(v1), float64(v2))
	}
	r.out = alignDelay(y, delay)
	return r
}

func alignDelay(y []float32, d int) []float32 {
	out := make([]float32, len(y))
	copy(out, y[d:])
	return out
}

func mix(speech, noise []float32, snrDB float64, ref []float64) []float32 {
	// SNR is relative to the speech level over active frames.
	var sum float64
	var cnt int
	fr := frameRMS(speech)
	for _, v := range fr {
		if db(v) > -50 {
			sum += v * v
			cnt++
		}
	}
	sp := math.Sqrt(sum / math.Max(1, float64(cnt)))
	nz := activeRMS(noise[:len(speech)])
	g := sp / nz / math.Pow(10, snrDB/20)
	out := make([]float32, len(speech))
	for i := range out {
		out[i] = speech[i] + float32(g)*noise[i]
	}
	return out
}

func TestEvalAI(t *testing.T) {
	path := os.Getenv("SQUADVOICE_EVAL_WAV")
	if path == "" {
		t.Skip("SQUADVOICE_EVAL_WAV not set")
	}
	sp, err := readWAV16(path)
	if err != nil {
		t.Fatal(err)
	}
	outDir := os.Getenv("SQUADVOICE_EVAL_OUT")
	n := len(sp) / evalFrame * evalFrame
	sp = sp[:n]
	fr := frameRMS(sp)
	var active, pause []int
	for i, v := range fr {
		switch {
		case db(v) > -45:
			active = append(active, i)
		case db(v) < -70:
			pause = append(pause, i)
		}
	}
	lv := append([]float64(nil), fr...)
	sort.Float64s(lv)
	t.Logf("speech: %.1f s, %d active frames (> -45 dBFS), %d pause frames (< -70 dBFS), level p10/p50/p90 %.1f/%.1f/%.1f dBFS",
		float64(n)/48000, len(active), len(pause), db(lv[len(lv)/10]), db(lv[len(lv)/2]), db(lv[len(lv)*9/10]))

	// Clean speech distortion.
	cleanAI := runAI(sp)
	cleanAIonly := runAIOpt(sp, true)
	t.Logf("clean speech: with the standard suppressor in front SNR %.1f dB, LSD %.2f dB", sdr(sp, cleanAIonly.out, active), lsd(sp, cleanAIonly.out, active))
	cleanStd := runStd(sp)
	t.Logf("clean speech: AI  SNR %.1f dB, LSD %.2f dB, level change %.2f dB, VAD mean on active %.2f, on pauses %.2f",
		sdr(sp, cleanAI.out, active), lsd(sp, cleanAI.out, active), db(rmsAt(cleanAI.out, active))-db(rmsAt(sp, active)), meanAt(cleanAI.vad, active), meanAt(cleanAI.vad, pause))
	t.Logf("clean speech: STD SNR %.1f dB, LSD %.2f dB, level change %.2f dB",
		sdr(sp, cleanStd, active), lsd(sp, cleanStd, active), db(rmsAt(cleanStd, active))-db(rmsAt(sp, active)))

	kb, onsets := noiseKeyboard(n, 5)
	noises := []struct {
		name string
		x    []float32
	}{{"white", noiseWhite(n, 1)}, {"pink", noisePink(n, 2)}, {"fan", noiseFan(n, 3)}, {"keyboard", kb}}
	t.Logf("%-9s %5s | %-24s | %-24s | %-24s | %s", "noise", "SNR", "pause reduction dB (std/AI)", "noise reduction in speech dB (std/AI)", "speech LSD dB (std/AI)", "AI vad speech/pause")
	for _, nz := range noises {
		for _, snr := range []float64{20, 10, 5, 0} {
			noisy := mix(sp, nz.x, snr, nil)
			std := runStd(noisy)
			ai := runAI(noisy)
			// Noise left over, measured against what the same suppressor does to the
			// clean speech, so its own speech distortion is not counted as noise.
			pr := func(y, yc []float32) float64 {
				return db(rmsOfDiff(noisy, sp, pause)) - db(rmsOfDiff(y, yc, pause))
			}
			eg := func(y, yc []float32) float64 {
				return db(rmsOfDiff(noisy, sp, active)) - db(rmsOfDiff(y, yc, active))
			}
			t.Logf("%-9s %5.0f | %10.1f / %-10.1f | %10.1f / %-10.1f | %10.2f / %-10.2f | %.2f / %.2f", nz.name, snr,
				pr(std, cleanStd), pr(ai.out, cleanAI.out), eg(std, cleanStd), eg(ai.out, cleanAI.out), lsd(sp, std, active), lsd(sp, ai.out, active), meanAt(ai.vad, active), meanAt(ai.vad, pause))
			if outDir != "" && snr == 10 {
				m := min(n, 48000*20)
				for _, f := range []struct {
					tag string
					x   []float32
				}{{"noisy", noisy}, {"standard", std}, {"ai", ai.out}} {
					_ = writeWAV16(filepath.Join(outDir, fmt.Sprintf("%s-snr%d-%s.wav", nz.name, int(snr), f.tag)), f.x[:m])
				}
			}
		}
	}
	// Keyboard clicks: energy around each click onset (the click and 60 ms).
	var evS, evA, evN float64
	var cnt int
	noisy := mix(sp, kb, 10, nil)
	std, ai := runStd(noisy), runAI(noisy).out
	for _, o := range onsets {
		if o+3000 > n {
			continue
		}
		// only clicks in speech pauses of the clean signal
		if fr[o/evalFrame] > math.Pow(10, -70.0/20) {
			continue
		}
		evN += eAt(noisy, o, 2880)
		evS += eAt(std, o, 2880)
		evA += eAt(ai, o, 2880)
		cnt++
	}
	t.Logf("keyboard clicks in pauses at 10 dB SNR (%d clicks): energy reduction std %.1f dB, AI %.1f dB", cnt, 10*math.Log10(evN/evS), 10*math.Log10(evN/evA))
	cnt = 0
	evS, evA, evN = 0, 0, 0
	for _, o := range onsets {
		if o+3000 > n || fr[o/evalFrame] < math.Pow(10, -35.0/20) {
			continue
		}
		evN += eAt(noisy, o, 2880) - eAt(sp, o, 2880)
		evS += eAt(std, o, 2880) - eAt(sp, o, 2880)
		evA += eAt(ai, o, 2880) - eAt(sp, o, 2880)
		cnt++
	}
	t.Logf("keyboard clicks during loud speech (%d clicks), excess energy over clean speech: noisy %.3g, std %.3g, AI %.3g", cnt, evN, evS, evA)

	if outDir != "" {
		m := min(n, 48000*20)
		_ = writeWAV16(filepath.Join(outDir, "clean-speech.wav"), sp[:m])
		_ = writeWAV16(filepath.Join(outDir, "clean-speech-ai.wav"), cleanAI.out[:m])
		_ = writeWAV16(filepath.Join(outDir, "clean-speech-standard.wav"), cleanStd[:m])
	}
}

func eAt(x []float32, o, n int) float64 {
	var s float64
	for _, v := range x[o : o+n] {
		s += float64(v) * float64(v)
	}
	return s
}

func rmsAt(x []float32, frames []int) float64 {
	var s float64
	for _, f := range frames {
		for _, v := range x[f*evalFrame : (f+1)*evalFrame] {
			s += float64(v) * float64(v)
		}
	}
	return math.Sqrt(s / math.Max(1, float64(len(frames)*evalFrame)))
}

func rmsOfDiff(x, ref []float32, frames []int) float64 {
	var s float64
	for _, f := range frames {
		for i := f * evalFrame; i < (f+1)*evalFrame; i++ {
			d := float64(x[i] - ref[i])
			s += d * d
		}
	}
	return math.Sqrt(s / math.Max(1, float64(len(frames)*evalFrame)))
}

func meanAt(x []float64, frames []int) float64 {
	var s float64
	for _, f := range frames {
		s += x[f]
	}
	return s / math.Max(1, float64(len(frames)))
}

// sdr is the signal to distortion ratio of y against ref over the frames, with
// the best constant gain removed so a plain level change is not distortion.
func sdr(ref, y []float32, frames []int) float64 {
	var xy, yy, xx float64
	for _, f := range frames {
		for i := f * evalFrame; i < (f+1)*evalFrame; i++ {
			xy += float64(ref[i]) * float64(y[i])
			yy += float64(y[i]) * float64(y[i])
			xx += float64(ref[i]) * float64(ref[i])
		}
	}
	g := xy / math.Max(yy, 1e-12)
	e := xx - 2*g*xy + g*g*yy
	return 10 * math.Log10(xx/math.Max(e, 1e-12))
}

// lsd is the log-spectral distance between ref and y over the frames, in dB,
// on 1024-point Hann-windowed spectra between 100 Hz and 8 kHz of the
// reference (where the synthetic speech has energy), with a floor 60 dB under
// the frame maximum so the empty parts of the spectrum do not dominate.
func lsd(ref, y []float32, frames []int) float64 {
	const nfft = 1024
	f := newFFT(nfft)
	win := make([]float64, nfft)
	for i := range win {
		win[i] = 0.5 - 0.5*math.Cos(2*math.Pi*float64(i)/nfft)
	}
	spec := func(x []float32, off int) []float64 {
		re := make([]float32, nfft)
		im := make([]float32, nfft)
		for i := 0; i < nfft; i++ {
			re[i] = x[off+i] * float32(win[i])
		}
		f.transform(re, im, false)
		p := make([]float64, nfft/2)
		for k := range p {
			p[k] = float64(re[k])*float64(re[k]) + float64(im[k])*float64(im[k])
		}
		return p
	}
	var total float64
	var cnt int
	for _, fr := range frames {
		off := fr*evalFrame + (evalFrame-nfft)/2
		a, b := spec(ref, off), spec(y, off)
		var mx float64
		for _, v := range a {
			mx = math.Max(mx, v)
		}
		floor := mx * 1e-6
		var s float64
		var m int
		for k := 4; k < 170; k++ { // 100 Hz .. 8 kHz
			la := 10 * math.Log10(math.Max(a[k], floor))
			lb := 10 * math.Log10(math.Max(b[k], floor))
			s += (la - lb) * (la - lb)
			m++
		}
		total += math.Sqrt(s / float64(m))
		cnt++
	}
	return total / math.Max(1, float64(cnt))
}

// activeRMS is the RMS over the 20 ms frames that are not nearly silent
// compared with the loudest one, so sparse noise such as key clicks is
// measured while it sounds.
func activeRMS(x []float32) float64 {
	fr := frameRMS(x)
	var mx float64
	for _, v := range fr {
		mx = math.Max(mx, v)
	}
	var s float64
	var n int
	for i, v := range fr {
		if v > 0.01*mx {
			for _, u := range x[i*evalFrame : (i+1)*evalFrame] {
				s += float64(u) * float64(u)
			}
			n += evalFrame
		}
	}
	return math.Sqrt(s / math.Max(1, float64(n)))
}
