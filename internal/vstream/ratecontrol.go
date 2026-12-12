package vstream

import "time"

// Controller timing and thresholds (see the screen sharing spec, section 3).
const (
	decreaseSpacing   = time.Second
	severeHold        = 3 * time.Second
	goodHold          = time.Second
	resolutionSpacing = 10 * time.Second // before a promotion to a larger size
	demotionSpacing   = 2 * time.Second  // before a demotion to a smaller size
	baselineWindowSec = 30

	severeLoss = 10
	mildLoss   = 3
	goodLoss   = 2

	severeRTTms  = 100
	mildRTTms    = 50
	goodRTTms    = 40
	severeQueue  = 200
	goodQueue    = 50
	severeFactor = 0.7
	mildFactor   = 0.9

	demoteMargin  = 0.95 // go down when the target falls below 95% of a step
	promoteMargin = 1.15 // go up when the target exceeds 115% of the step above
)

// Input is the feedback sampled every 500 ms.
type Input struct {
	// LossPct is the worst loss in percent; 255 (unknown) counts as 0.
	LossPct uint8
	// RTTMs is the round trip time to the server; <= 0 means unknown.
	RTTMs int
	// BudgetKbps is the host relay budget; 0 means unlimited.
	BudgetKbps int
	// QueueMs is the delay in the sender's pacer queue.
	QueueMs int
}

// Decision is the encoder configuration chosen by the RateController.
type Decision struct {
	// TargetKbps is the encoder bitrate.
	TargetKbps int
	// Width and Height are the even encoded size.
	Width, Height int
	// FPS is the target frame rate.
	FPS int
	// Restart is set when the size changed: the encoder must be restarted
	// with a new stream epoch and a keyframe.
	Restart bool
}

// RateController adapts the encoder bitrate, size and frame rate to the
// feedback of the network. It is not safe for concurrent use.
type RateController struct {
	preset         Preset
	ladder         []level
	cap            int
	srcW, srcH     int
	target         float64
	level          int
	applied        int // ladder step whose size is in effect (may lag level)
	cur            Decision
	rtt            minTracker
	lastUpdate     time.Time
	lastDecrease   time.Time
	noIncreaseTill time.Time
	goodSince      time.Time
	lastResize     time.Time
	resized        bool
	srcChanged     bool
}

// New returns a controller for a source of srcW x srcH pixels. The initial
// target is min(preset cap, StartKbps).
func New(preset Preset, srcW, srcH int) *RateController {
	rc := &RateController{
		preset: preset,
		ladder: preset.ladder(),
		cap:    preset.CapKbps(),
		srcW:   srcW,
		srcH:   srcH,
	}
	rc.target = float64(min(rc.cap, StartKbps))
	rc.level = rc.pickLevel(rc.target, -1)
	rc.applied = rc.level
	rc.cur = rc.decision(rc.level)
	return rc
}

// Current returns the decision in effect.
func (rc *RateController) Current() Decision {
	d := rc.cur
	d.Restart = false
	return d
}

// SetSource tells the controller that the captured source changed size. The
// next Update recomputes the encoded size immediately.
func (rc *RateController) SetSource(w, h int) {
	if w != rc.srcW || h != rc.srcH {
		rc.srcW, rc.srcH = w, h
		rc.srcChanged = true
	}
}

