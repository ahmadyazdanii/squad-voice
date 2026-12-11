package rnnoise

// A literal, unoptimised transcription of denoise.c, rnn.c, pitch.c and
// celt_lpc.c of RNNoise v0.1.1 (float build), written separately from the
// optimised port: raw int8 weights with the scale applied after the sum, a
// naive DFT, index arithmetic as in the C source. The tests compare the port
// against it frame by frame.

import (
	"math"
	"testing"
)

const (
	rFrame = 480
	rWin   = 960
	rFreq  = 481
	rBands = 22
	rFeat  = 42
)

var rEband = [22]int{0, 1, 2, 3, 4, 5, 6, 7, 8, 10, 12, 14, 16, 20, 24, 28, 34, 40, 48, 60, 78, 100}

type rDense struct {
	bias, w    []int8
	nin, nout  int
	activation int // 0 tanh 1 sigmoid 2 relu
}

type rGRU struct {
	bias, w, rec []int8
	nin, n       int
	activation   int
}

type rModel struct {
	inputDense, vadOut, denoiseOut rDense
	vad, noise, denoise            rGRU
}

// rawWeights slices weightsBin in the order of rnn_data.c.
func rawModel() *rModel {
	off := 0
	take := func(n int) []int8 {
		s := make([]int8, n)
		for i := range s {
			s[i] = int8(weightsBin[off+i])
		}
		off += n
		return s
	}
	m := &rModel{}
	w := take(1008)
	b := take(24)
	m.inputDense = rDense{bias: b, w: w, nin: 42, nout: 24, activation: 0}
	gru := func(wn, rn, bn, nin, n int) rGRU {
		w := take(wn)
		r := take(rn)
		b := take(bn)
		return rGRU{bias: b, w: w, rec: r, nin: nin, n: n, activation: 2}
	}
	m.vad = gru(1728, 1728, 72, 24, 24)
	m.noise = gru(12960, 6912, 144, 90, 48)
	m.denoise = gru(32832, 27648, 288, 114, 96)
	w = take(2112)
	b = take(22)
	m.denoiseOut = rDense{bias: b, w: w, nin: 96, nout: 22, activation: 1}
	w = take(24)
	b = take(1)
	m.vadOut = rDense{bias: b, w: w, nin: 24, nout: 1, activation: 1}
	if off != len(weightsBin) {
		panic("weights size")
	}
	return m
}

const wScale = float32(1.0 / 256)

func rTansig(x float32) float32 {
	var sign float32 = 1
	if !(x < 8) {
		return 1
	}
	if !(x > -8) {
		return -1
	}
	if x != x {
		return 0
	}
	if x < 0 {
		x = -x
		sign = -1
	}
	i := int(math.Floor(float64(.5*1 + 25*x)))
	x -= .04 * float32(i)
	y := tansigTable[i]
	dy := 1 - y*y
	y = y + x*dy*(1-y*x)
	return sign * y
}

func rSigmoid(x float32) float32 { return float32(.5 + .5*float64(rTansig(float32(.5*float64(x))))) }

func rRelu(x float32) float32 {
	if x < 0 {
		return 0
	}
	return x
}

func rComputeDense(l *rDense, out, in []float32) {
	N, M := l.nout, l.nin
	stride := N
	for i := 0; i < N; i++ {
		sum := float32(l.bias[i])
		for j := 0; j < M; j++ {
			sum += float32(l.w[j*stride+i]) * in[j]
		}
		out[i] = wScale * sum
	}
	for i := 0; i < N; i++ {
		switch l.activation {
		case 1:
			out[i] = rSigmoid(out[i])
		case 0:
			out[i] = rTansig(out[i])
		default:
			out[i] = rRelu(out[i])
		}
	}
}

