package rnnoise

// Pitch analysis: a port of pitch.c and celt_lpc.c of RNNoise v0.1.1 for the
// float build (all the fixed-point shift macros are the identity there).
//
// Copyright (c) 2007-2008 CSIRO; 2007-2009 Xiph.Org Foundation (pitch.c);
// 2009-2010 Xiph.Org Foundation (celt_lpc.c). BSD-3-Clause, see
// THIRD_PARTY_LICENSES.txt.

import "math"

// pitchScratch holds the temporary arrays of rnn_pitch_search.
type pitchScratch struct {
	xlp4  [pitchFrameSize >> 2]float32
	ylp4  [(pitchFrameSize + pitchMaxPeriod - 3*pitchMinPeriod) >> 2]float32
	xcorr [(pitchMaxPeriod - 3*pitchMinPeriod) >> 1]float32
	yy    [pitchMaxPeriod/2 + 1]float32
}

// innerProd is celt_inner_prod.
func innerProd(x, y []float32) float32 {
	y = y[:len(x)]
	var s float32
	for i, v := range x {
		s += v * y[i]
	}
	return s
}

// dualInnerProd is dual_inner_prod.
func dualInnerProd(x, y1, y2 []float32) (xy1, xy2 float32) {
	y1, y2 = y1[:len(x)], y2[:len(x)]
	for i, v := range x {
		xy1 += v * y1[i]
		xy2 += v * y2[i]
	}
	return
}

// pitchXcorr is rnn_pitch_xcorr: xcorr[i] = sum_j x[j]*y[i+j], i < maxPitch.
// Four lags at a time like xcorr_kernel; each sum accumulates in the same
// order as the plain loop.
func pitchXcorr(x, y, xcorr []float32, length, maxPitch int) {
	x = x[:length]
	i := 0
	for ; i < maxPitch-3; i += 4 {
		yy := y[i : i+length+3]
		y0, y1, y2 := yy[0], yy[1], yy[2]
		var s0, s1, s2, s3 float32
		for j, xv := range x {
			y3 := yy[j+3]
			s0 += xv * y0
			s1 += xv * y1
			s2 += xv * y2
			s3 += xv * y3
			y0, y1, y2 = y1, y2, y3
		}
		xcorr[i], xcorr[i+1], xcorr[i+2], xcorr[i+3] = s0, s1, s2, s3
	}
	for ; i < maxPitch; i++ {
		xcorr[i] = innerProd(x, y[i:])
	}
}

// findBestPitch is find_best_pitch: the two lags with the best normalised
// correlation.
func findBestPitch(xcorr, y []float32, length, maxPitch int, best *[2]int) {
	var bestNum, bestDen [2]float32
	var syy float32 = 1
	bestNum[0], bestNum[1] = -1, -1
	best[0], best[1] = 0, 1
	for j := 0; j < length; j++ {
		syy += y[j] * y[j]
	}
	for i := 0; i < maxPitch; i++ {
		if xcorr[i] > 0 {
			// Avoid overflow when squaring.
			x16 := xcorr[i] * 1e-12
			num := x16 * x16
			if num*bestDen[1] > bestNum[1]*syy {
				if num*bestDen[0] > bestNum[0]*syy {
					bestNum[1], bestDen[1], best[1] = bestNum[0], bestDen[0], best[0]
					bestNum[0], bestDen[0], best[0] = num, syy, i
				} else {
					bestNum[1], bestDen[1], best[1] = num, syy, i
				}
			}
		}
		syy += y[i+length]*y[i+length] - y[i]*y[i]
		if syy < 1 {
			syy = 1
		}
	}
}

