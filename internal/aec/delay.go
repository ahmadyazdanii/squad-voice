package aec

import "math"

// Delay estimation between the reference and the microphone.
//
// Both signals are decimated to 8 kHz. Every 0.24 s, GCC-PHAT (generalized
// cross-correlation with phase transform, Knapp & Carter 1976) is computed
// over the last 1.5 s, in the band 250-3400 Hz, for lags of 0 to 500 ms with
// two FFTs of 16384 points (about 1 ms of CPU, in the Process call that runs it). The peak, refined by parabolic
// interpolation, is the delay in 48 kHz samples. A tracker turns the stream of
// estimates into a model "delay = a + slope * time" (the slope is the clock
// drift between the capture and the render device) and detects jumps.

const (
	decim      = 6
	firLen     = 49
	ring8Len   = 1 << 15
	gccSeg     = 12000 // microphone samples (8 kHz) per estimate: 1.5 s
	gccMaxLag  = 4000  // 500 ms
	gccFFT     = 16384
	gccBinLo   = 512  // 250 Hz
	gccBinHi   = 6963 // 3400 Hz
	gccMinConf = 5.0
)

var firTaps = func() [firLen]float32 {
	var t [firLen]float32
	const fc = 3500.0 / 48000.0
	var sum float64
	var v [firLen]float64
	for i := range v {
		x := float64(i - firLen/2)
		s := 2 * fc
		if x != 0 {
			s = math.Sin(2*math.Pi*fc*x) / (math.Pi * x)
		}
		w := 0.5 + 0.5*math.Cos(math.Pi*x/float64(firLen/2+1))
		v[i] = s * w
		sum += v[i]
	}
	for i := range t {
		t[i] = float32(v[i] / sum)
	}
	return t
}()

// decimator low-pass filters and decimates by 6 into a ring buffer.
type decimator struct {
	hist  [2 * firLen]float32
	pos   int
	phase int
	ring  [ring8Len]float32
	n     int // decimated samples written
}

func (d *decimator) reset() {
	*d = decimator{}
}

func (d *decimator) push(in []float32) {
	for _, v := range in {
		d.hist[d.pos] = v
		d.hist[d.pos+firLen] = v
		d.pos++
		if d.pos == firLen {
			d.pos = 0
		}
		d.phase++
		if d.phase == decim {
			d.phase = 0
			w := d.hist[d.pos : d.pos+firLen]
			var s float32
			for i, t := range firTaps {
				s += t * w[i]
			}
			d.ring[d.n&(ring8Len-1)] = s
			d.n++
		}
	}
}

// copyWindow makes d hold what src holds for decimated samples from..src.n,
// at the same ring positions (all the estimator reads).
func (d *decimator) copyWindow(src *decimator, from int) {
	d.n = src.n
	if from < 0 {
		from = 0
	}
	if src.n-from > ring8Len {
		from = src.n - ring8Len
	}
	a, b := from&(ring8Len-1), src.n&(ring8Len-1)
	if src.n == from {
		return
	}
	if a < b {
		copy(d.ring[a:b], src.ring[a:b])
		return
	}
	copy(d.ring[a:], src.ring[a:])
	copy(d.ring[:b], src.ring[:b])
}

type estimator struct {
	f      *fft
	re, im []float32
	sr, si []float32
}

func newEstimator() *estimator {
	return &estimator{
		f:  newFFT(gccFFT, []int{4, 4, 4, 4, 4, 4, 4}),
		re: make([]float32, gccFFT), im: make([]float32, gccFFT),
		sr: make([]float32, gccFFT), si: make([]float32, gccFFT),
	}
}

