package aec

import "math"

// The residual echo suppressor and output guard. The suppressor is a frequency domain gain (Wiener-like) that
// attenuates what the linear filter left behind. It uses the echo estimate
// removed by the linear stage and a measured residual-to-estimate ratio to
// predict the residual echo power per bin, as speexdsp's preprocessor does
// with the echo state, then compares it with the power of the linear output:
// bins where the output is explained by residual echo are attenuated, bins
// where it clearly holds more (near-end speech) are left alone.
//
// It works on 50 % overlapped sqrt-Hann windows, which delays its output by
// one block (10 ms).
//
// The same stage holds the output guard, which always runs (also when the
// suppression is off): the canceller may only take energy out of the
// microphone signal, never add some. Whatever the filters did, in every bin of
// every block the magnitude of the output spectrum is limited to that of the
// microphone's (phase untouched). The canceller adds a time domain limit on
// top: the energy of an output block may not exceed that of its microphone
// block (see Canceller.Process). So a filter that does not match
// the echo path (headphones, a wrong delay, a diverged filter) can at worst
// pass the microphone through; it cannot put a filtered copy of the reference
// (what the PC plays) into the voice that is sent.

const (
	resFloorDB     = -35.0 // deepest attenuation of any bin
	resFloorFarDB  = -30.0 // further attenuation of everything while the far end is active and the near end is not
	resOver        = 1.6   // over-estimation factor of the residual echo power (linear model)
	resOverLeak    = 4.0   // over-estimation of the learned leak while the near end is silent
	resOverNear    = 1.2   // and while it speaks
	nearMargin     = 5.0   // the output may hold this many times the modelled residual before it counts as near-end speech
	nearHoldBlocks = 25    // blocks the far-end-only attenuation stays off after near-end speech
	farLo          = 0.2   // near-end share below which the far-end-only attenuation is complete
	farHi          = 0.5   // and above which it is off
	bandW          = 8     // bins per band of the leak model (400 Hz)
	nBands         = blockLen / bandW
	// A band of the reference counts as active above this power (16 bit units,
	// windowed transform of one block: about -76 dBFS per sample).
	bandActivePow  = fftLen * 0.5 * 25
	pxHold         = 0.90  // per block decay of the reference power hold (the echo tail)
	pxHoldSlow     = 0.985 // the same while the delay is unknown or the filter has not converged
	leakUp         = 0.003 // per block rise of the learned leak while near-end speech is present
	leakFollow     = 0.03  // per block rate at which the leak follows the output while the near end is silent
	leakFollowFast = 0.25  // the same during the first second of a call or after a device change
	leakDown       = 0.1
	farHangBlocks  = 12 // blocks the far end counts as active after the reference fell silent
	farAttack      = 0.6
	farRelease     = 0.5
	// A burst in the reference (a drum hit, a plosive) is not cancelled well by
	// a linear filter when the loudspeaker or its case distorts it: the output
	// then holds far more than the leak model predicts for a few blocks, which
	// looks like near-end speech. A near-end talker does not start at the very
	// moment the reference jumps, so for onsetHoldBlocks after a jump of
	// onsetRatio (power) the near end cannot be newly declared (one that is
	// already declared stays), and its share is not counted.
	onsetRatio      = 8.0
	onsetHoldBlocks = 10
	// The linear filter leaves an echo it has not learned yet (a sound it has
	// not seen: the first notes of a chord, a hat after sustained tones) in the
	// output, which the leak model cannot explain either. Such a residual is
	// still correlated with the reference, bin by bin, over the last few
	// blocks; a talker is not (cohAlpha: the averaging, cohMax: the squared
	// coherence above which a bin's excess is taken for echo).
	cohAlpha = 0.25
	cohMax   = 0.35
	nearOn   = 0.30 // smoothed share of the output that the leak model cannot explain: near end active
	nearOff  = 0.15
)

// The residual echo model. The linear filter leaves a residual that is not
// small when the echo is not linear (a loudspeaker driven into saturation, a
// rattling case) or when the filter has not converged. Its size is learned per
// band as a ratio to the reference power (held over the echo tail), with an
// asymmetric tracker: down fast, up slowly. Near-end speech is rare in
// the ratio's lows, so the tracker settles at the residual echo, only slightly
// above it, whatever the near end does. Bins where the output holds clearly more
// than the model predicts keep their gain (near-end speech); the others are
// attenuated down to a deeper floor while the far end is active and the near
// end is not.

