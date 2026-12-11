package rnnoise

// Copyright (c) 2018 Gregor Richards; 2017 Mozilla. The processing below is a
// port of denoise.c of RNNoise v0.1.1 (BSD-3-Clause, see
// THIRD_PARTY_LICENSES.txt).

import (
	"math"
	"sync"
)

const (
	// FrameSize is the number of samples of one RNNoise frame at 48 kHz (10 ms).
	FrameSize = 480

	windowSize = 2 * FrameSize
	freqSize   = FrameSize + 1

	pitchMinPeriod = 60
	pitchMaxPeriod = 768
	pitchFrameSize = 960
	pitchBufSize   = pitchMaxPeriod + pitchFrameSize

	cepsMem     = 8
	nbDeltaCeps = 6

	// highBand is the first bin that no band covers (eband5ms[21]*4, 20 kHz).
	// The C code leaves the gains of the bins from there on at zero.
	highBand = 400

	// pcmScale converts SquadVoice's +-1.0 samples to the 16-bit range the
	// network was trained on.
	pcmScale = 32768
	// maxInput limits the input magnitude (+-1.0 is full scale) so that
	// overdriven input cannot overflow the float arithmetic.
	maxInput = 8
)

// eband5ms are the band edges in units of 200 Hz (4 bins at 48 kHz).
var eband5ms = [numBands]int{0, 1, 2, 3, 4, 5, 6, 7, 8, 10, 12, 14, 16, 20, 24, 28, 34, 40, 48, 60, 78, 100}

// tables are the constants of check_init (CommonState) that do not depend on
// the stream.
type tables struct {
	halfWindow [FrameSize]float32
	dct        [numBands * numBands]float32
	frac       [highBand]float32 // position of bin b inside its band
	band       [highBand]uint8   // band whose upper edge follows bin b
}

var (
	tabOnce sync.Once
	tab     *tables
)

func loadTables() *tables {
	tabOnce.Do(func() {
		t := &tables{}
		for i := range t.halfWindow {
			s := math.Sin(.5 * math.Pi * (float64(i) + .5) / FrameSize)
			t.halfWindow[i] = float32(math.Sin(.5 * math.Pi * s * s))
		}
		for i := 0; i < numBands; i++ {
			for j := 0; j < numBands; j++ {
				v := math.Cos((float64(i) + .5) * float64(j) * math.Pi / numBands)
				if j == 0 {
					v *= math.Sqrt(.5)
				}
				t.dct[i*numBands+j] = float32(v)
			}
		}
		for i := 0; i < numBands-1; i++ {
			size := (eband5ms[i+1] - eband5ms[i]) << 2
			for j := 0; j < size; j++ {
				b := eband5ms[i]<<2 + j
				t.frac[b] = float32(j) / float32(size)
				t.band[b] = uint8(i)
			}
		}
		tab = t
	})
	return tab
}

// Denoiser is the state of one RNNoise stream (one microphone). It is not
// safe for concurrent use. Create it outside the audio callback; Process does
// not allocate.
type Denoiser struct {
	m *model
	t *tables
	f *fft

	analysisMem  [FrameSize]float32
	cepstralMem  [cepsMem][numBands]float32
	memID        int
	synthesisMem [FrameSize]float32
	pitchBuf     [pitchBufSize]float32
	lastGain     float32
	lastPeriod   int
	memHP        [2]float32
	lastG        [numBands]float32
	rnn          rnnState

	ps      pitchScratch
	pitchLP [pitchBufSize >> 1]float32

	// per-frame scratch
	x      [FrameSize]float32
	zr, zi [windowSize]float32
	xr, xi [freqSize]float32
	pr, pi [freqSize]float32
	feat   [inputSize]float32
}

// New returns a denoiser with fresh state. The first call also expands the
// embedded weights, which takes a fraction of a millisecond.
func New() *Denoiser {
	d := &Denoiser{m: loadModel(), t: loadTables(), f: newFFT(windowSize, []int{4, 4, 4, 3, 5})}
	return d
}

// Reset clears all audio and network state, as for a new stream.
func (d *Denoiser) Reset() {
	d.analysisMem = [FrameSize]float32{}
	d.cepstralMem = [cepsMem][numBands]float32{}
	d.memID = 0
	d.synthesisMem = [FrameSize]float32{}
	d.pitchBuf = [pitchBufSize]float32{}
	d.lastGain, d.lastPeriod = 0, 0
	d.memHP = [2]float32{}
	d.lastG = [numBands]float32{}
	d.rnn.reset()
}

