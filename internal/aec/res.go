package aec

import "math"

// The residual echo suppressor: a frequency domain gain (Wiener-like) that
// attenuates what the linear filter left behind. It uses the echo estimate
// removed by the linear stage and a measured residual-to-estimate ratio to
// predict the residual echo power per bin, as speexdsp's preprocessor does
// with the echo state, then compares it with the power of the linear output:
// bins where the output is explained by residual echo are attenuated, bins
// where it clearly holds more (near-end speech) are left alone.
//
// It works on 50 % overlapped sqrt-Hann windows, which delays its output by
// one block (10 ms).

const (
	resFloorDB = -35.0 // deepest attenuation of any bin
	resOver    = 1.6   // over-estimation factor of the residual echo power
)

type res struct {
	d          *dsp
	win        [fftLen]float32
	ePrev      [blockLen]float32
	yPrev      [blockLen]float32
	tail       [blockLen]float32
	pe, py, gs []float32 // smoothed output power, echo estimate power, gain
	gt         []float32
	ea, eb     [fftLen]float32
	er, ei     []float32
	yr, yi     []float32
	zr, zi     []float32
	tmp1, tmp2 [fftLen]float32
	floor      float32
	lastGain   float64 // mean gain of the last block (for tests / stats)
}

func newRes(d *dsp) *res {
	r := &res{d: d}
	for n := range r.win {
		r.win[n] = float32(math.Sin(math.Pi * (float64(n) + 0.5) / fftLen))
	}
	mk := func() []float32 { return make([]float32, nBins) }
	r.pe, r.py, r.gs, r.gt = mk(), mk(), mk(), mk()
	r.er, r.ei, r.yr, r.yi, r.zr, r.zi = mk(), mk(), mk(), mk(), mk(), mk()
	r.floor = float32(math.Pow(10, resFloorDB/20))
	r.reset()
	return r
}

func (r *res) reset() {
	clear(r.ePrev[:])
	clear(r.yPrev[:])
	clear(r.tail[:])
	clear(r.pe)
	clear(r.py)
	for i := range r.gs {
		r.gs[i] = 1
	}
	r.lastGain = 1
}

// block takes one block of the linear output e and the echo estimate y that
// was removed from it, and the expected residual-to-estimate power ratio lam
// (0 means no far-end activity: pass through). It returns one block, delayed
// by one block.
func (r *res) block(e, y []float32, lam float64, out []float32) {
	const N = blockLen
	for n := 0; n < N; n++ {
		r.ea[n] = r.ePrev[n] * r.win[n]
		r.ea[N+n] = e[n] * r.win[N+n]
		r.eb[n] = r.yPrev[n] * r.win[n]
		r.eb[N+n] = y[n] * r.win[N+n]
	}
	copy(r.ePrev[:], e[:N])
	copy(r.yPrev[:], y[:N])
	r.d.fftReal2(r.ea[:], r.eb[:], r.er, r.ei, r.yr, r.yi)

	const ae, ay = 0.5, 0.5
	eps := float32(fftLen) * 0.5
	l := float32(lam * resOver)
	fl2 := r.floor * r.floor
	var gsum float64
	for i := 0; i < nBins; i++ {
		pe := r.er[i]*r.er[i] + r.ei[i]*r.ei[i]
		py := r.yr[i]*r.yr[i] + r.yi[i]*r.yi[i]
		r.pe[i] += ae * (pe - r.pe[i])
		r.py[i] += ay * (py - r.py[i])
		g := float32(1)
		if l > 0 {
			g2 := 1 - l*r.py[i]/(r.pe[i]+eps)
			if g2 < fl2 {
				g2 = fl2
			}
			g = float32(math.Sqrt(float64(g2)))
		}
		// Fast attack, slower release.
		if g < r.gs[i] {
			r.gs[i] += 0.8 * (g - r.gs[i])
		} else {
			r.gs[i] += 0.25 * (g - r.gs[i])
		}
	}
	// Smooth over frequency; keeps the gain filter short, which limits
	// time-aliasing and musical noise.
	r.gt[0] = r.gs[0]
	r.gt[nBins-1] = r.gs[nBins-1]
	for i := 1; i < nBins-1; i++ {
		r.gt[i] = 0.25*r.gs[i-1] + 0.5*r.gs[i] + 0.25*r.gs[i+1]
		gsum += float64(r.gt[i])
	}
	r.lastGain = gsum / (nBins - 2)
	for i := 0; i < nBins; i++ {
		r.zr[i] = r.er[i] * r.gt[i]
		r.zi[i] = r.ei[i] * r.gt[i]
	}
	// Second real signal of the packed inverse transform is unused: zeros.
	clear(r.yr)
	clear(r.yi)
	r.d.ifftReal2(r.zr, r.zi, r.yr, r.yi, r.tmp1[:], r.tmp2[:])
	for n := 0; n < N; n++ {
		out[n] = r.tail[n] + r.tmp1[n]*r.win[n]
		r.tail[n] = r.tmp1[N+n] * r.win[N+n]
	}
}
