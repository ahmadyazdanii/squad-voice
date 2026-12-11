package ui

import (
	"math"
	"time"
)

// Level mapping of the voice circle: about -60 dBFS is silence, -10 is full.
const (
	pulseFloorDB = -60.0
	pulseCeilDB  = -10.0
)

// pulseTarget maps a mic level to 0..1.
func pulseTarget(db float64) float64 {
	return math.Min(1, math.Max(0, (db-pulseFloorDB)/(pulseCeilDB-pulseFloorDB)))
}

// pulse is the animated state of the voice circle: the inner halo follows the
// level with a fast attack and a springy, slower release; the outer halo
// follows the inner one with a lag. Time-based, so the result does not depend
// on the frame rate.
type pulse struct {
	inner, vel float64
	outer      float64
	last       time.Time
}

const (
	pulseAttack = 60 * time.Millisecond // time constant going up
	springOmega = 13.0                  // rad/s of the release spring
	springZeta  = 0.62                  // damping: slightly springy
	outerLag    = 110 * time.Millisecond
	maxStep     = 1.0 / 240
)

// step advances to now with the given target (0..1) and reports whether the
// halos are still moving visibly.
func (p *pulse) step(now time.Time, target float64) (moving bool) {
	if p.last.IsZero() {
		p.last = now
		return target > 0.002
	}
	dt := now.Sub(p.last).Seconds()
	p.last = now
	if dt <= 0 {
		return true
	}
	dt = math.Min(dt, 0.25)
	for dt > 0 {
		h := math.Min(dt, maxStep)
		dt -= h
		if target > p.inner {
			// Attack: exponential approach, no overshoot.
			p.inner += (target - p.inner) * (1 - math.Exp(-h/pulseAttack.Seconds()))
			p.vel = 0
		} else {
			// Release: damped spring towards the lower target.
			acc := springOmega*springOmega*(target-p.inner) - 2*springZeta*springOmega*p.vel
			p.vel += acc * h
			p.inner += p.vel * h
		}
		p.outer += (p.inner - p.outer) * (1 - math.Exp(-h/outerLag.Seconds()))
	}
	p.inner = math.Min(1.15, math.Max(0, p.inner))
	p.outer = math.Min(1.15, math.Max(0, p.outer))
	return math.Abs(target-p.inner) > 0.004 || math.Abs(p.vel) > 0.02 || math.Abs(p.inner-p.outer) > 0.004
}

// reset drops the halos at once (muted, or no audio).
func (p *pulse) reset() { *p = pulse{} }

// Frame rates of the animation.
const (
	fpsForeground = 30
	fpsBackground = 5
)

// animInterval says how often to redraw for the animation: 30 fps while the
// window is the foreground window, at most 5 fps when it is visible behind a
// game, and never when it is minimized or not shown.
func animInterval(shown, minimized, foreground bool) time.Duration {
	switch {
	case !shown || minimized:
		return 0
	case foreground:
		return time.Second / fpsForeground
	}
	return time.Second / fpsBackground
}

// pollInterval is how often the animation goroutine checks for new activity
// when nothing is moving: slower than the frame interval to save wakeups.
func pollInterval(frame time.Duration, moving bool) time.Duration {
	if moving || frame == 0 {
		return frame
	}
	return max(frame, 100*time.Millisecond)
}