// celtFIR5 is celt_fir5, in place.
func celtFIR5(x, num []float32, n int, mem *[5]float32) {
	num0, num1, num2, num3, num4 := num[0], num[1], num[2], num[3], num[4]
	mem0, mem1, mem2, mem3, mem4 := mem[0], mem[1], mem[2], mem[3], mem[4]
	for i := 0; i < n; i++ {
		xi := x[i]
		sum := xi
		sum += num0 * mem0
		sum += num1 * mem1
		sum += num2 * mem2
		sum += num3 * mem3
		sum += num4 * mem4
		mem4, mem3, mem2, mem1, mem0 = mem3, mem2, mem1, mem0, xi
		x[i] = sum
	}
	mem[0], mem[1], mem[2], mem[3], mem[4] = mem0, mem1, mem2, mem3, mem4
}

// celtLPC is rnn_lpc for the float build: Levinson-Durbin of order p.
func celtLPC(lpc []float32, ac []float32, p int) {
	for i := 0; i < p; i++ {
		lpc[i] = 0
	}
	errv := ac[0]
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
				tmp1, tmp2 := lpc[j], lpc[i-1-j]
				lpc[j] = tmp1 + r*tmp2
				lpc[i-1-j] = tmp2 + r*tmp1
			}
			errv -= r * r * errv
			// Bail out once we get 30 dB gain.
			if errv < .001*ac[0] {
				break
			}
		}
	}
}

// autocorr is rnn_autocorr without window (overlap 0): ac[0..lag].
func autocorr(x []float32, ac []float32, lag, n int) {
	fastN := n - lag
	pitchXcorr(x, x, ac, fastN, lag+1)
	for k := 0; k <= lag; k++ {
		var d float32
		for i := k + fastN; i < n; i++ {
			d += x[i] * x[i-k]
		}
		ac[k] += d
	}
}

// pitchDownsample is rnn_pitch_downsample for one channel: x has length n
// (1728), xlp receives n/2 samples, low-pass filtered and decimated by two.
func pitchDownsample(x, xlp []float32, n int) {
	half := n >> 1
	for i := 1; i < half; i++ {
		xlp[i] = .5 * (.5*(x[2*i-1]+x[2*i+1]) + x[2*i])
	}
	xlp[0] = .5 * (.5*x[1] + x[0])

	var ac [5]float32
	autocorr(xlp, ac[:], 4, half)
	// Noise floor -40 dB.
	ac[0] *= 1.0001
	// Lag windowing.
	for i := 1; i <= 4; i++ {
		f := .008 * float32(i)
		ac[i] -= ac[i] * f * f
	}
	var lpc [4]float32
	celtLPC(lpc[:], ac[:], 4)
	var tmp float32 = 1
	for i := 0; i < 4; i++ {
		tmp = .9 * tmp
		lpc[i] *= tmp
	}
	// Add a zero.
	const c1 = .8
	var lpc2 [5]float32
	lpc2[0] = lpc[0] + .8
	lpc2[1] = lpc[1] + c1*lpc[0]
	lpc2[2] = lpc[2] + c1*lpc[1]
	lpc2[3] = lpc[3] + c1*lpc[2]
	lpc2[4] = c1 * lpc[3]
	var mem [5]float32
	celtFIR5(xlp, lpc2[:], half, &mem)
}

func iabs(a int) int {
	if a < 0 {
		return -a
	}
	return a
}

