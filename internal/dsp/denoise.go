package dsp

import "math"

// Noise suppressor geometry: a 480-sample (10 ms) sqrt-Hann window, hop 240
// (5 ms, so a 960-sample frame is exactly four hops), zero-padded to a
// 512-point FFT. Algorithmic delay is window-hop = 240 samples = 5 ms.
const (
	NSHop  = 240
	nsWin  = 480
	nsFFT  = 512
	nsBins = nsFFT/2 + 1

	nsSubWindows = 6  // minimum statistics memory: 6 * 50 hops = 1.5 s
	nsSubHops    = 50 // 250 ms
	// The minimum of a smoothed periodogram underestimates the mean noise power.
	nsBias = 2.0
	// Smoothed periodogram coefficient (time constant ~25 ms at 5 ms hops).
	nsAlphaPSD = 0.8
	// Decision-directed a priori SNR weight.
	nsAlphaDD = 0.9
)

// NoiseSuppressor is a spectral Wiener-style suppressor with a minimum
// statistics noise floor. Not safe for concurrent use.
type NoiseSuppressor struct {
	minGain float32
	fft     *fft
	win     [nsWin]float32

	in  [nsWin]float32 // last 480 input samples
	acc [nsWin]float32 // overlap-add accumulator
	re  [nsFFT]float32
	im  [nsFFT]float32

	psd     [nsBins]float32
	curMin  [nsBins]float32
	baseMin [nsBins]float32
	subMin  [nsSubWindows][nsBins]float32
	subPos  int
	subCnt  int
	hops    int

	gain  [nsBins]float32 // smoothed gain per bin (previous hop)
	prevA [nsBins]float32 // previous clean power estimate
	g     [nsBins]float32
}

// NewNoiseSuppressor returns a suppressor limited to 12 dB attenuation.
func NewNoiseSuppressor() *NoiseSuppressor {
	n := &NoiseSuppressor{fft: newFFT(nsFFT)}
	for i := range n.win {
		n.win[i] = float32(math.Sqrt(0.5 * (1 - math.Cos(2*math.Pi*float64(i)/nsWin))))
	}
	n.SetMaxAttenuationDB(12)
	n.Reset()
	return n
}

func (n *NoiseSuppressor) SetMaxAttenuationDB(db float64) {
	n.minGain = float32(math.Pow(10, -db/20))
}

// Reset forgets the noise estimate and clears all audio state.
func (n *NoiseSuppressor) Reset() {
	n.in = [nsWin]float32{}
	n.acc = [nsWin]float32{}
	n.hops, n.subPos, n.subCnt = 0, 0, 0
	inf := float32(math.Inf(1))
	for k := range n.psd {
		n.psd[k] = 0
		n.curMin[k] = inf
		n.baseMin[k] = inf
		n.gain[k] = 1
		n.prevA[k] = 0
		for j := range n.subMin {
			n.subMin[j][k] = inf
		}
	}
}

// Process suppresses noise in x in place. len(x) must be a multiple of NSHop.
// The output is delayed by NSHop samples relative to the input.
func (n *NoiseSuppressor) Process(x []float32) {
	if len(x)%NSHop != 0 {
		panic("dsp: NoiseSuppressor.Process needs a multiple of 240 samples")
	}
	for off := 0; off < len(x); off += NSHop {
		n.hop(x[off : off+NSHop])
	}
}

func (n *NoiseSuppressor) hop(x []float32) {
	copy(n.in[:nsWin-NSHop], n.in[NSHop:])
	copy(n.in[nsWin-NSHop:], x)

	re, im := n.re[:], n.im[:]
	for i := 0; i < nsWin; i++ {
		re[i] = n.in[i] * n.win[i]
	}
	for i := nsWin; i < nsFFT; i++ {
		re[i] = 0
	}
	clear(im)
	n.fft.transform(re, im, false)

	n.updateNoiseAndGains()

	// Apply the real, symmetric gain to both halves of the spectrum.
	for k := 0; k < nsBins; k++ {
		g := n.g[k]
		re[k] *= g
		im[k] *= g
		if k > 0 && k < nsFFT/2 {
			re[nsFFT-k] *= g
			im[nsFFT-k] *= g
		}
	}
	n.fft.transform(re, im, true)

	const scale = 1.0 / nsFFT
	for i := 0; i < nsWin; i++ {
		n.acc[i] += re[i] * scale * n.win[i]
	}
	copy(x, n.acc[:NSHop])
	copy(n.acc[:nsWin-NSHop], n.acc[NSHop:])
	clear(n.acc[nsWin-NSHop:])
}

func (n *NoiseSuppressor) updateNoiseAndGains() {
	re, im := n.re[:], n.im[:]
	first := n.hops == 0
	n.hops++

	for k := 0; k < nsBins; k++ {
		p := re[k]*re[k] + im[k]*im[k]
		if first {
			n.psd[k] = p
		} else {
			n.psd[k] += (1 - nsAlphaPSD) * (p - n.psd[k])
		}
		if n.psd[k] < n.curMin[k] {
			n.curMin[k] = n.psd[k]
		}
	}

	n.subCnt++
	if n.subCnt >= nsSubHops {
		n.subCnt = 0
		n.subMin[n.subPos] = n.curMin
		n.subPos = (n.subPos + 1) % nsSubWindows
		for k := 0; k < nsBins; k++ {
			m := n.subMin[0][k]
			for j := 1; j < nsSubWindows; j++ {
				if n.subMin[j][k] < m {
					m = n.subMin[j][k]
				}
			}
			n.baseMin[k] = m
			n.curMin[k] = n.psd[k]
		}
	}

	const tiny = 1e-9
	minG := n.minGain
	for k := 0; k < nsBins; k++ {
		p := re[k]*re[k] + im[k]*im[k]
		m := n.curMin[k]
		if n.baseMin[k] < m {
			m = n.baseMin[k]
		}
		noise := m*nsBias + tiny
		gamma := p / noise
		post := gamma - 1
		if post < 0 {
			post = 0
		}
		xi := nsAlphaDD*n.prevA[k]/noise + (1-nsAlphaDD)*post
		g := xi / (1 + xi)
		if g < minG {
			g = minG
		}
		// Open fast on speech onsets, close slowly to avoid chatter.
		if g > n.gain[k] {
			n.gain[k] += 0.7 * (g - n.gain[k])
		} else {
			n.gain[k] += 0.25 * (g - n.gain[k])
		}
		n.prevA[k] = n.gain[k] * n.gain[k] * p
	}

	// Smooth across frequency to reduce isolated bins ("musical" peaks).
	g := n.g[:]
	gs := n.gain[:]
	g[0] = gs[0]
	g[nsBins-1] = gs[nsBins-1]
	for k := 1; k < nsBins-1; k++ {
		g[k] = 0.25*gs[k-1] + 0.5*gs[k] + 0.25*gs[k+1]
	}
}