// Process denoises one frame of FrameSize samples (full scale is +-1). out and
// in may be the same slice. The output lags the input by FrameSize samples
// (10 ms). It returns the voice probability of the frame (0 to 1). ok is
// false if the state turned out to be invalid (cannot happen with finite
// input unless memory is corrupted); the denoiser has then been reset and out
// holds the input unchanged.
func (d *Denoiser) Process(out, in []float32) (vad float32, ok bool) {
	in, out = in[:FrameSize], out[:FrameSize]
	var x [FrameSize]float32
	for i, v := range in {
		// NaN fails both comparisons and becomes 0.
		switch {
		case v > maxInput:
			v = maxInput
		case v < -maxInput:
			v = -maxInput
		case !(v == v):
			v = 0
		}
		x[i] = v * pcmScale
	}
	vad = d.processFrame(out, x[:])
	good := vad == vad && vad >= 0 && vad <= 1
	const inv = 1.0 / pcmScale
	for i := range out {
		v := out[i] * inv
		if !(v >= -maxInput*2 && v <= maxInput*2) { // also false for NaN
			good = false
			break
		}
		out[i] = v
	}
	if !good {
		d.Reset()
		for i := range out {
			out[i] = x[i] * inv
		}
		return 0, false
	}
	return vad, true
}

// processFrame is rnnoise_process_frame. in and out are in 16-bit scale.
func (d *Denoiser) processFrame(out, in []float32) float32 {
	var (
		ex, ep, exp, g [numBands]float32
		vad            float32
	)
	biquad(d.x[:], &d.memHP, in)
	silence := d.computeFeatures(&ex, &ep, &exp)

	if !silence {
		vad = d.m.compute(&d.rnn, &g, &d.feat)
		d.pitchFilter(&ex, &ep, &exp, &g)
		for i := range g {
			if a := .6 * d.lastG[i]; a > g[i] {
				g[i] = a
			}
			d.lastG[i] = g[i]
		}
		var gf [freqSize]float32
		d.interpBandGain(gf[:], &g)
		for i := 0; i < freqSize; i++ {
			d.xr[i] *= gf[i]
			d.xi[i] *= gf[i]
		}
	}
	d.frameSynthesis(out)
	return vad
}

// biquad is the 2nd order high-pass in front of the analysis (about 20 Hz).
func biquad(y []float32, mem *[2]float32, x []float32) {
	const (
		b0, b1 = -2.0, 1.0
	)
	a0, a1 := float64(float32(-1.99599)), float64(float32(0.99600))
	for i := range y {
		xi := x[i]
		yi := xi + mem[0]
		mem[0] = mem[1] + float32(b0*float64(xi)-a0*float64(yi))
		mem[1] = float32(b1*float64(xi) - a1*float64(yi))
		y[i] = yi
	}
}

func (d *Denoiser) applyWindow(x []float32) {
	hw := &d.t.halfWindow
	for i := 0; i < FrameSize; i++ {
		x[i] *= hw[i]
		x[windowSize-1-i] *= hw[i]
	}
}

// bandEnergy is compute_band_energy over the bins of X.
func (d *Denoiser) bandEnergy(e *[numBands]float32, re, im []float32) {
	var sum [numBands]float32
	for b := 0; b < highBand; b++ {
		tmp := re[b]*re[b] + im[b]*im[b]
		f := d.t.frac[b]
		i := d.t.band[b]
		sum[i] += (1 - f) * tmp
		sum[i+1] += f * tmp
	}
	sum[0] *= 2
	sum[numBands-1] *= 2
	*e = sum
}

// bandCorr is compute_band_corr.
func (d *Denoiser) bandCorr(e *[numBands]float32) {
	var sum [numBands]float32
	for b := 0; b < highBand; b++ {
		tmp := d.xr[b]*d.pr[b] + d.xi[b]*d.pi[b]
		f := d.t.frac[b]
		i := d.t.band[b]
		sum[i] += (1 - f) * tmp
		sum[i+1] += f * tmp
	}
	sum[0] *= 2
	sum[numBands-1] *= 2
	*e = sum
}