type res struct {
	d          *dsp
	win        [fftLen]float32
	ePrev      [blockLen]float32
	yPrev      [blockLen]float32
	tail       [blockLen]float32
	pe, py, gs []float32 // smoothed output power, echo estimate power, gain
	gt         []float32
	ea, eb     [fftLen]float32
	ma, mz     [fftLen]float32 // windowed microphone, and zeros
	dPrev      [blockLen]float32
	mr, mi     []float32
	guardOff   bool                           // tests only: fault injection
	probe      func(zr, zi, mr, mi []float32) // tests only: sees every guarded block
	guardHits  float64                        // fraction of bins the guard limited in the last block
	er, ei     []float32
	yr, yi     []float32
	zr, zi     []float32
	tmp1, tmp2 [fftLen]float32
	floor      float32
	lastGain   float64 // mean gain of the last block (for tests / stats)

	// Leak model.
	xPrev     [blockLen]float32
	xa        [fftLen]float32
	xr, xi    []float32
	pxc       []float32 // reference power per bin of this block
	farHang   int
	nearHold  int
	pxb, pxs  []float32       // reference power per bin, held over the tail, and smoothed over frequency
	pxl       [nBands]float32 // band mean of pxs
	leak      [nBands]float32 // residual-to-reference power ratio per band
	leakOK    [nBands]bool
	onsetHold int
	sxr, sxi  []float32 // smoothed cross spectrum of the linear output and the reference
	see, sxx  []float32 // and their smoothed powers
	nearShare float64   // smoothed share of the output the model cannot explain
	farActive bool      // the reference holds something (with the tail)
	off       bool      // no leak model (Config.NoSuppressor)
	nearEnd   bool      // the output holds near-end speech while the far end is active
	ff        float32   // the broadband far-end-only factor
	refPowDB  float64
}

func newRes(d *dsp) *res {
	r := &res{d: d}
	for n := range r.win {
		r.win[n] = float32(math.Sin(math.Pi * (float64(n) + 0.5) / fftLen))
	}
	mk := func() []float32 { return make([]float32, nBins) }
	r.pe, r.py, r.gs, r.gt = mk(), mk(), mk(), mk()
	r.er, r.ei, r.yr, r.yi, r.zr, r.zi = mk(), mk(), mk(), mk(), mk(), mk()
	r.mr, r.mi, r.xr, r.xi = mk(), mk(), mk(), mk()
	r.pxb, r.pxs, r.pxc = mk(), mk(), mk()
	r.sxr, r.sxi, r.see, r.sxx = mk(), mk(), mk(), mk()
	r.floor = float32(math.Pow(10, resFloorDB/20))
	r.reset()
	return r
}

func (r *res) reset() {
	clear(r.ePrev[:])
	clear(r.yPrev[:])
	clear(r.dPrev[:])
	clear(r.tail[:])
	clear(r.pe)
	clear(r.py)
	for i := range r.gs {
		r.gs[i] = 1
	}
	r.lastGain = 1
	clear(r.xPrev[:])
	clear(r.pxl[:])
	clear(r.pxb)
	clear(r.pxs)
	clear(r.leak[:])
	clear(r.sxr)
	clear(r.sxi)
	clear(r.see)
	clear(r.sxx)
	r.onsetHold = 0
	for b := range r.leakOK {
		r.leakOK[b] = false
	}
	r.nearShare, r.farActive, r.nearEnd, r.farHang, r.nearHold = 0, false, false, 0, 0
	r.ff = 1
}

