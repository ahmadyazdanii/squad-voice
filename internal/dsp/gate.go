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
func (g *Gate) Reset() { g.open, g.hanging, g.remaining = false, false, 0 }

// Open reports whether a talkspurt is in progress.
func (g *Gate) Open() bool { return g.open }

// Update processes one frame. levelDB is the frame level (used in voice mode),
// held is the push-to-talk key state (used in PTT mode). send reports whether
// this frame is to be encoded and sent; last is true for the final frame of the
// talkspurt (always with send).
func (g *Gate) Update(levelDB float64, held bool) (send, last bool) {
	var active bool
	if g.mode == GatePTT {
		active = held
	} else if g.open {
		active = levelDB > g.threshold-gateHystDB
	} else {
		active = levelDB > g.threshold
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
