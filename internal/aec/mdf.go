package aec

import "math"

// The linear echo canceller. It follows the structure of the Speex echo
// canceller (speexdsp, mdf.c, BSD-3-Clause, Copyright 2003-2008 Jean-Marc
// Valin, Xiph.Org Foundation), which is described in J.-M. Valin, "On
// Adjusting the Learning Rate in Frequency Domain Echo Cancellation With
// Double-Talk", IEEE Trans. ASLP 15(3), 2007: a multi-delay block frequency
// domain adaptive filter (MDF) with a foreground and a background filter, the
// foreground being replaced by the background only when that has proven
// better. The code below is written from the published description and shares
// no source with speexdsp. The learning rate rule differs from the paper, see
// adapt. See THIRD_PARTY_LICENSES.txt.

const (
	blockLen = 480 // samples per adaptation block (10 ms)
	fftLen   = 2 * blockLen
	nBins    = blockLen + 1
)

const (
	preemph    = 0.85
	noiseFloor = 2.0   // per-sample noise power (16 bit units squared) assumed by the normalization
	activeSxx  = 400.0 // per-sample reference power that counts as "active" (about -64 dBFS)
	stepGain   = 1.5   // scale of the normalized update; with the rate below 1 it is a block NLMS step of at most stepGain/2 times that rate
	lamUp      = 0.05  // how fast the residual echo estimate that drives the step rises per block
	lamDown    = 0.5   // and falls
	lamMin     = 2e-4
	dtMinERLE  = 8    // dB the filter must have reached before double-talk protection applies
	dtQLo      = 0.15 // echo estimate over microphone power at which the step is at its minimum
	dtQHi      = 0.6  // and at which it is at full
	dtMin      = 0.03
	startFloor = 0.25 // learning rate floor at the start (relative to the error), fading over startBlock blocks
	retryFloor = 0.1  // the same when a stuck filter is given another chance
	startBlock = 150  // active blocks of boosted learning after a reset
)

// dsp holds the FFT of the filter size and the scratch arrays for the
// "two real signals in one complex FFT" trick used everywhere in this package.
type dsp struct {
	f      *fft
	zr, zi []float32
}

func newDSP() *dsp {
	return &dsp{f: newFFT(fftLen, []int{4, 4, 4, 3, 5}), zr: make([]float32, fftLen), zi: make([]float32, fftLen)}
}

// fftReal2 computes the spectra (bins 0..blockLen) of the two real sequences
// a and b (each fftLen long) with one complex transform.
func (d *dsp) fftReal2(a, b []float32, ar, ai, br, bi []float32) {
	zr, zi := d.zr, d.zi
	copy(zr, a[:fftLen])
	copy(zi, b[:fftLen])
	d.f.transform(zr, zi)
	ar, ai, br, bi = ar[:nBins], ai[:nBins], br[:nBins], bi[:nBins]
	for i := 0; i < nBins; i++ {
		j := fftLen - i
		if j == fftLen {
			j = 0
		}
		ar[i] = (zr[i] + zr[j]) * 0.5
		ai[i] = (zi[i] - zi[j]) * 0.5
		br[i] = (zi[i] + zi[j]) * 0.5
		bi[i] = -(zr[i] - zr[j]) * 0.5
	}
	ai[0], ai[nBins-1], bi[0], bi[nBins-1] = 0, 0, 0, 0
}

// ifftReal2 is the inverse of fftReal2, scaled so that it returns the original
// sequences.
func (d *dsp) ifftReal2(ar, ai, br, bi []float32, a, b []float32) {
	zr, zi := d.zr, d.zi
	ar, ai, br, bi = ar[:nBins], ai[:nBins], br[:nBins], bi[:nBins]
	for i := 0; i < nBins; i++ {
		zr[i] = ar[i] - bi[i]
		zi[i] = ai[i] + br[i]
	}
	for i := nBins; i < fftLen; i++ {
		j := fftLen - i
		zr[i] = ar[j] + bi[j]
		zi[i] = br[j] - ai[j]
	}
	// Inverse transform through the swap trick, then scale.
	d.f.transform(zi, zr)
	const s = 1.0 / fftLen
	a, b = a[:fftLen], b[:fftLen]
	for i := 0; i < fftLen; i++ {
		a[i] = zr[i] * s
		b[i] = zi[i] * s
	}
}