// pitchSearch is rnn_pitch_search: xlp is the current frame (decimated), y the
// whole decimated history, length the frame length (960 at the decimated
// rate of the caller, see Denoiser), maxPitch the number of lags. It returns
// the pitch lag.
func (sc *pitchScratch) pitchSearch(xlp, y []float32, length, maxPitch int) int {
	lag := length + maxPitch
	xlp4 := sc.xlp4[:length>>2]
	ylp4 := sc.ylp4[:lag>>2]
	xcorr := sc.xcorr[:maxPitch>>1]
	var best [2]int

	// Downsample by 2 again.
	for j := range xlp4 {
		xlp4[j] = xlp[2*j]
	}
	for j := range ylp4 {
		ylp4[j] = y[2*j]
	}

	// Coarse search with 4x decimation.
	pitchXcorr(xlp4, ylp4, xcorr, length>>2, maxPitch>>2)
	findBestPitch(xcorr, ylp4, length>>2, maxPitch>>2, &best)

	// Finer search with 2x decimation.
	for i := 0; i < maxPitch>>1; i++ {
		xcorr[i] = 0
		if iabs(i-2*best[0]) > 2 && iabs(i-2*best[1]) > 2 {
			continue
		}
		sum := innerProd(xlp[:length>>1], y[i:])
		if sum < -1 {
			sum = -1
		}
		xcorr[i] = sum
	}
	findBestPitch(xcorr, y, length>>1, maxPitch>>1, &best)

	// Refine by pseudo-interpolation.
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

func computePitchGain(xy, xx, yy float32) float32 {
	return xy / float32(math.Sqrt(float64(1+xx*yy)))
}

var secondCheck = [16]int{0, 0, 3, 2, 3, 2, 5, 2, 3, 2, 3, 2, 5, 2, 3, 2}

// removeDoubling is rnn_remove_doubling: it corrects pitch period doubling
// (and tripling and so on) and returns the pitch gain. x is the decimated
// history; the current frame ends at its end.
func (sc *pitchScratch) removeDoubling(buf []float32, maxPeriod, minPeriod, n int, t0p *int, prevPeriod int, prevGain float32) float32 {
	minPeriod0 := minPeriod
	maxPeriod /= 2
	minPeriod /= 2
	*t0p /= 2
	prevPeriod /= 2
	n /= 2
	// The C code works on x += maxperiod and indexes x[-i]; here that is
	// buf[base-i].
	base := maxPeriod
	cur := buf[base : base+n]
	if *t0p >= maxPeriod {
		*t0p = maxPeriod - 1
	}
	t0 := *t0p
	t := t0
	yyl := sc.yy[:maxPeriod+1]
	xx, xy := dualInnerProd(cur, cur, buf[base-t0:])
	yyl[0] = xx
	yy := xx
	for i := 1; i <= maxPeriod; i++ {
		yy = yy + buf[base-i]*buf[base-i] - buf[base+n-i]*buf[base+n-i]
		if yy < 0 {
			yyl[i] = 0
		} else {
			yyl[i] = yy
		}
	}
	yy = yyl[t0]
	bestXY, bestYY := xy, yy
	g := computePitchGain(xy, xx, yy)
	g0 := g
	// Look for any pitch at T/k.
	for k := 2; k <= 15; k++ {
		t1 := (2*t0 + k) / (2 * k)
		if t1 < minPeriod {
			break
		}
		// Look for another strong correlation at T1b.
		var t1b int
		if k == 2 {
			if t1+t0 > maxPeriod {
				t1b = t0
			} else {
				t1b = t0 + t1
			}
		} else {
			t1b = (2*secondCheck[k]*t0 + k) / (2 * k)
		}
		xy1, xy2 := dualInnerProd(cur, buf[base-t1:], buf[base-t1b:])
		xy = .5 * (xy1 + xy2)
		yy = .5 * (yyl[t1] + yyl[t1b])
		g1 := computePitchGain(xy, xx, yy)
		var cont float32
		if iabs(t1-prevPeriod) <= 1 {
			cont = prevGain
		} else if iabs(t1-prevPeriod) <= 2 && 5*k*k < t0 {
			cont = .5 * prevGain
		}
		thresh := max32(.3, .7*g0-cont)
		// Bias against very high pitch (very short period) to avoid
		// false positives due to short-term correlation.
		if t1 < 3*minPeriod {
			thresh = max32(.4, .85*g0-cont)
		} else if t1 < 2*minPeriod {
			thresh = max32(.5, .9*g0-cont)
		}
		if g1 > thresh {
			bestXY, bestYY = xy, yy
			t = t1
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
	for k := range xc {
		xc[k] = innerProd(cur, buf[base-(t+k-1):])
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
	*t0p = 2*t + offset
	if *t0p < minPeriod0 {
		*t0p = minPeriod0
	}
	return pg
}

func max32(a, b float32) float32 {
	if a > b {
		return a
	}
	return b
}
