package dsp

import "math"

// AGC is a slow, speech-gated automatic gain control. Gain only changes while
// speech is detected; during pauses and noise it holds, so background noise is
// never pumped up. Gain is capped at +18 dB.
type AGC struct {
	TargetDB  float64 // desired speech RMS, default -20 dBFS
	MaxGainDB float64 // default +18
	MinGainDB float64 // default -10

	gainDB   float64 // current gain
	lvlDB    float64 // smoothed speech level (pre-gain)
	floorDB  float64 // tracked noise floor (pre-gain)
	haveLvl  bool
	haveFlr  bool
	curLin   float32
	prevSpch bool
}

func NewAGC() *AGC {
	a := &AGC{TargetDB: -20, MaxGainDB: 18, MinGainDB: -10, curLin: 1}
	return a
}

func (a *AGC) Reset() {
	*a = AGC{TargetDB: a.TargetDB, MaxGainDB: a.MaxGainDB, MinGainDB: a.MinGainDB, curLin: 1}
}

// GainDB returns the current gain.
func (a *AGC) GainDB() float64 { return a.gainDB }

const (
	agcUpDBPerFrame   = 0.12 // 6 dB/s
	agcDownDBPerFrame = 0.6  // 30 dB/s
	agcMinSpeechDB    = -50.0
	agcSpeechMarginDB = 10.0
)

// Process applies the gain to one frame in place.
func (a *AGC) Process(x []float32) {
	lvl := RMSdBFS(x)

	if !a.haveFlr {
		a.floorDB, a.haveFlr = lvl, true
	}
	speech := lvl > agcMinSpeechDB && lvl > a.floorDB+agcSpeechMarginDB
	switch {
	case lvl < a.floorDB:
		a.floorDB += 0.3 * (lvl - a.floorDB)
	case speech:
		a.floorDB += 0.01 // 0.5 dB/s: recovers if the room gets louder
	default:
		a.floorDB += 0.06 // 3 dB/s
	}

	if speech {
		if !a.haveLvl {
			a.lvlDB, a.haveLvl = lvl, true
		} else {
			a.lvlDB += 0.15 * (lvl - a.lvlDB)
		}
		want := math.Max(a.MinGainDB, math.Min(a.MaxGainDB, a.TargetDB-a.lvlDB))
		switch {
		case want > a.gainDB:
			a.gainDB = math.Min(want, a.gainDB+agcUpDBPerFrame)
		case want < a.gainDB:
			a.gainDB = math.Max(want, a.gainDB-agcDownDBPerFrame)
		}
	}

	// Clip protection: never let the frame peak exceed -1 dBFS through gain.
	if peak := PeakdBFS(x); peak > FloorDB && peak+a.gainDB > -1 {
		a.gainDB = math.Max(a.MinGainDB, -1-peak)
		if l := DBToLinear(a.gainDB); l < a.curLin {
			a.curLin = l // no ramp: the ramp start would still clip
		}
	}

	a.apply(x)
}

// Hold applies the current gain to a frame without measuring it: the level
// and the noise floor the AGC has learned stay as they are. It is for frames
// that are not the talker's (residual echo).
func (a *AGC) Hold(x []float32) {
	if peak := PeakdBFS(x); peak > FloorDB && peak+a.gainDB > -1 {
		g := math.Max(a.MinGainDB, -1-peak)
		if l := DBToLinear(g); l < a.curLin {
			a.curLin = l
		}
		a.gainDB = math.Min(a.gainDB, g)
	}
	a.apply(x)
}

func (a *AGC) apply(x []float32) {
	target := DBToLinear(a.gainDB)
	if target == a.curLin && target == 1 {
		return
	}
	step := (target - a.curLin) / float32(len(x))
	g := a.curLin
	for i := range x {
		g += step
		x[i] *= g
	}
	a.curLin = target
}