type mdf struct {
	k  int // partitions
	d  *dsp
	nb int // blocks processed

	xin        [fftLen]float32 // last two blocks of the reference
	xr, xi     []float32       // spectra of the last k reference windows, k*nBins
	head       int
	wfr, wfi   []float32 // foreground filter
	wbr, wbi   []float32 // background filter
	power      []float32 // sum over partitions of |X|^2
	afr, afi   []float32 // accumulators
	abr, abi   []float32
	yfT, ybT   [fftLen]float32
	ef, eb     [blockLen]float32
	pad1, pad2 [fftLen]float32
	zero       [fftLen]float32
	er, ei     []float32 // spectrum of the background error
	yr, yi     []float32 // scratch
	power1     []float32 // per-bin step size
	gtr, gti   []float32 // scratch
	cp1, cp2   [fftLen]float32

	davg1, davg2, var1, var2   float64 // foreground/background decision statistics
	cstep                      int     // round robin position of the gradient constraint
	activeBlocks               int     // blocks with an active reference since the last reset
	sddSm, sffSm, syySm, sxxSm float64 // smoothed block energies (mic, output, echo estimate, reference)
	erleDB                     float64
	dtLevel                    float64
	dt                         bool
	nf                         float64 // noise floor of the output (minimum tracking)
	lam                        float64 // residual echo power relative to the echo estimate power (for the suppressor)
	lamStep                    float64 // the same, as followed for the learning rate
	erleHold                   float64 // best recent ERLE, decays slowly
	badBlocks                  int     // consecutive active blocks in which the output was louder than the microphone
	stall                      int     // consecutive active blocks without any cancellation
	floorAmp                   float64 // learning rate floor at the start of the start-up phase
	stallLimit                 int     // active blocks without cancellation before another attempt
	dtMul                      float64 // learning rate factor against near-end speech
	sffBlk                     float64
}

func newMDF(d *dsp, partitions int) *mdf {
	m := &mdf{k: partitions, d: d}
	kb := partitions * nBins
	m.xr, m.xi = make([]float32, kb), make([]float32, kb)
	m.wfr, m.wfi = make([]float32, kb), make([]float32, kb)
	m.wbr, m.wbi = make([]float32, kb), make([]float32, kb)
	mk := func() []float32 { return make([]float32, nBins) }
	m.power, m.afr, m.afi, m.abr, m.abi = mk(), mk(), mk(), mk(), mk()
	m.er, m.ei, m.yr, m.yi, m.gtr, m.gti, m.power1 = mk(), mk(), mk(), mk(), mk(), mk(), mk()
	m.reset()
	return m
}

// reset forgets everything (filters, statistics).
func (m *mdf) reset() {
	clear(m.xin[:])
	clear(m.xr)
	clear(m.xi)
	clear(m.power)
	m.head = 0
	m.sddSm, m.sffSm, m.syySm, m.sxxSm = 0, 0, 0, 0
	m.resetFilters()
}

// resetFilters clears the adaptive filters and what is learned about them
// (after an echo path jump).
func (m *mdf) resetFilters() {
	for _, w := range m.weights() {
		clear(w)
	}
	m.davg1, m.davg2, m.var1, m.var2 = 0, 0, 0, 0
	m.activeBlocks = 0
	m.erleDB = 0
	m.dtLevel = 0
	m.dt = false
	m.nf, m.lam, m.sffBlk = 1e30, 0, 0
	m.lamStep = 1
	m.erleHold = 0
	m.dtMul = 1
	m.badBlocks = 0
	m.stall = 0
	m.floorAmp = startFloor
	m.stallLimit = startBlock
}

func (m *mdf) weights() [][]float32 {
	return [][]float32{m.wfr, m.wfi, m.wbr, m.wbi}
}

// shiftFilters moves the impulse response by k blocks (k > 0: the echo now
// arrives k blocks earlier in the aligned reference). Weights that fall off
// either end are dropped, new ones are zero.
func (m *mdf) shiftFilters(k int) {
	if k == 0 {
		return
	}
	for _, w := range m.weights() {
		switch {
		case k >= m.k || -k >= m.k:
			clear(w)
		case k > 0:
			copy(w, w[k*nBins:])
			clear(w[(m.k-k)*nBins:])
		default:
			copy(w[-k*nBins:], w[:(m.k+k)*nBins])
			clear(w[:-k*nBins])
		}
	}
}