func rComputeGRU(g *rGRU, state, input []float32) {
	N, M := g.n, g.nin
	stride := 3 * N
	z := make([]float32, N)
	r := make([]float32, N)
	h := make([]float32, N)
	for i := 0; i < N; i++ {
		sum := float32(g.bias[i])
		for j := 0; j < M; j++ {
			sum += float32(g.w[j*stride+i]) * input[j]
		}
		for j := 0; j < N; j++ {
			sum += float32(g.rec[j*stride+i]) * state[j]
		}
		z[i] = rSigmoid(wScale * sum)
	}
	for i := 0; i < N; i++ {
		sum := float32(g.bias[N+i])
		for j := 0; j < M; j++ {
			sum += float32(g.w[N+j*stride+i]) * input[j]
		}
		for j := 0; j < N; j++ {
			sum += float32(g.rec[N+j*stride+i]) * state[j]
		}
		r[i] = rSigmoid(wScale * sum)
	}
	for i := 0; i < N; i++ {
		sum := float32(g.bias[2*N+i])
		for j := 0; j < M; j++ {
			sum += float32(g.w[2*N+j*stride+i]) * input[j]
		}
		for j := 0; j < N; j++ {
			sum += float32(g.rec[2*N+j*stride+i]) * state[j] * r[j]
		}
		sum = rRelu(wScale * sum) // ACTIVATION_RELU for all three GRUs
		h[i] = z[i]*state[i] + (1-z[i])*sum
	}
	copy(state, h)
}

type refState struct {
	m            *rModel
	analysisMem  [rFrame]float32
	cepstralMem  [8][rBands]float32
	memid        int
	synthesisMem [rFrame]float32
	pitchBuf     [1728]float32
	lastGain     float32
	lastPeriod   int
	memHP        [2]float32
	lastg        [rBands]float32
	vadState     [24]float32
	noiseState   [48]float32
	denoiseState [96]float32
	halfWindow   [rFrame]float64
	dct          [rBands * rBands]float64

	// observations for the comparison
	features [rFeat]float32
	g        [rBands]float32
}

func newRef() *refState {
	s := &refState{m: rawModel()}
	for i := 0; i < rFrame; i++ {
		s.halfWindow[i] = math.Sin(.5 * math.Pi * math.Sin(.5*math.Pi*(float64(i)+.5)/rFrame) * math.Sin(.5*math.Pi*(float64(i)+.5)/rFrame))
	}
	for i := 0; i < rBands; i++ {
		for j := 0; j < rBands; j++ {
			s.dct[i*rBands+j] = math.Cos((float64(i) + .5) * float64(j) * math.Pi / rBands)
			if j == 0 {
				s.dct[i*rBands+j] *= math.Sqrt(.5)
			}
		}
	}
	return s
}

type cpx struct{ r, i float32 }

func (s *refState) dctf(out, in []float32) {
	for i := 0; i < rBands; i++ {
		var sum float32
		for j := 0; j < rBands; j++ {
			sum += in[j] * float32(s.dct[j*rBands+i])
		}
		out[i] = float32(float64(sum) * math.Sqrt(2./22))
	}
}

// naive forward DFT with the 1/nfft scale of kiss_fft, all 960 outputs.
func rFFT(in []cpx) []cpx {
	out := make([]cpx, rWin)
	for k := 0; k < rWin; k++ {
		var sr, si float64
		for n := 0; n < rWin; n++ {
			a := -2 * math.Pi * float64((k*n)%rWin) / rWin
			c, sn := math.Cos(a), math.Sin(a)
			sr += float64(in[n].r)*c - float64(in[n].i)*sn
			si += float64(in[n].r)*sn + float64(in[n].i)*c
		}
		out[k] = cpx{float32(sr / rWin), float32(si / rWin)}
	}
	return out
}

func (s *refState) forward(in []float32) []cpx {
	x := make([]cpx, rWin)
	for i := range x {
		x[i].r = in[i]
	}
	y := rFFT(x)
	return y[:rFreq]
}

func (s *refState) inverse(in []cpx) []float32 {
	x := make([]cpx, rWin)
	i := 0
	for ; i < rFreq; i++ {
		x[i] = in[i]
	}
	for ; i < rWin; i++ {
		x[i].r = x[rWin-i].r
		x[i].i = -x[rWin-i].i
	}
	y := rFFT(x)
	out := make([]float32, rWin)
	out[0] = rWin * y[0].r
	for i := 1; i < rWin; i++ {
		out[i] = rWin * y[rWin-i].r
	}
	return out
}

func (s *refState) applyWindow(x []float32) {
	for i := 0; i < rFrame; i++ {
		x[i] *= float32(s.halfWindow[i])
		x[rWin-1-i] *= float32(s.halfWindow[i])
	}
}