// estimate returns the delay of the microphone behind the reference in
// 48 kHz samples, a confidence (peak over rms of the correlation) and the
// 48 kHz time of the middle of the analysed segment. ok is false if there is
// not enough signal or the peak is not distinct.
func (e *estimator) estimate(mic, ref *decimator, maxLag int) (delay, conf, tMid float64, ok bool) {
	seg := gccSeg
	if mic.n < seg+gccMaxLag {
		// Early in a call (or after a reset): what there is. The reference
		// before the start of the stream is silence, so a delay longer than the
		// time elapsed cannot be found yet, and the confidence threshold decides
		// whether what is found is distinct.
		seg = min(mic.n, gccSeg)
		if seg < 2400 {
			return 0, 0, 0, false
		}
	}
	if maxLag > gccMaxLag {
		maxLag = gccMaxLag
	}
	t0 := mic.n - seg // first microphone sample of the segment
	clear(e.re)
	clear(e.im)
	var em, er float64
	for u := 0; u < seg+gccMaxLag; u++ {
		ti := t0 - gccMaxLag + u // time index in decimated samples
		if ti < 0 {
			continue
		}
		r := ref.ring[ti&(ring8Len-1)]
		e.im[u] = r
		er += float64(r) * float64(r)
		if u >= gccMaxLag {
			m := mic.ring[ti&(ring8Len-1)]
			e.re[u] = m
			em += float64(m) * float64(m)
		}
	}
	// Both signals must hold something (at least -70 dBFS rms on average).
	if em/float64(seg) < 1e-7 || er/float64(seg+gccMaxLag) < 1e-7 {
		return 0, 0, 0, false
	}
	e.f.transform(e.re, e.im)
	// Split the packed spectra and form the PHAT-weighted cross spectrum
	// conj(R) M / |R M| for the band.
	clear(e.sr)
	clear(e.si)
	var mag float64
	for i := gccBinLo; i <= gccBinHi; i++ {
		j := gccFFT - i
		mr := 0.5 * (e.re[i] + e.re[j])
		mi := 0.5 * (e.im[i] - e.im[j])
		rr := 0.5 * (e.im[i] + e.im[j])
		ri := -0.5 * (e.re[i] - e.re[j])
		// conj(R) * M
		cr := rr*mr + ri*mi
		ci := rr*mi - ri*mr
		e.sr[i], e.si[i] = cr, ci
		mag += math.Hypot(float64(cr), float64(ci))
	}
	mag /= float64(gccBinHi - gccBinLo + 1)
	eps := float32(0.02*mag + 1e-30)
	for i := gccBinLo; i <= gccBinHi; i++ {
		a := float32(math.Hypot(float64(e.sr[i]), float64(e.si[i]))) + eps
		e.sr[i] /= a
		e.si[i] /= a
		j := gccFFT - i
		e.sr[j], e.si[j] = e.sr[i], -e.si[i]
	}
	// Inverse transform (swap trick); the result is real.
	e.f.transform(e.si, e.sr)
	c := e.sr // real part of the inverse is in sr after the swap
	best, bk := float32(-1), 0
	for k := 0; k <= maxLag; k++ {
		v := c[k]
		if v > best {
			best, bk = v, k
		}
	}
	// Peak over rms of the rest.
	lo, hi := bk-6, bk+6
	var rest float64
	cnt := 0
	for k := 0; k <= maxLag; k++ {
		if k >= lo && k <= hi {
			continue
		}
		rest += float64(c[k]) * float64(c[k])
		cnt++
	}
	if cnt == 0 || rest <= 0 {
		return 0, 0, 0, false
	}
	conf = float64(best) / math.Sqrt(rest/float64(cnt))
	frac := 0.0
	if bk > 0 && bk < gccFFT-1 {
		y0, y1, y2 := float64(c[bk-1]), float64(c[bk]), float64(c[bk+1])
		if den := y0 - 2*y1 + y2; den < 0 {
			frac = 0.5 * (y0 - y2) / den
			if frac > 0.5 {
				frac = 0.5
			} else if frac < -0.5 {
				frac = -0.5
			}
		}
	}
	delay = decim * (float64(bk) + frac)
	tMid = decim * (float64(t0) + float64(seg)/2)
	return delay, conf, tMid, conf >= gccMinConf
}

// tracker turns delay estimates into a drift model.
type tracker struct {
	t, d     [64]float64
	n        int
	slope    float64 // samples of delay per sample of time
	a        float64 // intercept at time 0
	valid    bool
	haveCand bool
	candT    float64
	candD    float64
}

const (
	jumpTol   = 144.0 // 3 ms: larger deviations are jumps, once confirmed
	agreeTol  = 48.0  // 1 ms: two estimates that agree
	maxSlope  = 400e-6
	minFitPts = 6
	minFitSec = 2 * 48000.0
)

func (t *tracker) reset() { *t = tracker{} }

func (t *tracker) predict(at float64) float64 { return t.a + t.slope*at }

// add folds in an estimate (time tm, delay d in 48 kHz samples) and reports
// whether it was taken as a jump to a new delay.
func (t *tracker) add(tm, d float64) (jump bool) {
	if !t.valid {
		if t.haveCand && math.Abs(d-(t.candD+t.slope*(tm-t.candT))) <= agreeTol {
			t.valid = true
			t.n = 0
			t.push(t.candT, t.candD)
			t.push(tm, d)
			t.refit()
			t.haveCand = false
			return true
		}
		t.haveCand, t.candT, t.candD = true, tm, d
		return false
	}
	if math.Abs(d-t.predict(tm)) <= jumpTol {
		t.haveCand = false
		t.push(tm, d)
		t.refit()
		return false
	}
	if t.haveCand && math.Abs(d-(t.candD+t.slope*(tm-t.candT))) <= agreeTol {
		// A new delay: the old drift belonged to the old devices.
		t.slope = 0
		t.n = 0
		t.push(t.candT, t.candD)
		t.push(tm, d)
		t.refit()
		t.haveCand = false
		return true
	}
	t.haveCand, t.candT, t.candD = true, tm, d
	return false
}

func (t *tracker) push(tm, d float64) {
	if t.n == len(t.t) {
		copy(t.t[:], t.t[1:])
		copy(t.d[:], t.d[1:])
		t.n--
	}
	t.t[t.n], t.d[t.n] = tm, d
	t.n++
}

// refit fits the line to the stored points. The slope is only updated with
// enough points over a long enough span; before that the previous slope holds
// and only the intercept follows.
func (t *tracker) refit() {
	n := t.n
	if n == 0 {
		return
	}
	span := t.t[n-1] - t.t[0]
	if n >= minFitPts && span >= minFitSec {
		var st, sd float64
		for i := 0; i < n; i++ {
			st += t.t[i]
			sd += t.d[i]
		}
		mt, md := st/float64(n), sd/float64(n)
		var num, den float64
		for i := 0; i < n; i++ {
			num += (t.t[i] - mt) * (t.d[i] - md)
			den += (t.t[i] - mt) * (t.t[i] - mt)
		}
		s := num / den
		if s > maxSlope {
			s = maxSlope
		} else if s < -maxSlope {
			s = -maxSlope
		}
		// Blend, so one noisy fit does not swing the resampling rate.
		if t.slope == 0 && n == minFitPts {
			t.slope = s
		} else {
			t.slope += 0.3 * (s - t.slope)
		}
		t.a = md - t.slope*mt
		return
	}
	var sa float64
	for i := 0; i < n; i++ {
		sa += t.d[i] - t.slope*t.t[i]
	}
	t.a = sa / float64(n)
}
