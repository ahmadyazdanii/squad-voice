package dsp

import (
	crand "crypto/rand"
	"encoding/binary"
	"math"
	"math/rand/v2"
)

// FrameMs is the frame duration the gate counts in.
const FrameMs = 20

type GateMode int

const (
	GateVoice GateMode = iota // voice activation
	GatePTT                   // push to talk
)

const (
	gateHystDB     = 6.0
	gateHangMs     = 300.0
	gateHalfLifeMs = 200.0
	gateMaxHangMs  = 1000.0
	pttReleaseMs   = 150.0
)

// Gate decides per 20 ms frame whether the frame is sent and whether it is the
// last frame of a talkspurt. "Last" is known in advance because the hang time
// is fixed when it starts, so the final frame of the hang is flagged.
type Gate struct {
	mode      GateMode
	threshold float64
	rng       *rand.Rand

	open      bool
	hanging   bool
	remaining float64 // ms of hang/release left

	// Voice check (see UpdateVoice).
	above     int     // consecutive frames above the threshold while closed
	prevVoice float64 // voice probability of the previous frame
	lookback  int
	// LastHang is the hang time (ms) chosen for the most recent hang, for tests and UI.
	LastHang float64
}

// NewGate returns a voice-activation gate with a -45 dBFS threshold and a
// randomly seeded overhang generator.
func NewGate() *Gate {
	var seed [32]byte
	_, _ = crand.Read(seed[:])
	return &Gate{threshold: -45, rng: rand.New(rand.NewChaCha8(seed))}
}

// NewGateSeeded is for deterministic tests.
func NewGateSeeded(seed uint64) *Gate {
	var s [32]byte
	binary.LittleEndian.PutUint64(s[:], seed)
	return &Gate{threshold: -45, rng: rand.New(rand.NewChaCha8(s))}
}

func (g *Gate) SetThreshold(db float64) { g.threshold = db }
func (g *Gate) Threshold() float64      { return g.threshold }
func (g *Gate) Mode() GateMode          { return g.mode }

// SetMode switches mode; an open talkspurt is ended without a last frame.
func (g *Gate) SetMode(m GateMode) {
	if m != g.mode {
		g.mode = m
		g.Reset()
	}
}

// Reset closes the gate immediately.
func (g *Gate) Reset() {
	g.open, g.hanging, g.remaining = false, false, 0
	g.above, g.prevVoice, g.lookback = 0, 0, 0
}

// Open reports whether a talkspurt is in progress.
func (g *Gate) Open() bool { return g.open }

// Update processes one frame. levelDB is the frame level (used in voice mode),
// held is the push-to-talk key state (used in PTT mode). send reports whether
// this frame is to be encoded and sent; last is true for the final frame of the
// talkspurt (always with send).
func (g *Gate) Update(levelDB float64, held bool) (send, last bool) {
	return g.UpdateVoice(levelDB, held, -1)
}

// Voice check of the AI noise suppressor. A closed voice-activation gate opens
// when the level is above the threshold and the voice probability of this or
// the previous frame reached voiceOpenProb, so key clicks and bumps do not
// open it. The first frames of speech can have a low probability, so up to
// voiceLookback frames that were above the threshold are reported by
// LookBack for sending ahead of the current one; speech is then cut by at most
// one frame as long as the probability rises within three frames. Sound above
// the threshold for voiceSustainFrames in a row opens the gate regardless
// (loud laughing, singing, shouting).
const (
	voiceOpenProb      = 0.5
	voiceLookback      = 2
	voiceSustainFrames = 8
)

// LookBack returns how many frames before the current one (0 to 2) were above
// the threshold but held back by the voice check; set when the last Update
// opened the gate.
func (g *Gate) LookBack() int { return g.lookback }

// UpdateVoice is Update with the voice probability (0 to 1) of the frame; a
// negative or NaN value means unknown and the level alone decides. The
// probability only matters for a closed voice-activation gate.
func (g *Gate) UpdateVoice(levelDB float64, held bool, voice float64) (send, last bool) {
	if !(voice >= 0) {
		voice = -1
	}
	prev := g.prevVoice
	g.prevVoice = voice
	g.lookback = 0
	var active bool
	if g.mode == GatePTT {
		active = held
	} else if g.open {
		active = levelDB > g.threshold-gateHystDB
	} else {
		active = levelDB > g.threshold
		switch {
		case !active || voice < 0:
			g.above = 0
		default:
			g.above++
			if voice < voiceOpenProb && prev < voiceOpenProb && g.above < voiceSustainFrames {
				return false, false
			}
			g.lookback = min(g.above-1, voiceLookback)
		}
	}
	if active {
		g.above = 0
	}

	if active {
		g.open, g.hanging = true, false
		return true, false
	}
	if !g.open {
		return false, false
	}
	if !g.hanging {
		g.hanging = true
		if g.mode == GatePTT {
			g.remaining = pttReleaseMs
		} else {
			// RFC 6562: randomised overhang masks the end of speech.
			u := 1 - g.rng.Float64() // (0,1]
			over := -math.Log2(u) * gateHalfLifeMs
			g.remaining = math.Min(gateHangMs+over, gateMaxHangMs)
		}
		g.LastHang = g.remaining
	}
	g.remaining -= FrameMs
	if g.remaining <= 0 {
		g.open, g.hanging = false, false
		return true, true
	}
	return true, false
}