// interpBandGain is interp_band_gain: g must be zero-initialised.
func (d *Denoiser) interpBandGain(g []float32, band *[numBands]float32) {
	for b := 0; b < highBand; b++ {
		f := d.t.frac[b]
		i := d.t.band[b]
		g[b] = (1-f)*band[i] + f*band[i+1]
	}
}

// dct is dct() of denoise.c.
func (d *Denoiser) dct(out, in []float32) {
	const scale = 0.30151134457776363 // sqrt(2/22)
	for i := 0; i < numBands; i++ {
		var sum float32
		for j := 0; j < numBands; j++ {
			sum += in[j] * d.t.dct[j*numBands+i]
		}
		out[i] = float32(float64(sum) * scale)
	}
}

// computeFeatures is compute_frame_features with frame_analysis and the two
// forward transforms merged into one complex FFT (x in the real part, the
// pitch-delayed signal in the imaginary part). It reads d.x and fills d.xr,
// d.xi (spectrum of the frame), d.pr, d.pi (spectrum of the pitch-delayed
// signal), the band energies and d.feat. It returns true for near silence, in
// which case no features are computed.
func (d *Denoiser) computeFeatures(ex, ep, exp *[numBands]float32) bool {
	in := d.x[:]
	zr, zi := d.zr[:], d.zi[:]

	// frame_analysis: window over the previous and the current frame.
	copy(zr[:FrameSize], d.analysisMem[:])
	copy(zr[FrameSize:], in)
	copy(d.analysisMem[:], in)
	d.applyWindow(zr)

	// Pitch buffer: shift by one frame and append.
	copy(d.pitchBuf[:pitchBufSize-FrameSize], d.pitchBuf[FrameSize:])
	copy(d.pitchBuf[pitchBufSize-FrameSize:], in)
	pitchDownsample(d.pitchBuf[:], d.pitchLP[:], pitchBufSize)
	pitchIndex := d.ps.pitchSearch(d.pitchLP[pitchMaxPeriod>>1:], d.pitchLP[:], pitchFrameSize, pitchMaxPeriod-3*pitchMinPeriod)
	pitchIndex = pitchMaxPeriod - pitchIndex
	gain := d.ps.removeDoubling(d.pitchLP[:], pitchMaxPeriod, pitchMinPeriod, pitchFrameSize, &pitchIndex, d.lastPeriod, d.lastGain)
	d.lastPeriod = pitchIndex
	d.lastGain = gain
	copy(zi, d.pitchBuf[pitchBufSize-windowSize-pitchIndex:])
	d.applyWindow(zi)

	d.f.transform(zr, zi)
	// Split the two real spectra and apply the 1/960 scale of kiss_fft.
	const sc = .5 / windowSize
	for k := 0; k < freqSize; k++ {
		nk := (windowSize - k) % windowSize
		ar, ai, br, bi := zr[k], zi[k], zr[nk], zi[nk]
		d.xr[k] = (ar + br) * sc
		d.xi[k] = (ai - bi) * sc
		d.pr[k] = (ai + bi) * sc
		d.pi[k] = -(ar - br) * sc
	}

	d.bandEnergy(ex, d.xr[:], d.xi[:])
	d.bandEnergy(ep, d.pr[:], d.pi[:])
	d.bandCorr(exp)
	for i := range exp {
		exp[i] = exp[i] / float32(math.Sqrt(float64(.001+ex[i]*ep[i])))
	}
	var tmp [numBands]float32
	d.dct(tmp[:], exp[:])
	f := &d.feat
	for i := 0; i < nbDeltaCeps; i++ {
		f[numBands+2*nbDeltaCeps+i] = tmp[i]
	}
	f[numBands+2*nbDeltaCeps] -= 1.3
	f[numBands+2*nbDeltaCeps+1] -= 0.9
	f[numBands+3*nbDeltaCeps] = .01 * float32(pitchIndex-300)

	var ly [numBands]float32
	var e float32
	logMax, follow := float32(-2), float32(-2)
	for i := 0; i < numBands; i++ {
		ly[i] = float32(math.Log10(float64(1e-2 + ex[i])))
		ly[i] = max32(logMax-7, max32(follow-1.5, ly[i]))
		logMax = max32(logMax, ly[i])
		follow = max32(follow-1.5, ly[i])
		e += ex[i]
	}
	if e < 0.04 {
		// If there's no audio, avoid messing up the state.
		d.feat = [inputSize]float32{}
		return true
	}
	d.dct(f[:numBands], ly[:])
	f[0] -= 12
	f[1] -= 4
	ceps0 := &d.cepstralMem[d.memID]
	ceps1 := &d.cepstralMem[(d.memID+cepsMem-1)%cepsMem]
	ceps2 := &d.cepstralMem[(d.memID+cepsMem-2)%cepsMem]
	copy(ceps0[:], f[:numBands])
	d.memID++
	for i := 0; i < nbDeltaCeps; i++ {
		f[i] = ceps0[i] + ceps1[i] + ceps2[i]
		f[numBands+i] = ceps0[i] - ceps2[i]
		f[numBands+nbDeltaCeps+i] = ceps0[i] - 2*ceps1[i] + ceps2[i]
	}
	// Spectral variability features.
	if d.memID == cepsMem {
		d.memID = 0
	}
	var dist [cepsMem][cepsMem]float32
	for i := 0; i < cepsMem; i++ {
		for j := i + 1; j < cepsMem; j++ {
			var s float32
			for k := 0; k < numBands; k++ {
				t := d.cepstralMem[i][k] - d.cepstralMem[j][k]
				s += t * t
			}
			dist[i][j], dist[j][i] = s, s
		}
	}
	var specVar float32
	for i := 0; i < cepsMem; i++ {
		mind := float32(1e15)
		for j := 0; j < cepsMem; j++ {
			if j != i && dist[i][j] < mind {
				mind = dist[i][j]
			}
		}
		specVar += mind
	}
	f[numBands+3*nbDeltaCeps+1] = specVar/cepsMem - 2.1
	return false
}

