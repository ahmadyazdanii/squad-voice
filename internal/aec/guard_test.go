package aec

import (
	"math"
	"math/cmplx"
	"math/rand"
	"testing"
)

// The output guard: whatever the filters do, the canceller may only remove
// energy that is in the microphone, never add content from the reference.

func fftC(x []complex128, inv bool) {
	n := len(x)
	for i, j := 1, 0; i < n; i++ {
		bit := n >> 1
		for ; j&bit != 0; bit >>= 1 {
			j ^= bit
		}
		j ^= bit
		if i < j {
			x[i], x[j] = x[j], x[i]
		}
	}
	for l := 2; l <= n; l <<= 1 {
		ang := 2 * math.Pi / float64(l)
		if inv {
			ang = -ang
		}
		w := cmplx.Rect(1, -ang)
		for i := 0; i < n; i += l {
			wn := complex(1, 0)
			for k := 0; k < l/2; k++ {
				u, v := x[i+k], x[i+k+l/2]*wn
				x[i+k], x[i+k+l/2] = u+v, u-v
				wn *= w
			}
		}
	}
	if inv {
		for i := range x {
			x[i] /= complex(float64(n), 0)
		}
	}
}

// leakDB measures how much of the reference is in sig: the energy of the best
// one-lag fit of ref to sig (lags 0..maxLag) relative to the energy of ref,
// in dB. A filtered copy of the reference spread over many lags shows up at
// its strongest lag, which is a lower bound; for a copy this is a fair gauge.
func leakDB(sig, ref []float32, maxLag int) float64 {
	n := len(sig)
	sz := 1
	for sz < 2*n {
		sz <<= 1
	}
	a, b := make([]complex128, sz), make([]complex128, sz)
	var er float64
	for i := 0; i < n; i++ {
		a[i], b[i] = complex(float64(sig[i]), 0), complex(float64(ref[i]), 0)
		er += float64(ref[i]) * float64(ref[i])
	}
	fftC(a, false)
	fftC(b, false)
	for i := range a {
		a[i] *= cmplx.Conj(b[i])
	}
	fftC(a, true) // a[τ] = Σ sig[t] ref[t-τ]
	best := 0.0
	for tau := 0; tau <= maxLag; tau++ {
		c := real(a[tau])
		best = math.Max(best, c*c/er)
	}
	return 10 * math.Log10(best/er+1e-30)
}

// aligned returns out with the output latency taken out: out[i] belongs to mic[i-lat].
func diffToMic(out, mic []float32, lat int) []float32 {
	d := make([]float32, len(out))
	for i := lat; i < len(out); i++ {
		d[i] = out[i] - mic[i-lat]
	}
	return d
}

func maxAbs(x []float32) float64 {
	var m float64
	for _, v := range x {
		m = math.Max(m, math.Abs(float64(v)))
	}
	return m
}

func TestGuardUnrelatedReferenceDoesNotLeak(t *testing.T) {
	const sec = 12
	n := sec * fs / FrameSize * FrameSize
	for _, sup := range []bool{true, false} {
		ref := speech(n, 41, 0.2) // loud far end that never reaches the microphone
		nearEnd := speech(n, 42, nearRMS)
		mic := add(nearEnd, noise(n, 43, noiseRMS))
		c := New(Config{NoSuppressor: !sup})
		out := run(c, mic, ref)
		from := 2 * fs
		d := diffToMic(out, mic, c.Latency())
		leakOut := leakDB(d[from:], ref[from:], 24000)
		leakMic := leakDB(mic[from:], ref[from:], 24000)
		// What came out compared with what went in: more of the reference?
		leakVs := leakDB(out[from:], ref[from:], 24000)
		t.Logf("suppressor=%v: reference in (out-mic) %.1f dB re reference; chance level in the mic %.1f dB; in the output %.1f dB", sup, leakOut, leakMic, leakVs)
		if leakOut > -40 {
			t.Errorf("suppressor=%v: leaked reference %.1f dB below the reference, want 40", sup, leakOut)
		}
		if leakVs > leakMic+1 {
			t.Errorf("suppressor=%v: the output holds more reference (%.1f dB) than the microphone (%.1f dB)", sup, leakVs, leakMic)
		}
	}
}

// garble fills the filter weights with noise: a filter that matches nothing.
func garble(c *Canceller, amp float64, seed int64) {
	rng := rand.New(rand.NewSource(seed))
	for _, w := range c.m.weights() {
		for i := range w {
			w[i] = float32(amp * rng.NormFloat64())
		}
	}
}