// pushRef appends one reference block: it updates the window, stores the
// spectrum and the power sum. It returns the block energy.
func (m *mdf) pushRef(x []float32) float64 {
	const N = blockLen
	K := m.k
	copy(m.xin[:N], m.xin[N:])
	copy(m.xin[N:], x[:N])
	var sxx float64
	for _, v := range x[:N] {
		sxx += float64(v) * float64(v)
	}
	m.d.fftReal2(m.xin[:], m.zero[:], m.er, m.ei, m.yr, m.yi) // er/ei used as scratch for X
	m.head = (m.head + K - 1) % K
	o := m.head * nBins
	xr, xi := m.xr[o:o+nBins], m.xi[o:o+nBins]
	for i := 0; i < nBins; i++ {
		xr[i], xi[i] = m.er[i], m.ei[i]
	}
	for i := 0; i < nBins; i++ { // exact sum: a running sum drifts after loud passages
		var p float32
		for k := 0; k < K; k++ {
			a, b := m.xr[k*nBins+i], m.xi[k*nBins+i]
			p += a*a + b*b
		}
		m.power[i] = p
	}
	return sxx
}

// block processes one block: d is the microphone block and x the aligned
// reference block, both already scaled to 16 bit units and pre-emphasized. It
// writes the echo-free block to out and the echo estimate that was removed to
// yout.
func (m *mdf) block(d, x, out, yout []float32) {
	const N = blockLen
	K := m.k
	m.nb++

	sxx := m.pushRef(x)

	// Filter outputs of both filters (one pass over the reference spectra).
	clear(m.afr)
	clear(m.afi)
	clear(m.abr)
	clear(m.abi)
	for k := 0; k < K; k++ {
		idx := (m.head + k) % K
		xo, wo := idx*nBins, k*nBins
		xr, xi := m.xr[xo:xo+nBins], m.xi[xo:xo+nBins]
		fr, fi := m.wfr[wo:wo+nBins], m.wfi[wo:wo+nBins]
		br, bi := m.wbr[wo:wo+nBins], m.wbi[wo:wo+nBins]
		afr, afi, abr, abi := m.afr[:nBins], m.afi[:nBins], m.abr[:nBins], m.abi[:nBins]
		for i := range xr {
			a, b := xr[i], xi[i]
			afr[i] += fr[i]*a - fi[i]*b
			afi[i] += fr[i]*b + fi[i]*a
			abr[i] += br[i]*a - bi[i]*b
			abi[i] += br[i]*b + bi[i]*a
		}
	}
	m.d.ifftReal2(m.afr, m.afi, m.abr, m.abi, m.yfT[:], m.ybT[:])

	// Errors and block energies.
	var sdd, sff, see, dbf, syy, sey float64
	for n := 0; n < N; n++ {
		yf, yb := m.yfT[N+n], m.ybT[N+n]
		ef := d[n] - yf
		eb := d[n] - yb
		m.ef[n], m.eb[n] = ef, eb
		dd := float64(d[n])
		sdd += dd * dd
		sff += float64(ef) * float64(ef)
		see += float64(eb) * float64(eb)
		df := float64(yb - yf)
		dbf += df * df
		syy += float64(yb) * float64(yb)
		sey += float64(eb) * float64(yb)
	}
	dbf += 10

	// Foreground / background decision: the background replaces the foreground
	// when its error is significantly smaller, and is reset to the foreground
	// when it is significantly larger.
	a := sff - see
	m.davg1 = 0.6*m.davg1 + 0.4*a
	m.davg2 = 0.85*m.davg2 + 0.15*a
	m.var1 = 0.36*m.var1 + 0.16*a*a
	m.var2 = 0.7225*m.var2 + 0.0225*a*a
	update := a*math.Abs(a) > sff*dbf ||
		m.davg1*math.Abs(m.davg1) > 3*m.var1 ||
		m.davg2*math.Abs(m.davg2) > m.var2
	resetBG := false
	if update {
		m.davg1, m.davg2, m.var1, m.var2 = 0, 0, 0, 0
		copy(m.wfr, m.wbr)
		copy(m.wfi, m.wbi)
		// Cross-fade from the old foreground output to the background output.
		for n := 0; n < N; n++ {
			w := float32(n+1) / N
			m.ef[n] = w*m.eb[n] + (1-w)*m.ef[n]
		}
	} else {
		resetBG = -a*math.Abs(a) > 4*see*dbf
	}
	var sffOut float64
	for n := 0; n < N; n++ {
		sffOut += float64(m.ef[n]) * float64(m.ef[n])
	}
	// Safety net: a foreground that makes the signal many times louder than the
	// microphone has diverged (near-end speech cannot cause this, an echo
	// estimate leaves it in place; a merely unconverged filter makes the error
	// at most a few dB louder).
	if !update && sffOut > 8*sdd+float64(N)*noiseFloor*4 {
		if see < sdd {
			copy(m.wfr, m.wbr)
			copy(m.wfi, m.wbi)
			copy(m.ef[:], m.eb[:])
			sffOut = see
		} else {
			clear(m.wfr)
			clear(m.wfi)
			copy(m.ef[:], d[:N])
			sffOut = sdd
		}
	}
	for n := 0; n < N; n++ {
		out[n] = m.ef[n]
		yout[n] = d[n] - m.ef[n]
	}
	if resetBG {
		copy(m.wbr, m.wfr)
		copy(m.wbi, m.wfi)
		m.davg1, m.davg2, m.var1, m.var2 = 0, 0, 0, 0
	}

	// Statistics.
	active := sxx > activeSxx*N
	if active {
		m.activeBlocks++
		m.sxxSm = 0.9*m.sxxSm + 0.1*sxx
		m.sddSm = 0.9*m.sddSm + 0.1*sdd
		m.sffSm = 0.9*m.sffSm + 0.1*sffOut
		m.syySm = 0.9*m.syySm + 0.1*syy
		// Residual echo relative to the echo estimate, noise floor removed. It
		// rises at a moderate rate (an echo path change must be followed, near-end
		// speech must not drag it up) and falls fast.
		inst := math.Max(m.sffSm-m.nf, 0) / (m.syySm + N)
		if inst > m.lamStep {
			m.lamStep += lamUp * (inst - m.lamStep)
		} else {
			m.lamStep += lamDown * (inst - m.lamStep)
		}
		m.lamStep = min(max(m.lamStep, lamMin), 2)
		if m.activeBlocks > 8 {
			m.erleDB = 10 * math.Log10((m.sddSm+N)/(m.sffSm+N))
			m.erleHold = math.Max(m.erleDB, m.erleHold-0.01)
		}
		// A filter that cancels nothing for a long time, with the reference
		// active, is stuck (a filter at zero cannot estimate its own residual
		// echo, see adapt): try the start-up learning rate again.
		if m.erleDB < 1 {
			m.stall++
		} else {
			m.stall = 0
			if m.erleDB > 3 {
				m.stallLimit = startBlock
			}
		}
		if m.stall >= m.stallLimit {
			// Back off: with no echo at all (headphones) this repeats forever,
			// and every attempt lets the filter learn chance correlations.
			m.stallLimit = min(2*m.stallLimit, 8*startBlock)
			m.stall = 0
			m.activeBlocks = 0
			m.floorAmp = retryFloor
			// Start again from the foreground filter, which is safe; a background
			// filter that has run off cannot be recognized as such by comparing it
			// with the foreground (see the reset test above).
			copy(m.wbr, m.wfr)
			copy(m.wbi, m.wfi)
		}
		// Watchdog: near-end speech cannot make the output louder than the
		// microphone (an echo estimate leaves it in place), so a filter that does
		// is wrong, and the double-talk protection below must not keep it so.
		if m.sffSm > 1.15*m.sddSm+N*noiseFloor*4 {
			m.badBlocks++
		} else {
			m.badBlocks = 0
		}
		if m.badBlocks >= 30 {
			m.resetFilters()
			return
		}
		// Near-end speech: the microphone holds clearly more than the filter's
		// echo estimate, although the filter has been working. (After an echo
		// path change the estimate still holds about as much as the microphone.)
		m.dtMul = 1
		if m.erleHold > dtMinERLE {
			q := m.syySm / (m.sddSm + N)
			m.dtMul = min(max((q-dtQLo)/(dtQHi-dtQLo), dtMin), 1)
		}
	}
	m.sffBlk = 0.6*m.sffBlk + 0.4*sffOut
	if m.sffBlk < m.nf {
		m.nf = m.sffBlk
	} else {
		m.nf *= 1.002
	}

	if active {
		m.adapt(sxx, see, syy, sey)
	}
	m.constrain()

	// Residual echo ratio and double-talk indicator. The residual is what the
	// output holds above its noise floor; it is only learned while the output is
	// not dominated by near-end speech.
	if active {
		expected := m.syySm*math.Max(m.lam, 0.003) + m.nf
		m.dtLevel = m.sffSm / expected
		m.dt = m.activeBlocks > 30 && m.dtLevel > 3
		if !m.dt {
			inst := math.Max(m.sffSm-m.nf, 0) / (m.syySm + N)
			m.lam += 0.1 * (math.Min(inst, 2) - m.lam)
		}
	} else {
		m.dt = false
	}
}