func rBandEnergy(X []cpx) [rBands]float32 {
	var sum [rBands]float32
	for i := 0; i < rBands-1; i++ {
		band := (rEband[i+1] - rEband[i]) << 2
		for j := 0; j < band; j++ {
			frac := float32(j) / float32(band)
			tmp := X[(rEband[i]<<2)+j].r * X[(rEband[i]<<2)+j].r
			tmp += X[(rEband[i]<<2)+j].i * X[(rEband[i]<<2)+j].i
			sum[i] += (1 - frac) * tmp
			sum[i+1] += frac * tmp
		}
	}
	sum[0] *= 2
	sum[rBands-1] *= 2
	return sum
}

func rBandCorr(X, P []cpx) [rBands]float32 {
	var sum [rBands]float32
	for i := 0; i < rBands-1; i++ {
		band := (rEband[i+1] - rEband[i]) << 2
		for j := 0; j < band; j++ {
			frac := float32(j) / float32(band)
			tmp := X[(rEband[i]<<2)+j].r * P[(rEband[i]<<2)+j].r
			tmp += X[(rEband[i]<<2)+j].i * P[(rEband[i]<<2)+j].i
			sum[i] += (1 - frac) * tmp
			sum[i+1] += frac * tmp
		}
	}
	sum[0] *= 2
	sum[rBands-1] *= 2
	return sum
}

func rInterp(bandE [rBands]float32) []float32 {
	g := make([]float32, rFreq)
	for i := 0; i < rBands-1; i++ {
		band := (rEband[i+1] - rEband[i]) << 2
		for j := 0; j < band; j++ {
			frac := float32(j) / float32(band)
			g[(rEband[i]<<2)+j] = (1-frac)*bandE[i] + frac*bandE[i+1]
		}
	}
	return g
}

// ---- pitch.c / celt_lpc.c, float build, plain loops ----

func rXcorr(x, y, xcorr []float32, length, maxPitch int) {
	for i := 0; i < maxPitch; i++ {
		var sum float32
		for j := 0; j < length; j++ {
			sum += x[j] * y[i+j]
		}
		xcorr[i] = sum
	}
}

func rFindBest(xcorr, y []float32, length, maxPitch int) (best [2]int) {
	var Syy float32 = 1
	var bestNum [2]float32
	var bestDen [2]float32
	bestNum[0], bestNum[1] = -1, -1
	best[0], best[1] = 0, 1
	for j := 0; j < length; j++ {
		Syy += y[j] * y[j]
	}
	for i := 0; i < maxPitch; i++ {
		if xcorr[i] > 0 {
			xcorr16 := xcorr[i]
			xcorr16 *= 1e-12
			num := xcorr16 * xcorr16
			if num*bestDen[1] > bestNum[1]*Syy {
				if num*bestDen[0] > bestNum[0]*Syy {
					bestNum[1] = bestNum[0]
					bestDen[1] = bestDen[0]
					best[1] = best[0]
					bestNum[0] = num
					bestDen[0] = Syy
					best[0] = i
				} else {
					bestNum[1] = num
					bestDen[1] = Syy
					best[1] = i
				}
			}
		}
		Syy += y[i+length]*y[i+length] - y[i]*y[i]
		if Syy < 1 {
			Syy = 1
		}
	}
	return
}

func rLPC(ac []float32, p int) []float32 {
	lpc := make([]float32, p)
	var errv = ac[0]
	if ac[0] != 0 {
		for i := 0; i < p; i++ {
			var rr float32
			for j := 0; j < i; j++ {
				rr += lpc[j] * ac[i-j]
			}
			rr += ac[i+1]
			r := -rr / errv
			lpc[i] = r
			for j := 0; j < (i+1)>>1; j++ {
				t1, t2 := lpc[j], lpc[i-1-j]
				lpc[j] = t1 + r*t2
				lpc[i-1-j] = t2 + r*t1
			}
			errv = errv - r*r*errv
			if errv < .001*ac[0] {
				break
			}
		}
	}
	return lpc
}

func rAutocorr(x []float32, lag, n int) []float32 {
	ac := make([]float32, lag+1)
	fastN := n - lag
	rXcorr(x, x, ac, fastN, lag+1)
	for k := 0; k <= lag; k++ {
		var d float32
		for i := k + fastN; i < n; i++ {
			d += x[i] * x[i-k]
		}
		ac[k] += d
	}
	return ac
}