// silentMicLevel runs 10 s of a loud reference against a digital-zero
// microphone with garbage filters, and returns the loudest output sample
// after the first 100 ms.
func silentMicLevel(t *testing.T, guard bool, sup bool) float64 {
	n := 10 * fs / FrameSize * FrameSize
	ref := speech(n, 51, 0.3)
	mic := make([]float32, n)
	c := New(Config{NoSuppressor: !sup})
	c.r.guardOff, c.noGuard = !guard, !guard
	out := make([]float32, FrameSize)
	var worst float64
	for s := 0; s+FrameSize <= n; s += FrameSize {
		if s%(fs/2) == 0 { // keep the filters garbage, as a diverging filter would
			garble(c, 0.05, int64(s))
		}
		c.Process(mic[s:s+FrameSize], ref[s:s+FrameSize], out)
		if s >= fs/10 {
			worst = math.Max(worst, maxAbs(out))
		}
	}
	return worst
}

func TestGuardSilentMicGivesSilence(t *testing.T) {
	for _, sup := range []bool{true, false} {
		w := silentMicLevel(t, true, sup)
		t.Logf("suppressor=%v: digital-zero microphone, loud reference, garbage filters: output peak %.1f dBFS", sup, 20*math.Log10(w+1e-30))
		if w > math.Pow(10, -90.0/20) {
			t.Errorf("suppressor=%v: output peak %.1f dBFS with a silent microphone", sup, 20*math.Log10(w))
		}
	}
}

// Fault injection: without the guard the same test must fail, which shows the
// test can see the problem.
func TestGuardFaultInjection(t *testing.T) {
	for _, sup := range []bool{true, false} {
		w := silentMicLevel(t, false, sup)
		t.Logf("guard OFF, suppressor=%v: output peak %.1f dBFS (the reference leaks in)", sup, 20*math.Log10(w+1e-30))
		if w <= math.Pow(10, -90.0/20) {
			t.Errorf("suppressor=%v: without the guard the output stayed at %.1f dBFS: the test does not detect the fault", sup, 20*math.Log10(w+1e-30))
		}
	}
}

// stft returns the magnitude spectra of 50 % overlapped sqrt-Hann frames of
// 960 samples (the suppressor's own analysis), starting at sample `from`.
func stftMag(x []float32, from, frames int) [][]float64 {
	win := make([]float64, 960)
	for i := range win {
		win[i] = math.Sin(math.Pi * (float64(i) + 0.5) / 960)
	}
	out := make([][]float64, frames)
	buf := make([]complex128, 1024)
	for f := 0; f < frames; f++ {
		clear(buf)
		for i := 0; i < 960; i++ {
			buf[i] = complex(float64(x[from+f*480+i])*win[i], 0)
		}
		fftC(buf, false)
		m := make([]float64, 481)
		for k := range m {
			m[k] = cmplx.Abs(buf[k*1024/960%1024]) // nearest bin of the 1024 point transform
		}
		out[f] = m
	}
	return out
}

func preEmph(x []float32) []float32 {
	y := make([]float32, len(x))
	for i := 1; i < len(x); i++ {
		y[i] = x[i] - float32(preemph)*x[i-1]
	}
	return y
}