// adapt updates the background filter from the background error, with the
// learning rate of Valin (2007): per bin the estimated share of the error that
// is residual echo (the estimated leakage times the power of the echo
// estimate, over the power of the error), so that near-end speech, which makes
// the error much larger than the residual echo expected, slows the adaptation
// down without a double-talk detector. The expected residual is followed with
// lamStep.
//
// A filter that explains little of the microphone cannot estimate its own
// residual (the estimate is proportional to what it explains), so there is a
// floor on the rate during the first seconds of reference activity after a
// reset. The foreground filter keeps the output safe if the background adapts
// on near-end speech meanwhile.
func (m *mdf) adapt(sxx, see, syy, sey float64) {
	const N = blockLen
	K := m.k
	clear(m.pad1[:N])
	copy(m.pad1[N:], m.eb[:])
	clear(m.pad2[:N])
	copy(m.pad2[N:], m.ybT[N:])
	m.d.fftReal2(m.pad1[:], m.pad2[:], m.er, m.ei, m.yr, m.yi)
	rer := (1e-4*sxx + 3*m.lamStep*syy) / (see + 1)
	if c := sey * sey / (1 + see*syy); rer < c {
		rer = c
	}
	rer = math.Min(rer, 0.5)
	floor := float32(0)
	if m.activeBlocks < startBlock {
		floor = float32(m.floorAmp * (1 - float64(m.activeBlocks)/startBlock))
	}
	delta := float32(K*fftLen) * noiseFloor
	lam := float32(m.lamStep)
	for i := 0; i < nBins; i++ {
		e := m.er[i]*m.er[i] + m.ei[i]*m.ei[i] + 1
		r := lam * (m.yr[i]*m.yr[i] + m.yi[i]*m.yi[i])
		if r > 0.5*e {
			r = 0.5 * e
		}
		r = (0.7*r + 0.3*float32(rer)*e) * float32(m.dtMul)
		if f := floor * e; r < f {
			r = f
		}
		m.power1[i] = stepGain * r / (e * (m.power[i] + delta))
	}
	er, ei, p1 := m.er[:nBins], m.ei[:nBins], m.power1[:nBins]
	for k := 0; k < K; k++ {
		idx := (m.head + k) % K
		xo, wo := idx*nBins, k*nBins
		xr, xi := m.xr[xo:xo+nBins], m.xi[xo:xo+nBins]
		br, bi := m.wbr[wo:wo+nBins], m.wbi[wo:wo+nBins]
		for i := range xr {
			g := p1[i]
			a, b := xr[i], xi[i]
			br[i] += g * (a*er[i] + b*ei[i])
			bi[i] += g * (a*ei[i] - b*er[i])
		}
	}
}