func rPitchDownsample(x []float32, length int) []float32 {
	xlp := make([]float32, length>>1)
	for i := 1; i < length>>1; i++ {
		xlp[i] = .5 * (.5*(x[2*i-1]+x[2*i+1]) + x[2*i])
	}
	xlp[0] = .5 * (.5*x[1] + x[0])
	ac := rAutocorr(xlp, 4, length>>1)
	ac[0] *= 1.0001
	for i := 1; i <= 4; i++ {
		ac[i] -= ac[i] * (.008 * float32(i)) * (.008 * float32(i))
	}
	lpc := rLPC(ac, 4)
	var tmp float32 = 1
	for i := 0; i < 4; i++ {
		tmp = .9 * tmp
		lpc[i] = lpc[i] * tmp
	}
	c1 := float32(.8)
	var lpc2 [5]float32
	lpc2[0] = lpc[0] + .8
	lpc2[1] = lpc[1] + c1*lpc[0]
	lpc2[2] = lpc[2] + c1*lpc[1]
	lpc2[3] = lpc[3] + c1*lpc[2]
	lpc2[4] = c1 * lpc[3]
	var mem [5]float32
	for i := 0; i < length>>1; i++ {
		sum := xlp[i]
		sum += lpc2[0] * mem[0]
		sum += lpc2[1] * mem[1]
		sum += lpc2[2] * mem[2]
		sum += lpc2[3] * mem[3]
		sum += lpc2[4] * mem[4]
		mem[4], mem[3], mem[2], mem[1], mem[0] = mem[3], mem[2], mem[1], mem[0], xlp[i]
		xlp[i] = sum
	}
	return xlp
}

// xlp is pitch_buf+384 (a slice), y is pitch_buf.
func rPitchSearch(xlp, y []float32, length, maxPitch int) int {
	lag := length + maxPitch
	xlp4 := make([]float32, length>>2)
	ylp4 := make([]float32, lag>>2)
	xcorr := make([]float32, maxPitch>>1)
	for j := 0; j < length>>2; j++ {
		xlp4[j] = xlp[2*j]
	}
	for j := 0; j < lag>>2; j++ {
		ylp4[j] = y[2*j]
	}
	rXcorr(xlp4, ylp4, xcorr, length>>2, maxPitch>>2)
	best := rFindBest(xcorr, ylp4, length>>2, maxPitch>>2)
	abs := func(a int) int {
		if a < 0 {
			return -a
		}
		return a
	}
	for i := 0; i < maxPitch>>1; i++ {
		xcorr[i] = 0
		if abs(i-2*best[0]) > 2 && abs(i-2*best[1]) > 2 {
			continue
		}
		var sum float32
		for j := 0; j < length>>1; j++ {
			sum += xlp[j] * y[i+j]
		}
		if sum < -1 {
			sum = -1
		}
		xcorr[i] = sum
	}
	best = rFindBest(xcorr, y, length>>1, maxPitch>>1)
	offset := 0
	if best[0] > 0 && best[0] < (maxPitch>>1)-1 {
		a, b, c := xcorr[best[0]-1], xcorr[best[0]], xcorr[best[0]+1]
		if c-a > .7*(b-a) {
			offset = 1
		} else if a-c > .7*(b-c) {
			offset = -1
		}
	}
	return 2*best[0] - offset
}

func rPitchGain(xy, xx, yy float32) float32 {
	return xy / float32(math.Sqrt(float64(1+xx*yy)))
}

