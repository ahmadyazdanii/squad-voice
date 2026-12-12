package vstream

import (
	"math"
	"time"
)

// LossUnknown is Stats.LossPct when too few packets were seen to tell.
const LossUnknown = 255

const minLossSample = 20

// Stats is a snapshot of the assembler's measurements.
type Stats struct {
	// LossPct is the percentage of packets lost before repair over the last
	// 2 s, or LossUnknown.
	LossPct uint8
	// RecvKbps is the received video rate (including retransmissions).
	RecvKbps int
	// FPS is the rate of completed frames delivered over the last 2 s.
	FPS float64
	// LatencyMs is the delay of the last completed frame above the best
	// transit time seen in the last 10 s. It includes reordering and repair
	// delay; it does not include the clock offset to the sharer.
	LatencyMs int
	// JitterMs is the smoothed inter-frame arrival jitter.
	JitterMs float64
	// WaitingForKey reports that nothing is delivered until a keyframe.
	WaitingForKey bool
	// Epoch is the stream epoch being assembled.
	Epoch uint8

	Packets     uint64 // valid packets accepted for processing
	Duplicates  uint64
	Rejected    uint64 // malformed packets
	Stale       uint64 // packets of old frames, old epochs or far behind
	Conflicts   uint64 // fragments inconsistent with their frame
	Dropped     uint64 // packets dropped because of the memory bounds
	Repaired    uint64 // packets that arrived after being NACKed
	PacketsLost uint64 // packets given up
	FramesOut   uint64
	FramesLost  uint64 // incomplete frames abandoned
	Keyframes   uint64
	ChainBreaks uint64
	InFlight    int // frames being assembled
	Buffered    int // bytes reserved for frames in flight
	Missing     int // packets being repaired
}

// Stats returns the current measurements.
func (a *Assembler) Stats(now time.Time) Stats {
	s, span := a.win.sum(now)
	st := Stats{
		LossPct:       LossUnknown,
		LatencyMs:     int(a.lastLatency),
		JitterMs:      a.jitter,
		WaitingForKey: a.needKey,
		Epoch:         a.stream,
		Packets:       a.c.packets,
		Duplicates:    a.c.dups,
		Rejected:      a.c.rejected,
		Stale:         a.c.stale,
		Conflicts:     a.c.conflicts,
		Dropped:       a.c.dropped,
		Repaired:      a.c.repaired,
		PacketsLost:   a.c.lostPackets,
		FramesOut:     a.c.framesOut,
		FramesLost:    a.c.framesLost,
		Keyframes:     a.c.keyframes,
		ChainBreaks:   a.c.chainBreaks,
		InFlight:      len(a.frames),
		Buffered:      a.buffered,
		Missing:       len(a.missing),
	}
	if s.expected >= minLossSample {
		st.LossPct = uint8(min(100, math.Round(100*float64(s.lost)/float64(s.expected))))
	}
	if span >= 500*time.Millisecond {
		sec := span.Seconds()
		st.RecvKbps = int(float64(s.bytes) * 8 / 1000 / sec)
		st.FPS = float64(s.frames) / sec
	}
	return st
}