// block takes one block of the linear output e, the echo estimate y that was
// removed from it, the aligned reference block x (all pre-emphasized, in 16 bit
// units), and the expected residual-to-estimate power ratio lam (0 means no
// far-end activity: pass through). It returns one block, delayed by one block.
// d is the microphone block that e was made from (the guard's limit). slow says
// that the delay or the filter is not settled yet: the reference power is held
// longer and the leak model learns faster. evidence says that there is an echo
// at all (the filter or the envelope of the microphone follows the reference's);
// without it the leak model does nothing, so that a user on headphones, with
// the cancellation forced on, loses nothing.
func (r *res) block(e, y, x []float32, lam float64, d []float32, slow, evidence bool, out []float32) {
	const N = blockLen
	for n := 0; n < N; n++ {
		r.ea[n] = r.ePrev[n] * r.win[n]
		r.ea[N+n] = e[n] * r.win[N+n]
		r.eb[n] = r.yPrev[n] * r.win[n]
		r.eb[N+n] = y[n] * r.win[N+n]
		r.xa[n] = r.xPrev[n] * r.win[n]
		r.xa[N+n] = x[n] * r.win[N+n]
	}
	for n := 0; n < N; n++ {
		r.ma[n] = r.dPrev[n] * r.win[n]
		r.ma[N+n] = d[n] * r.win[N+n]
	}
	copy(r.ePrev[:], e[:N])
	copy(r.yPrev[:], y[:N])
	copy(r.dPrev[:], d[:N])
	copy(r.xPrev[:], x[:N])
	r.d.fftReal2(r.ea[:], r.eb[:], r.er, r.ei, r.yr, r.yi)
	r.d.fftReal2(r.ma[:], r.xa[:], r.mr, r.mi, r.xr, r.xi)

	const ae, ay = 0.5, 0.5
	eps := float32(fftLen) * 0.5
	l := float32(lam * resOver)
	for i := 0; i < nBins; i++ {
		pe := r.er[i]*r.er[i] + r.ei[i]*r.ei[i]
		py := r.yr[i]*r.yr[i] + r.yi[i]*r.yi[i]
		r.pe[i] += ae * (pe - r.pe[i])
		r.py[i] += ay * (py - r.py[i])
		const ac = cohAlpha
		r.sxr[i] += ac * (r.er[i]*r.xr[i] + r.ei[i]*r.xi[i] - r.sxr[i])
		r.sxi[i] += ac * (r.ei[i]*r.xr[i] - r.er[i]*r.xi[i] - r.sxi[i])
		r.see[i] += ac * (pe - r.see[i])
		r.sxx[i] += ac * (r.xr[i]*r.xr[i] + r.xi[i]*r.xi[i] - r.sxx[i])
	}

	// Leak model: reference power per band, held over the echo tail, and the
	// ratio of the output power to it.
	hold := float32(pxHold)
	if slow {
		hold = pxHoldSlow
	}
	follow := float32(leakFollow)
	if slow {
		follow = leakFollowFast
	}
	var pxTot float64
	active := 0
	var sumNow, sumHeld float64
	for i := 0; i < nBins; i++ {
		px := r.xr[i]*r.xr[i] + r.xi[i]*r.xi[i]
		r.pxc[i] = px
		sumNow += float64(px)
		h := hold * r.pxb[i]
		sumHeld += float64(h)
		if px < h {
			px = h
		}
		r.pxb[i] = px
	}
	if sumNow > bandActivePow*nBins && sumNow > onsetRatio*sumHeld {
		r.onsetHold = onsetHoldBlocks
	} else if r.onsetHold > 0 {
		r.onsetHold--
	}
	for i := 0; i < nBins; i++ {
		lo, hi := max(i-2, 0), min(i+2, nBins-1)
		var s float32
		for k := lo; k <= hi; k++ {
			s += r.pxb[k]
		}
		r.pxs[i] = s / float32(hi-lo+1)
	}
	for b := 0; b < nBands; b++ {
		var px, pe, pc float32
		hi := (b + 1) * bandW
		if b == nBands-1 {
			hi = nBins
		}
		for i := b * bandW; i < hi; i++ {
			px += r.pxs[i]
			pc += r.pxc[i]
			pe += r.pe[i]
		}
		px /= float32(hi - b*bandW)
		pe /= float32(hi - b*bandW)
		pc /= float32(hi - b*bandW)
		r.pxl[b] = px
		pxTot += float64(px)
		if pc > bandActivePow {
			active++
		}
		if evidence && px > bandActivePow && pc > bandActivePow/4 {
			q := pe / (px + eps)
			switch {
			case !r.leakOK[b]:
				r.leak[b], r.leakOK[b] = q, true
			case !r.nearEnd && slow:
				r.leak[b] += follow * (q - r.leak[b])
			case !r.nearEnd && q <= r.leak[b]:
				r.leak[b] += leakDown * (q - r.leak[b])
			case !r.nearEnd:
				// The output is the residual echo. A rise is limited: near-end
				// speech that has not been recognized yet must not pull it up.
				r.leak[b] += follow * (min(q, 2*r.leak[b]) - r.leak[b])
			case q > r.leak[b]:
				// Near-end speech is probably in it: only a slow rise.
				r.leak[b] += leakUp * (q - r.leak[b])
			default:
				r.leak[b] += leakDown * (q - r.leak[b])
			}
			if r.leak[b] > 16 {
				r.leak[b] = 16
			}
		}
	}
	if active >= 3 {
		r.farHang = farHangBlocks
	} else if r.farHang > 0 {
		r.farHang--
	}
	r.farActive = r.farHang > 0 && evidence && !r.off
	r.refPowDB = 10 * math.Log10(pxTot/nBands/(fftLen*0.5)+1e-9)

	// Near end: how much of the output the model of the residual echo cannot
	// explain (4 times its power is allowed, the model is a minimum tracker).
	var excess, tot float64
	if r.farActive {
		for i := 0; i < nBins; i++ {
			b := min(i/bandW, nBands-1)
			if r.pxl[b] <= bandActivePow {
				continue
			}
			m := nearMargin * math.Max(float64(r.leak[b]*r.pxs[i]), float64(l*r.py[i]))
			tot += float64(r.pe[i]) + float64(eps)
			coh := float64(r.sxr[i]*r.sxr[i]+r.sxi[i]*r.sxi[i]) / (float64(r.see[i])*float64(r.sxx[i]) + 1e-9)
			if ex := float64(r.pe[i]) - m; ex > 0 && coh < cohMax {
				excess += ex
			}
		}
	}
	share := 0.0
	if tot > 0 {
		share = excess / tot
	}
	if r.onsetHold > 0 && !r.nearEnd {
		share = 0
	}
	r.nearShare += 0.5 * (share - r.nearShare)
	if r.nearShare > farHi {
		r.nearHold = nearHoldBlocks
	} else if r.nearHold > 0 {
		r.nearHold--
	}
	switch {
	case !r.farActive:
		r.nearEnd = false
	case r.nearShare > nearOn:
		r.nearEnd = true
	case r.nearShare < nearOff:
		r.nearEnd = false
	}
	fl2 := r.floor * r.floor
	// While the far end is active and the near end clearly is not, everything
	// that is left of the echo is attenuated by a further broadband factor.
	ft := float32(1)
	over := float32(resOverLeak)
	if r.farActive {
		x := (r.nearShare - farLo) / (farHi - farLo)
		x = math.Max(0, math.Min(1, x))
		if r.nearHold > 0 {
			x = 1
		}
		over = float32(resOverLeak*(1-x) + resOverNear*x)
		ft = float32(math.Pow(10, (1-x)*resFloorFarDB/20))
	}
	if ft < r.ff {
		r.ff += farAttack * (ft - r.ff)
	} else {
		r.ff += farRelease * (ft - r.ff)
	}

	var gsum float64
	for i := 0; i < nBins; i++ {
		g := float32(1)
		b := min(i/bandW, nBands-1)
		var m float32 // modelled residual echo power of the bin
		if l > 0 {
			m = l * r.py[i]
		}
		if r.farActive && r.pxl[b] > bandActivePow {
			if lk := over * r.leak[b] * r.pxs[i]; lk > m {
				m = lk
			}
		}
		if m > 0 {
			g2 := 1 - m/(r.pe[i]+eps)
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
	r.gt[0] = r.gs[0] * r.ff
	r.gt[nBins-1] = r.gs[nBins-1] * r.ff
	for i := 1; i < nBins-1; i++ {
		r.gt[i] = (0.25*r.gs[i-1] + 0.5*r.gs[i] + 0.25*r.gs[i+1]) * r.ff
		gsum += float64(r.gt[i])
	}
	r.lastGain = gsum / (nBins - 2)
	limited := 0
	for i := 0; i < nBins; i++ {
		zr, zi := r.er[i]*r.gt[i], r.ei[i]*r.gt[i]
		// Output guard: never louder than the microphone in this bin.
		if pz, pm := zr*zr+zi*zi, r.mr[i]*r.mr[i]+r.mi[i]*r.mi[i]; pz > pm && !r.guardOff {
			g := float32(math.Sqrt(float64(pm / pz)))
			zr, zi = zr*g, zi*g
			limited++
		}
		r.zr[i], r.zi[i] = zr, zi
	}
	r.guardHits = float64(limited) / nBins
	if r.probe != nil {
		r.probe(r.zr, r.zi, r.mr, r.mi)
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