func rRemoveDoubling(x0 []float32, maxperiod, minperiod, N int, T0_ *int, prevPeriod int, prevGain float32) float32 {
	minperiod0 := minperiod
	maxperiod /= 2
	minperiod /= 2
	*T0_ /= 2
	prevPeriod /= 2
	N /= 2
	at := func(i int) float32 { return x0[maxperiod+i] } // x[i] after x += maxperiod
	if *T0_ >= maxperiod {
		*T0_ = maxperiod - 1
	}
	T := *T0_
	T0 := T
	yyLookup := make([]float32, maxperiod+1)
	var xx, xy float32
	for i := 0; i < N; i++ {
		xx += at(i) * at(i)
		xy += at(i) * at(i-T0)
	}
	yyLookup[0] = xx
	yy := xx
	for i := 1; i <= maxperiod; i++ {
		yy = yy + at(-i)*at(-i) - at(N-i)*at(N-i)
		if yy > 0 {
			yyLookup[i] = yy
		}
	}
	yy = yyLookup[T0]
	bestXY := xy
	bestYY := yy
	g := rPitchGain(xy, xx, yy)
	g0 := g
	secondCheck := [16]int{0, 0, 3, 2, 3, 2, 5, 2, 3, 2, 3, 2, 5, 2, 3, 2}
	abs := func(a int) int {
		if a < 0 {
			return -a
		}
		return a
	}
	for k := 2; k <= 15; k++ {
		T1 := (2*T0 + k) / (2 * k)
		if T1 < minperiod {
			break
		}
		var T1b int
		if k == 2 {
			if T1+T0 > maxperiod {
				T1b = T0
			} else {
				T1b = T0 + T1
			}
		} else {
			T1b = (2*secondCheck[k]*T0 + k) / (2 * k)
		}
		var xy1, xy2 float32
		for i := 0; i < N; i++ {
			xy1 += at(i) * at(i-T1)
			xy2 += at(i) * at(i-T1b)
		}
		xy = .5 * (xy1 + xy2)
		yy = .5 * (yyLookup[T1] + yyLookup[T1b])
		g1 := rPitchGain(xy, xx, yy)
		var cont float32
		if abs(T1-prevPeriod) <= 1 {
			cont = prevGain
		} else if abs(T1-prevPeriod) <= 2 && 5*k*k < T0 {
			cont = .5 * prevGain
		}
		mx := func(a, b float32) float32 {
			if a > b {
				return a
			}
			return b
		}
		thresh := mx(.3, .7*g0-cont)
		if T1 < 3*minperiod {
			thresh = mx(.4, .85*g0-cont)
		} else if T1 < 2*minperiod {
			thresh = mx(.5, .9*g0-cont)
		}
		if g1 > thresh {
			bestXY = xy
			bestYY = yy
			T = T1
			g = g1
		}
	}
	if bestXY < 0 {
		bestXY = 0
	}
	var pg float32
	if bestYY <= bestXY {
		pg = 1
	} else {
		pg = bestXY / (bestYY + 1)
	}
	var xc [3]float32
	for k := 0; k < 3; k++ {
		for i := 0; i < N; i++ {
			xc[k] += at(i) * at(i-(T+k-1))
		}
	}
	offset := 0
	if xc[2]-xc[0] > .7*(xc[1]-xc[0]) {
		offset = 1
	} else if xc[0]-xc[2] > .7*(xc[1]-xc[2]) {
		offset = -1
	}
	if pg > g {
		pg = g
	}
	*T0_ = 2*T + offset
	if *T0_ < minperiod0 {
		*T0_ = minperiod0
	}
	return pg
}

// ---- denoise.c ----

