package share

import "time"

// Poor-connection detection. "Poor" must reflect what the user experiences,
// not instantaneous packet statistics: with a few dozen packets per second the
// loss percentage before repair swings wildly although the picture is fine.
// So the state follows three experience-based conditions, and a hysteresis
// keeps it from flickering.
const (
	// poorStall: no new picture for this long while the stream is neither
	// paused nor ended. The sharer refreshes a static screen about once a
	// second, so a longer silence is a real stall.
	poorStall = 2 * time.Second
	// poorKeyWait: waiting for a keyframe for this long after a picture was
	// shown.
	poorKeyWait = time.Second
	// poorLossWindow, poorLossPackets, poorLossPct: sustained loss that the
	// repair did not fix: at least poorLossPct percent of the packets of the
	// last poorLossWindow were given up, with at least poorLossPackets seen.
	poorLossWindow  = 5 * time.Second
	poorLossPackets = 100
	poorLossPct     = 5
	// poorFrames, poorFramePct: the same for whole frames abandoned.
	poorFrames   = 20
	poorFramePct = 20
	// Hysteresis: poor is entered after its condition held for poorEnter and
	// left after it was clear for poorLeave.
	poorEnter = 1500 * time.Millisecond
	poorLeave = 2 * time.Second
)

// poorTracker turns the raw condition into the hysteretic poor flag.
type poorTracker struct {
	poor       bool
	condSince  time.Time // when the condition started holding (zero: it does not)
	clearSince time.Time // when it stopped holding (zero: it holds)
}

// update feeds the condition at time now. since is when the condition began
// when that is known better than "now" (zero otherwise). It returns the flag.
func (p *poorTracker) update(now time.Time, cond bool, since time.Time) bool {
	if cond {
		p.clearSince = time.Time{}
		if p.condSince.IsZero() {
			p.condSince = now
			if !since.IsZero() && since.Before(now) {
				p.condSince = since
			}
		}
		if now.Sub(p.condSince) >= poorEnter {
			p.poor = true
		}
		return p.poor
	}
	p.condSince = time.Time{}
	if p.clearSince.IsZero() {
		p.clearSince = now
	}
	if p.poor && now.Sub(p.clearSince) >= poorLeave {
		p.poor = false
	}
	return p.poor
}

// reset clears the tracker (the stream is paused, ended or restarted).
func (p *poorTracker) reset() { *p = poorTracker{} }

// lossSample is a snapshot of the assembler's cumulative counters.
type lossSample struct {
	at                           time.Time
	packets, lost, frames, fLost uint64
}

// lossWindow keeps the samples of the last poorLossWindow.
type lossWindow struct{ s []lossSample }

// add records a sample and drops the ones that fell out of the window.
func (w *lossWindow) add(x lossSample) {
	w.s = append(w.s, x)
	i := 0
	for i < len(w.s)-1 && x.at.Sub(w.s[i+1].at) >= poorLossWindow {
		i++
	}
	w.s = w.s[:copy(w.s, w.s[i:])]
}

func (w *lossWindow) reset() { w.s = w.s[:0] }

// bad reports sustained unrepaired loss over the window. It needs the window
// to be nearly full and a minimum of packets (or frames) in it, so a short
// burst or a quiet stream never trips it.
func (w *lossWindow) bad() bool {
	if len(w.s) < 2 {
		return false
	}
	a, b := w.s[0], w.s[len(w.s)-1]
	if b.at.Sub(a.at) < poorLossWindow*4/5 {
		return false
	}
	pk, lost := b.packets-a.packets, b.lost-a.lost
	if pk >= poorLossPackets && lost*100 >= pk*poorLossPct {
		return true
	}
	fr, fl := b.frames-a.frames+b.fLost-a.fLost, b.fLost-a.fLost
	return fr >= poorFrames && fl*100 >= fr*poorFramePct
}