// Update processes one feedback sample and returns the configuration to use.
func (rc *RateController) Update(in Input, now time.Time) Decision {
	loss := int(in.LossPct)
	if in.LossPct == 255 {
		loss = 0
	}
	excess := 0
	if in.RTTMs > 0 {
		rc.rtt.add(now, int32(in.RTTMs))
		if base, ok := rc.rtt.min(now, baselineWindowSec); ok {
			excess = in.RTTMs - int(base)
		}
	}
	dt := min(now.Sub(rc.lastUpdate), time.Second)
	if rc.lastUpdate.IsZero() || dt < 0 {
		dt = 0
	}
	rc.lastUpdate = now

	switch {
	case loss >= severeLoss || excess > severeRTTms || in.QueueMs > severeQueue:
		rc.goodSince = time.Time{}
		rc.noIncreaseTill = now.Add(severeHold)
		rc.decrease(severeFactor, now)
	case (loss >= mildLoss && loss < severeLoss) || excess > mildRTTms:
		rc.goodSince = time.Time{}
		rc.decrease(mildFactor, now)
	case loss < goodLoss && excess < goodRTTms && in.QueueMs < goodQueue:
		if rc.goodSince.IsZero() {
			rc.goodSince = now
		}
		if now.Sub(rc.goodSince) >= goodHold && !now.Before(rc.noIncreaseTill) {
			rc.target += max(0.08*rc.target, 50) * dt.Seconds()
		}
	default:
		rc.goodSince = time.Time{}
	}

	ceiling := rc.cap
	if in.BudgetKbps > 0 {
		ceiling = min(ceiling, in.BudgetKbps)
	}
	rc.target = min(max(rc.target, MinKbps), float64(max(ceiling, MinKbps)))
	return rc.apply(now)
}

func (rc *RateController) decrease(factor float64, now time.Time) {
	if rc.lastDecrease.IsZero() || now.Sub(rc.lastDecrease) >= decreaseSpacing {
		rc.target *= factor
		rc.lastDecrease = now
	}
}

// pickLevel chooses the ladder step for target. With a negative prev there is
// no history and the plain thresholds apply; otherwise hysteresis keeps the
// step stable around the thresholds.
func (rc *RateController) pickLevel(target float64, prev int) int {
	l := rc.ladder
	if prev < 0 {
		for i := range l {
			if target >= float64(l[i].minKbps) {
				return i
			}
		}
		return len(l) - 1
	}
	i := prev
	for i < len(l)-1 && target < float64(l[i].minKbps)*demoteMargin {
		i++
	}
	for i > 0 && target >= float64(l[i-1].minKbps)*promoteMargin {
		i--
	}
	return i
}

func (rc *RateController) decision(lvl int) Decision {
	l := rc.ladder[lvl]
	w, h := fitSize(rc.srcW, rc.srcH, l.height)
	return Decision{TargetKbps: int(rc.target + 0.5), Width: w, Height: h, FPS: l.fps}
}

// apply turns the target into a decision, enforcing the resize spacing: a
// demotion may follow the previous resolution change after demotionSpacing, a
// promotion only after resolutionSpacing. A promotion that is due is checked
// again against the current target (with the hysteresis of the step in
// effect), so a decision taken while the target was higher is never applied.
func (rc *RateController) apply(now time.Time) Decision {
	rc.level = rc.pickLevel(rc.target, rc.level)
	d := rc.decision(rc.level)
	if d.Width != rc.cur.Width || d.Height != rc.cur.Height {
		up := d.Width*d.Height > rc.cur.Width*rc.cur.Height
		spacing := demotionSpacing
		if up {
			spacing = resolutionSpacing
		}
		switch {
		case rc.srcChanged || !rc.resized || now.Sub(rc.lastResize) >= spacing:
			if up && !rc.srcChanged && rc.resized {
				fresh := rc.pickLevel(rc.target, rc.applied)
				rc.level = fresh
				d = rc.decision(fresh)
				if d.Width*d.Height <= rc.cur.Width*rc.cur.Height {
					d.Width, d.Height = rc.cur.Width, rc.cur.Height // stale: no longer justified
					break
				}
			}
			d.Restart = true
			rc.resized, rc.lastResize = true, now
			rc.applied = rc.level
		default:
			d.Width, d.Height = rc.cur.Width, rc.cur.Height
		}
	} else {
		rc.applied = rc.level
	}
	rc.srcChanged = false
	rc.cur = d
	rc.cur.Restart = false
	return d
}