func (s *refState) computeFrameFeatures(in []float32) (X, P []cpx, Ex, Ep, Exp [rBands]float32, features [rFeat]float32, silence bool) {
	// frame_analysis
	x := make([]float32, rWin)
	copy(x, s.analysisMem[:])
	for i := 0; i < rFrame; i++ {
		x[rFrame+i] = in[i]
	}
	copy(s.analysisMem[:], in)
	s.applyWindow(x)
	X = s.forward(x)
	Ex = rBandEnergy(X)

	copy(s.pitchBuf[:1728-rFrame], s.pitchBuf[rFrame:])
	copy(s.pitchBuf[1728-rFrame:], in)
	pitchBuf := rPitchDownsample(s.pitchBuf[:], 1728)
	pitchIndex := rPitchSearch(pitchBuf[384:], pitchBuf, 960, 768-3*60)
	pitchIndex = 768 - pitchIndex
	gain := rRemoveDoubling(pitchBuf, 768, 60, 960, &pitchIndex, s.lastPeriod, s.lastGain)
	s.lastPeriod = pitchIndex
	s.lastGain = gain
	p := make([]float32, rWin)
	for i := 0; i < rWin; i++ {
		p[i] = s.pitchBuf[1728-rWin-pitchIndex+i]
	}
	s.applyWindow(p)
	P = s.forward(p)
	Ep = rBandEnergy(P)
	Exp = rBandCorr(X, P)
	for i := 0; i < rBands; i++ {
		Exp[i] = float32(float64(Exp[i]) / math.Sqrt(.001+float64(Ex[i]*Ep[i])))
	}
	var tmp [rBands]float32
	s.dctf(tmp[:], Exp[:])
	for i := 0; i < 6; i++ {
		features[22+2*6+i] = tmp[i]
	}
	features[22+2*6] -= 1.3
	features[22+2*6+1] -= 0.9
	features[22+3*6] = .01 * float32(pitchIndex-300)
	logMax := float32(-2)
	follow := float32(-2)
	var Ly [rBands]float32
	var E float32
	mx := func(a, b float32) float32 {
		if a > b {
			return a
		}
		return b
	}
	for i := 0; i < rBands; i++ {
		Ly[i] = float32(math.Log10(1e-2 + float64(Ex[i])))
		Ly[i] = mx(logMax-7, mx(follow-1.5, Ly[i]))
		logMax = mx(logMax, Ly[i])
		follow = mx(follow-1.5, Ly[i])
		E += Ex[i]
	}
	if E < 0.04 {
		features = [rFeat]float32{}
		return X, P, Ex, Ep, Exp, features, true
	}
	s.dctf(features[:rBands], Ly[:])
	features[0] -= 12
	features[1] -= 4
	var ceps0, ceps1, ceps2 *[rBands]float32
	ceps0 = &s.cepstralMem[s.memid]
	if s.memid < 1 {
		ceps1 = &s.cepstralMem[8+s.memid-1]
	} else {
		ceps1 = &s.cepstralMem[s.memid-1]
	}
	if s.memid < 2 {
		ceps2 = &s.cepstralMem[8+s.memid-2]
	} else {
		ceps2 = &s.cepstralMem[s.memid-2]
	}
	for i := 0; i < rBands; i++ {
		ceps0[i] = features[i]
	}
	s.memid++
	for i := 0; i < 6; i++ {
		features[i] = ceps0[i] + ceps1[i] + ceps2[i]
		features[rBands+i] = ceps0[i] - ceps2[i]
		features[rBands+6+i] = ceps0[i] - 2*ceps1[i] + ceps2[i]
	}
	if s.memid == 8 {
		s.memid = 0
	}
	var specVar float32
	for i := 0; i < 8; i++ {
		mindist := float32(1e15)
		for j := 0; j < 8; j++ {
			var dist float32
			for k := 0; k < rBands; k++ {
				t := s.cepstralMem[i][k] - s.cepstralMem[j][k]
				dist += t * t
			}
			if j != i && dist < mindist {
				mindist = dist
			}
		}
		specVar += mindist
	}
	features[rBands+3*6+1] = specVar/8 - 2.1
	return X, P, Ex, Ep, Exp, features, false
}

func (s *refState) pitchFilter(X, P []cpx, Ex, Ep, Exp, g [rBands]float32) {
	var r [rBands]float32
	sq := func(v float32) float32 { return v * v }
	for i := 0; i < rBands; i++ {
		if Exp[i] > g[i] {
			r[i] = 1
		} else {
			r[i] = sq(Exp[i]) * (1 - sq(g[i])) / (.001 + sq(g[i])*(1-sq(Exp[i])))
		}
		if Exp[i] <= g[i] {
			v := r[i]
			if v < 0 {
				v = 0
			}
			if v > 1 {
				v = 1
			}
			r[i] = float32(math.Sqrt(float64(v)))
		}
		r[i] *= float32(math.Sqrt(float64(Ex[i] / (1e-8 + Ep[i]))))
	}
	rf := rInterp(r)
	for i := 0; i < rFreq; i++ {
		X[i].r += rf[i] * P[i].r
		X[i].i += rf[i] * P[i].i
	}
	newE := rBandEnergy(X)
	var norm [rBands]float32
	for i := 0; i < rBands; i++ {
		norm[i] = float32(math.Sqrt(float64(Ex[i] / (1e-8 + newE[i]))))
	}
	normf := rInterp(norm)
	for i := 0; i < rFreq; i++ {
		X[i].r *= normf[i]
		X[i].i *= normf[i]
	}
}

