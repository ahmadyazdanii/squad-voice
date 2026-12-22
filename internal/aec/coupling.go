package aec

import "math"

// Coupling: does the microphone's level follow the reference's level? An echo
// of the reference is louder in the microphone when the reference is louder,
// with the same pauses, at some delay; headphones (or a quiet room) are not:
// the microphone does not care what the PC plays. The level envelopes can be
// compared at a resolution of one frame, so a coupling is found even when the
// reference is not aligned with the echo to a few samples (a pairing of the
// two capture streams that slips under load, a delay that moves, a tail
// longer than the filter), which is exactly when the linear filter cannot
// show that there is an echo. It is the evidence that does not depend on the
// filter, and it keeps the cancelling machinery (the leak model, the hold of
// the voice gate) from switching itself off because the filter has not
// learned a path.
//
// The test is the correlation of the two level envelopes (dB per frame) over
// the last couplingWin frames, taken at every lag from -couplingBack to
// couplingFwd frames (reference ahead of the microphone), and the slope of the
// microphone's level against the reference's at that lag: a real echo gives a
// correlation near 1 and a slope of about 1 dB per dB (less when the
// microphone also holds a talker or noise); an unrelated signal does not
// reach either at any lag.
const (
	couplingWin     = 150 // frames (3 s)
	couplingMin     = 30  // frames of the window in which the reference must be audible
	couplingSure    = 60  // frames of it from which couplingOn is enough (before, couplingOnEarly)
	couplingBack    = 6   // lags in which the reference trails the echo (a pairing that got it wrong)
	couplingFwd     = 30  // lags in which the reference leads the echo
	couplingOn      = 0.72
	couplingOnEarly = 0.85
	couplingOff     = 0.5
	couplingPending = 0.6 // correlation from which a coupling is thought likely
	couplingSlop    = 0.2 // slope (dB of microphone per dB of reference) in [couplingSlop, couplingSlopMax]
	couplingSlopMax = 1.6
	couplingHang    = 50 // frames the coupling is kept after it stopped being found
	couplingEach    = 5  // frames between two evaluations
	couplingMicF    = -90.0
	couplingRefF    = -75.0 // below this the reference is taken as silent
)

type coupling struct {
	mic, ref [couplingWin]float32
	n        int // frames pushed (the ring's position)
	filled   int
	on       bool
	hang     int
	// Last evaluation, for statistics and tests.
	R, Slope float64
	Lag      int
}

func (c *coupling) reset() { *c = coupling{} }

// push adds one frame: the microphone's and the reference's mean power in dBFS.
func (c *coupling) push(micDB, refDB float64) {
	i := c.n % couplingWin
	c.mic[i] = float32(math.Max(micDB, couplingMicF))
	c.ref[i] = float32(math.Max(refDB, couplingRefF))
	c.n++
	if c.filled < couplingWin {
		c.filled++
	}
	if c.hang > 0 {
		c.hang--
	}
	if c.n%couplingEach == 0 {
		c.eval()
	}
	if c.hang > 0 {
		c.on = true
	}
}

// at returns the value of the ring k frames before the newest.
func (c *coupling) at(a *[couplingWin]float32, k int) float64 {
	return float64(a[((c.n-1-k)%couplingWin+couplingWin)%couplingWin])
}

func (c *coupling) eval() {
	N := c.filled
	active := 0
	for k := 0; k < N; k++ {
		if c.at(&c.ref, k) > couplingRefF+3 {
			active++
		}
	}
	if active < couplingMin {
		c.R, c.Slope = 0, 0
		if c.hang == 0 {
			c.on = false
		}
		return
	}
	thr := couplingOn
	if active < couplingSure {
		thr = couplingOnEarly
	}
	bestR, bestS, bestL := -2.0, 0.0, 0
	for lag := -couplingBack; lag <= couplingFwd; lag++ {
		if r, sl, ok := c.corr(lag, 0, N); ok && r > bestR {
			bestR, bestS, bestL = r, sl, lag
		}
	}
	// A coincidence of two talkers' pauses does not repeat: the same lag must
	// hold in both halves of the window.
	halves := bestR > -2
	if halves {
		h := N / 2
		for _, part := range [][2]int{{0, h}, {h, N}} {
			if r, _, ok := c.corr(bestL, part[0], part[1]); !ok || r < thr-0.17 {
				halves = false
			}
		}
	}
	c.R, c.Slope, c.Lag = bestR, bestS, bestL
	switch {
	case halves && bestR >= thr && bestS >= couplingSlop && bestS <= couplingSlopMax:
		c.hang = couplingHang
		c.on = true
	case bestR < couplingOff && c.hang == 0:
		c.on = false
	}
}

// corr is the correlation of the reference at frame t-lag with the microphone
// at frame t, and the slope of the microphone on the reference, over the
// microphone frames k0..k1-1 frames before the newest (k0 the newer).
func (c *coupling) corr(lag, k0, k1 int) (r, slope float64, ok bool) {
	var sx, sy, sxx, syy, sxy float64
	m := 0
	for k := max(k0, -lag); k < k1-max(0, lag); k++ {
		y := c.at(&c.mic, k)
		x := c.at(&c.ref, k+lag)
		sx += x
		sy += y
		sxx += x * x
		syy += y * y
		sxy += x * y
		m++
	}
	if m < couplingMin/2 {
		return 0, 0, false
	}
	fm := float64(m)
	vx, vy := sxx-sx*sx/fm, syy-sy*sy/fm
	if vx < 1e-6 || vy < 1e-6 {
		return 0, 0, false
	}
	cv := sxy - sx*sy/fm
	return cv / math.Sqrt(vx*vy), cv / vx, true
}