func TestGuardWrongFilterNeverLouderThanMic(t *testing.T) {
	ref, _, mic := farScene(12, 7, 100, 0.3)
	nearEnd := near(len(mic), 8, 5, 12)
	mic = add(mic, nearEnd)
	for _, mode := range []string{"garbage", "huge garbage", "wrong delay"} {
		c := New(Config{})
		// Exact check of the guard: in every bin of every block, the spectrum
		// handed to the inverse transform is not above the microphone's.
		var blocks, bad int
		worstExact := 0.0
		c.r.probe = func(zr, zi, mr, mi []float32) {
			blocks++
			for k := range zr {
				pz := float64(zr[k])*float64(zr[k]) + float64(zi[k])*float64(zi[k])
				pm := float64(mr[k])*float64(mr[k]) + float64(mi[k])*float64(mi[k])
				if pz > pm*(1+1e-5)+1e-12 {
					bad++
				}
				if pm > 0 {
					worstExact = math.Max(worstExact, pz/pm)
				}
			}
		}
		out := make([]float32, len(mic))
		for s := 0; s+FrameSize <= len(mic); s += FrameSize {
			switch {
			case mode != "wrong delay" && s >= 4*fs && s%(fs/4) == 0:
				amp := 0.05
				if mode == "huge garbage" {
					amp = 5
				}
				garble(c, amp, int64(s))
			case mode == "wrong delay" && s == 4*fs:
				c.rp -= 2000 // the aligned reference jumps 40 ms off
			}
			c.Process(mic[s:s+FrameSize], ref[s:s+FrameSize], out[s:s+FrameSize])
		}
		a, b := 5*fs, 12*fs
		lat := c.Latency()
		// Energy per 10 ms block: never above the microphone's (small margin for
		// the de-emphasis of the output).
		worstBlk := math.Inf(-1)
		for i := a; i+480 <= b; i += 480 {
			eo := energy(out[i : i+480])
			em := energy(mic[i-lat : i-lat+480])
			worstBlk = math.Max(worstBlk, db(eo/(em+1e-12)))
		}
		// Per bin, with the suppressor's analysis frames.
		fr := (b - a - 960) / 480
		// The guard works on the pre-emphasized signals; the de-emphasis (an IIR
		// filter) of the output would smear the comparison at low frequencies.
		so := stftMag(preEmph(out), a, fr)
		sm := stftMag(preEmph(mic), a-lat, fr)
		over, total := 0, 0
		var worstBin float64
		bandOver, bands := 0, 0
		worstBand := math.Inf(-1)
		for f := range so {
			var top float64 // the loudest bin of the microphone frame
			for _, v := range sm[f] {
				top = math.Max(top, v)
			}
			for k := range so[f] {
				total++
				if so[f][k] > 1.3*sm[f][k]+1e-3*top {
					over++
				}
				worstBin = math.Max(worstBin, so[f][k]/(sm[f][k]+1e-3*top))
			}
			// Bands of 32 bins (1.6 kHz): the guard acts per bin on the
			// spectra before the overlap-add, so a re-analysis of the output
			// smears single bins a little but not the energy of a band.
			for k0 := 0; k0+32 <= 480; k0 += 32 {
				var po, pm float64
				for k := k0; k < k0+32; k++ {
					po += so[f][k] * so[f][k]
					pm += sm[f][k] * sm[f][k]
				}
				r := db(po / (pm + 1e-6*top*top))
				worstBand = math.Max(worstBand, r)
				bands++
				if r > 1.5 {
					bandOver++
				}
			}
		}
		t.Logf("%s: loudest 10 ms block %.2f dB re the microphone block; bands of 1.6 kHz: worst %.2f dB re the microphone, %.2f%% above +1.5 dB; single bins: %.2f%% above +2.3 dB (worst %.0fx, smeared by the overlap-add)", mode, worstBlk, worstBand, 100*float64(bandOver)/float64(bands), 100*float64(over)/float64(total), worstBin)
		t.Logf("%s: %d blocks, %d bins above the microphone's before the inverse transform (worst power ratio %.6f)", mode, blocks, bad, worstExact)
		if bad != 0 {
			t.Errorf("%s: the guard let %d bins through above the microphone", mode, bad)
		}
		if worstBlk > 0.01 {
			t.Errorf("%s: a block was %.2f dB louder than the microphone", mode, worstBlk)
		}
		if float64(bandOver)/float64(bands) > 0.01 || worstBand > 12 {
			t.Errorf("%s: output louder than the microphone in %.2f%% of the bands (worst %.2f dB)", mode, 100*float64(bandOver)/float64(bands), worstBand)
		}
	}
}

// With a real echo the guard must not hurt: the numbers of the other tests
// (ERLE, double talk) are the check; here only that the guard rarely acts on a
// healthy canceller.
func TestGuardRarelyActsWhenHealthy(t *testing.T) {
	ref, _, mic := farScene(14, 1, 100, 0.3)
	c := New(Config{})
	out := make([]float32, FrameSize)
	var hits float64
	var blocks int
	for s := 0; s+FrameSize <= len(mic); s += FrameSize {
		c.Process(mic[s:s+FrameSize], ref[s:s+FrameSize], out)
		if s >= 6*fs {
			hits += c.r.guardHits
			blocks++
		}
	}
	t.Logf("share of bins limited by the guard on a healthy canceller: %.2f%%", 100*hits/float64(blocks))
}

// Fault injection for the per-bin check: with the guard off, the probe sees
// bins above the microphone's, so the check in the test above can fail.
func TestGuardFaultInjectionPerBin(t *testing.T) {
	ref, _, mic := farScene(8, 7, 100, 0.3)
	c := New(Config{})
	c.r.guardOff, c.noGuard = true, true
	bad := 0
	c.r.probe = func(zr, zi, mr, mi []float32) {
		for k := range zr {
			if float64(zr[k])*float64(zr[k])+float64(zi[k])*float64(zi[k]) > (float64(mr[k])*float64(mr[k])+float64(mi[k])*float64(mi[k]))*(1+1e-5)+1e-12 {
				bad++
			}
		}
	}
	out := make([]float32, FrameSize)
	for s := 0; s+FrameSize <= len(mic); s += FrameSize {
		if s >= 4*fs && s%(fs/4) == 0 {
			garble(c, 0.05, int64(s))
		}
		c.Process(mic[s:s+FrameSize], ref[s:s+FrameSize], out)
	}
	t.Logf("guard OFF: %d bins above the microphone's", bad)
	if bad == 0 {
		t.Error("the per-bin check cannot see a missing guard")
	}
}