// process is rnnoise_process_frame. in is in 16-bit scale.
func (s *refState) process(out, in []float32) float32 {
	a0 := float64(float32(-1.99599))
	a1 := float64(float32(0.99600))
	x := make([]float32, rFrame)
	for i := 0; i < rFrame; i++ {
		xi := in[i]
		yi := in[i] + s.memHP[0]
		s.memHP[0] = s.memHP[1] + float32(-2*float64(xi)-a0*float64(yi))
		s.memHP[1] = float32(1*float64(xi) - a1*float64(yi))
		x[i] = yi
	}
	X, P, Ex, Ep, Exp, features, silence := s.computeFrameFeatures(x)
	s.features = features
	var vad float32
	var g [rBands]float32
	if !silence {
		// compute_rnn
		m := s.m
		denseOut := make([]float32, 24)
		rComputeDense(&m.inputDense, denseOut, features[:])
		rComputeGRU(&m.vad, s.vadState[:], denseOut)
		var v [1]float32
		rComputeDense(&m.vadOut, v[:], s.vadState[:])
		vad = v[0]
		noiseIn := make([]float32, 90)
		copy(noiseIn, denseOut)
		copy(noiseIn[24:], s.vadState[:])
		copy(noiseIn[48:], features[:])
		rComputeGRU(&m.noise, s.noiseState[:], noiseIn)
		denoiseIn := make([]float32, 114)
		copy(denoiseIn, s.vadState[:])
		copy(denoiseIn[24:], s.noiseState[:])
		copy(denoiseIn[72:], features[:])
		rComputeGRU(&m.denoise, s.denoiseState[:], denoiseIn)
		gs := make([]float32, 22)
		rComputeDense(&m.denoiseOut, gs, s.denoiseState[:])
		copy(g[:], gs)

		s.pitchFilter(X, P, Ex, Ep, Exp, g)
		for i := 0; i < rBands; i++ {
			alpha := float32(.6)
			if a := alpha * s.lastg[i]; a > g[i] {
				g[i] = a
			}
			s.lastg[i] = g[i]
		}
		gf := rInterp(g)
		for i := 0; i < rFreq; i++ {
			X[i].r *= gf[i]
			X[i].i *= gf[i]
		}
	}
	s.g = g
	// frame_synthesis
	xo := s.inverse(X)
	s.applyWindow(xo)
	for i := 0; i < rFrame; i++ {
		out[i] = xo[i] + s.synthesisMem[i]
	}
	copy(s.synthesisMem[:], xo[rFrame:])
	return vad
}

// compareToRef runs the port and the transcription on x and fails on the
// first stage that differs.
func compareToRef(t *testing.T, name string, x []float32, frames int) {
	t.Helper()
	d := New()
	ref := newRef()
	for f := 0; f < frames; f++ {
		in := make([]float32, rFrame)
		for i := range in {
			in[i] = x[f*rFrame+i] * pcmScale
		}
		ro := make([]float32, rFrame)
		rv := ref.process(ro, in)
		po := make([]float32, rFrame)
		pv := d.processFrame(po, in)
		for i := range ref.features {
			a, b := float64(ref.features[i]), float64(d.feat[i])
			if math.Abs(a-b) > 2e-3*(1+math.Abs(a)) {
				t.Fatalf("%s frame %d: feature %d: ref %v port %v", name, f, i, a, b)
			}
		}
		if math.Abs(float64(rv-pv)) > 2e-3 {
			t.Fatalf("%s frame %d: vad ref %v port %v", name, f, rv, pv)
		}
		for i := range ref.lastg {
			if math.Abs(float64(ref.lastg[i]-d.lastG[i])) > 2e-3 {
				t.Fatalf("%s frame %d: band gain %d ref %v port %v", name, f, i, ref.lastg[i], d.lastG[i])
			}
		}
		if ref.lastPeriod != d.lastPeriod {
			t.Fatalf("%s frame %d: pitch period ref %d port %d", name, f, ref.lastPeriod, d.lastPeriod)
		}
		for i := range ro {
			if math.Abs(float64(ro[i]-po[i])) > 0.05+2e-3*math.Abs(float64(ro[i])) {
				t.Fatalf("%s frame %d: output %d ref %v port %v", name, f, i, ro[i], po[i])
			}
		}
	}
}

func TestPortMatchesLiteralTranscription(t *testing.T) {
	n := 24
	speech := synthVoice(rFrame*n, 120, 0.25)
	mixed := append([]float32(nil), speech...)
	nz := whiteNoise(len(mixed), 0.01, 3)
	for i := range mixed {
		mixed[i] += nz[i]
	}
	compareToRef(t, "voice", speech, n)
	compareToRef(t, "voice+noise", mixed, n)
	compareToRef(t, "white -45 dBFS", whiteNoise(rFrame*n, 0.0056, 4), n)
	compareToRef(t, "pink -30 dBFS", pinkNoise(rFrame*n, 0.0316, 5), n)
	compareToRef(t, "silence then voice", append(make([]float32, rFrame*8), speech[:rFrame*(n-8)]...), n)
}