// pitchFilter is pitch_filter: it adds the pitch-delayed spectrum to the
// bands where the delayed signal correlates and renormalises the energy.
func (d *Denoiser) pitchFilter(ex, ep, exp, g *[numBands]float32) {
	var r [numBands]float32
	for i := 0; i < numBands; i++ {
		if exp[i] > g[i] {
			r[i] = 1
		} else {
			e2, g2 := exp[i]*exp[i], g[i]*g[i]
			v := e2 * (1 - g2) / (.001 + g2*(1-e2))
			r[i] = float32(math.Sqrt(float64(min32(1, max32(0, v)))))
		}
		r[i] *= float32(math.Sqrt(float64(ex[i] / (1e-8 + ep[i]))))
	}
	var rf [freqSize]float32
	d.interpBandGain(rf[:], &r)
	for i := 0; i < freqSize; i++ {
		d.xr[i] += rf[i] * d.pr[i]
		d.xi[i] += rf[i] * d.pi[i]
	}
	var newE [numBands]float32
	d.bandEnergy(&newE, d.xr[:], d.xi[:])
	var norm [numBands]float32
	for i := range norm {
		norm[i] = float32(math.Sqrt(float64(ex[i] / (1e-8 + newE[i]))))
	}
	var normf [freqSize]float32
	d.interpBandGain(normf[:], &norm)
	for i := 0; i < freqSize; i++ {
		d.xr[i] *= normf[i]
		d.xi[i] *= normf[i]
	}
}

// frameSynthesis is frame_synthesis with inverse_transform: it transforms
// d.xr/d.xi back, windows and overlap-adds into out.
func (d *Denoiser) frameSynthesis(out []float32) {
	zr, zi := d.zr[:], d.zi[:]
	// The inverse DFT of a Hermitian spectrum is the real part of the forward
	// DFT of its conjugate.
	for k := 0; k < freqSize; k++ {
		zr[k], zi[k] = d.xr[k], -d.xi[k]
	}
	for k := freqSize; k < windowSize; k++ {
		zr[k], zi[k] = d.xr[windowSize-k], d.xi[windowSize-k]
	}
	d.f.transform(zr, zi)
	d.applyWindow(zr)
	for i := 0; i < FrameSize; i++ {
		out[i] = zr[i] + d.synthesisMem[i]
	}
	copy(d.synthesisMem[:], zr[FrameSize:windowSize])
}

func min32(a, b float32) float32 {
	if a < b {
		return a
	}
	return b
}