// constrain keeps the background filter causal and of the right length: its
// impulse response is zero beyond one block. It handles two partitions per
// block, round robin (each partition every K/2 blocks), packed into one
// transform pair; without it the circular-convolution errors of the
// unconstrained update build up. Constraining more often was measured to be
// slower and no better.
func (m *mdf) constrain() {
	const N = blockLen
	K := m.k
	if K == 1 {
		m.d.ifftReal2(m.wbr, m.wbi, m.gtr, m.gti, m.cp1[:], m.cp2[:])
		clear(m.cp1[N:])
		m.d.fftReal2(m.cp1[:], m.zero[:], m.wbr[:nBins], m.wbi[:nBins], m.gtr, m.gti)
		return
	}
	p, q := m.cstep%K, (m.cstep+1)%K
	m.cstep += 2
	po, qo := p*nBins, q*nBins
	m.d.ifftReal2(m.wbr[po:], m.wbi[po:], m.wbr[qo:], m.wbi[qo:], m.cp1[:], m.cp2[:])
	clear(m.cp1[N:])
	clear(m.cp2[N:])
	m.d.fftReal2(m.cp1[:], m.cp2[:], m.wbr[po:po+nBins], m.wbi[po:po+nBins], m.wbr[qo:qo+nBins], m.wbi[qo:qo+nBins])
}
