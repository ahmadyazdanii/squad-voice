// Package jitter implements a per-user adaptive jitter buffer. Push is called
// from the network goroutine, Pop from the audio goroutine. Both take an
// internal lock only for bookkeeping and packet copies; decoding happens
// outside the lock on Pop-private buffers.
package jitter

import (
	"math"
	"sync"
	"sync/atomic"
	"time"

	"squadvoice/internal/codec"
)

const (
	FrameSamples = codec.FrameSamples
	frameMs      = 20

	ringSize = 64
	maxPkt   = 256

	minTargetFrames = 2 // 40 ms
	maxTargetFrames = 8 // 160 ms
	maxPLC          = 5
	skipSlack       = 6  // depth above target+skipSlack: jump ahead
	driftSlack      = 2  // depth above target+driftSlack for driftFrames: drop one
	driftFrames     = 50 // 1 s
	reorderWindow   = 4  // packets this far behind the anchor still move it back
	lateWindow      = 64 // after a talkspurt, packets this far behind are late
	farAhead        = ringSize - 16

	// Adaptation to spikes the RFC 3550 estimate underrates (Wi-Fi): a late
	// packet or an underrun raises the target by one frame, at most once per
	// bumpCooldown frames; every decayFrames frames without either, it falls
	// back by one. The target itself still only changes between talkspurts.
	bumpCooldown = 50   // 1 s
	decayFrames  = 1500 // 30 s

	// FlagLast marks the last frame of a talkspurt.
	FlagLast = 1
)

// FrameDecoder is satisfied by *codec.Decoder.
type FrameDecoder interface {
	Decode(pkt []byte, pcm []float32) error
	DecodeFEC(nextPkt []byte, pcm []float32) error
	PLC(pcm []float32) error
	HasFEC(pkt []byte) bool
}

// Status describes what Pop put into pcm.
type Status int

const (
	// Silence: nothing to play (no talkspurt, buffering, or PLC run-out); pcm is zeroed.
	Silence Status = iota
	// Played: a received frame was decoded.
	Played
	// Recovered: a lost frame was rebuilt from in-band FEC.
	Recovered
	// Concealed: a lost frame was filled by PLC (with fade-out).
	Concealed
)

// Active reports whether pcm holds audio.
func (s Status) Active() bool { return s != Silence }

type Stats struct {
	Received     uint64
	Played       uint64
	Recovered    uint64 // FEC
	Concealed    uint64 // PLC
	Late         uint64
	Duplicate    uint64
	Dropped      uint64 // drift drops
	Skipped      uint64 // frames discarded by overflow skip-ahead
	Overflows    uint64 // re-anchors because a packet was too far ahead
	RunOuts      uint64 // talkspurts ended by PLC run-out
	DecodeErrors uint64
	Rejected     uint64 // empty or oversized packets

	JitterMs     float64
	TargetFrames int
	BumpFrames   int // frames added to the RFC 3550 target after late packets or underruns
	DepthFrames  int
}

type slot struct {
	seq   uint16
	valid bool
	flags byte
	n     int
	data  []byte
}

type state int

const (
	idle state = iota
	buffering
	playing
)

type action int

const (
	actSilence action = iota
	actPlay
	actFEC
	actPLC
)

// Buffer is a jitter buffer for one remote user.
type Buffer struct {
	dec FrameDecoder
	cfg Config

	mu    sync.Mutex
	slots [ringSize]slot
	st    state

	hasPrev    bool // a talkspurt has been seen, so late-packet detection is meaningful
	nextSeq    uint16
	highest    uint16
	haveEnd    bool
	endSeq     uint16
	waitFrames int
	plcRun     int
	highCnt    int
	target     int

	extra     int   // frames added by SetExtra (lip-sync), on top of the estimate
	bump      int   // extra target frames earned by late packets and underruns
	ticks     int64 // Pop calls so far (one per 20 ms of playout)
	lastBump  int64 // tick of the last raise
	quietFrom int64 // tick of the last raise or decay
	noAdapt   bool  // tests: compare with the estimate alone

	jit       float64
	prevSeq   uint16
	prevAt    time.Time
	prevValid bool

	stats Stats

	decErrors atomic.Uint64

	// Pop-private (only the audio goroutine touches these).
	cur, nxt, drp []byte
	scratch       []float32
}

// New returns a buffer decoding with dec.
func New(dec FrameDecoder) *Buffer { return NewWith(dec, Config{}) }

// Config tunes a Buffer for a stream other than voice (for example stereo
// music). The zero value is the voice configuration.
type Config struct {
	// FrameLen is the number of float32 values Pop fills per 20 ms frame
	// (default FrameSamples; 2*FrameSamples for interleaved stereo).
	FrameLen int
	// MaxPacket is the largest packet accepted in bytes (default 256).
	MaxPacket int
	// MinTarget and MaxTarget bound the target depth in frames (default 2, 8).
	MinTarget, MaxTarget int
	// BaseMs is the fixed part of the target depth in ms (default 40); the
	// measured jitter adds to it (3 x the RFC 3550 estimate).
	BaseMs int
}

// NewWith returns a buffer decoding with dec and tuned by cfg.
func NewWith(dec FrameDecoder, cfg Config) *Buffer {
	if cfg.FrameLen <= 0 {
		cfg.FrameLen = FrameSamples
	}
	if cfg.MaxPacket <= 0 {
		cfg.MaxPacket = maxPkt
	}
	if cfg.MinTarget <= 0 {
		cfg.MinTarget = minTargetFrames
	}
	if cfg.MaxTarget < cfg.MinTarget {
		cfg.MaxTarget = max(maxTargetFrames, cfg.MinTarget)
	}
	if cfg.BaseMs <= 0 {
		cfg.BaseMs = 40
	}
	b := &Buffer{dec: dec, cfg: cfg, target: cfg.MinTarget, lastBump: -bumpCooldown}
	slab := make([]byte, (ringSize+3)*cfg.MaxPacket)
	for i := range b.slots {
		b.slots[i].data = slab[i*cfg.MaxPacket : (i+1)*cfg.MaxPacket : (i+1)*cfg.MaxPacket]
	}
	o := ringSize * cfg.MaxPacket
	b.cur = slab[o : o+cfg.MaxPacket]
	b.nxt = slab[o+cfg.MaxPacket : o+2*cfg.MaxPacket]
	b.drp = slab[o+2*cfg.MaxPacket : o+3*cfg.MaxPacket]
	b.scratch = make([]float32, cfg.FrameLen)
	return b
}

// Reset drops all state (e.g. when the user leaves). Statistics are kept.
func (b *Buffer) Reset() {
	b.mu.Lock()
	b.clearAll()
	b.st, b.hasPrev, b.haveEnd, b.plcRun, b.highCnt, b.waitFrames = idle, false, false, 0, 0, 0
	b.prevValid = false
	b.bump = 0
	b.mu.Unlock()
}

// Stats returns a snapshot.
func (b *Buffer) Stats() Stats {
	b.mu.Lock()
	s := b.stats
	s.JitterMs = b.jit
	s.TargetFrames = b.target
	s.BumpFrames = b.bump
	if b.st != idle {
		s.DepthFrames = b.depth()
	}
	b.mu.Unlock()
	s.DecodeErrors = b.decErrors.Load()
	return s
}

func (b *Buffer) clearAll() {
	for i := range b.slots {
		b.slots[i].valid = false
	}
}

func (b *Buffer) depth() int {
	d := int(int16(b.highest-b.nextSeq)) + 1
	if d < 0 {
		return 0
	}
	return d
}

func (b *Buffer) computeTarget() int {
	t := int(math.Round((float64(b.cfg.BaseMs)+3*b.jit)/frameMs)) + b.bump
	// The extra frames (lip-sync) come on top of the bounds: they exist to hold
	// a stream back, however deep that is.
	return min(max(t, b.cfg.MinTarget), b.cfg.MaxTarget) + b.extra
}

// hurt notes that a packet arrived too late or the buffer ran dry in the
// middle of a talkspurt: the target was too low for this link.
func (b *Buffer) hurt() {
	if b.noAdapt {
		return
	}
	if b.bump < b.cfg.MaxTarget-b.cfg.MinTarget && b.ticks-b.lastBump >= bumpCooldown {
		b.bump++
		b.lastBump = b.ticks
	}
	b.quietFrom = b.ticks
}

// relax lowers the extra target by a frame after decayFrames without trouble.
func (b *Buffer) relax() {
	if b.bump > 0 && b.ticks-b.quietFrom >= decayFrames {
		b.bump--
		b.quietFrom = b.ticks
	}
}

func (b *Buffer) anchor(seq uint16) {
	b.clearAll()
	b.st = buffering
	b.nextSeq, b.highest = seq, seq-1 // Push raises highest to seq right after
	b.haveEnd = false
	b.waitFrames, b.plcRun, b.highCnt = 0, 0, 0
	b.target = b.computeTarget()
	b.prevValid = false
}

// Push stores a received packet. opus is copied. arrival is the receive time;
// only differences between arrivals are used.
func (b *Buffer) Push(seq uint16, flags byte, opus []byte, arrival time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(opus) == 0 || len(opus) > b.cfg.MaxPacket {
		b.stats.Rejected++
		return
	}
	b.stats.Received++

	d := int(int16(seq - b.nextSeq))
	switch b.st {
	case idle:
		if b.hasPrev && d < 0 && d >= -lateWindow {
			b.stats.Late++
			return
		}
		b.anchor(seq)
	case buffering:
		switch {
		case d < 0 && d >= -reorderWindow:
			// Reordered start of the talkspurt: move the anchor back.
			if int(int16(b.highest-seq)) >= farAhead {
				b.stats.Late++
				return
			}
			b.nextSeq = seq
		case d < 0:
			b.stats.Late++
			b.hurt()
			return
		case d >= farAhead:
			b.stats.Overflows++
			b.anchor(seq)
		}
	case playing:
		if d < 0 {
			b.stats.Late++
			b.hurt()
			return
		}
		if d >= farAhead {
			b.stats.Overflows++
			b.anchor(seq)
		}
	}

	s := &b.slots[seq%ringSize]
	if s.valid && s.seq == seq {
		b.stats.Duplicate++
		return
	}
	s.seq, s.valid, s.flags, s.n = seq, true, flags, copy(s.data[:], opus)
	if int16(seq-b.highest) > 0 {
		b.highest = seq
		b.updateJitter(seq, flags, arrival)
	}
	if flags&FlagLast != 0 {
		b.haveEnd, b.endSeq = true, seq
	}
}

// updateJitter is the RFC 3550 interarrival jitter estimate, in ms. It is
// skipped across talkspurt boundaries where silence legitimately delays arrival.
func (b *Buffer) updateJitter(seq uint16, flags byte, at time.Time) {
	if b.prevValid {
		dseq := int(int16(seq - b.prevSeq))
		dev := float64(at.Sub(b.prevAt))/float64(time.Millisecond) - float64(dseq*frameMs)
		if math.Abs(dev) < 300 {
			b.jit += (math.Abs(dev) - b.jit) / 16
		}
	}
	b.prevSeq, b.prevAt = seq, at
	b.prevValid = flags&FlagLast == 0
}

func (b *Buffer) slotFor(seq uint16) *slot {
	s := &b.slots[seq%ringSize]
	if s.valid && s.seq == seq {
		return s
	}
	return nil
}

func (b *Buffer) hasLater() bool {
	for i := 1; i < farAhead; i++ {
		if b.slotFor(b.nextSeq+uint16(i)) != nil {
			return true
		}
	}
	return false
}

func (b *Buffer) endSpurt() {
	b.st, b.hasPrev, b.haveEnd, b.plcRun, b.highCnt = idle, true, false, 0, 0
	// Packets of a following talkspurt may already be waiting.
	for i := 0; i < farAhead; i++ {
		if b.slotFor(b.nextSeq+uint16(i)) != nil {
			b.st, b.waitFrames = buffering, 0
			b.target = b.computeTarget()
			return
		}
	}
}

func (b *Buffer) skipTo(newNext uint16) {
	if b.haveEnd && int16(b.endSeq-newNext) < 0 {
		newNext = b.endSeq
	}
	n := int(int16(newNext - b.nextSeq))
	if n <= 0 {
		return
	}
	for i := 0; i < n; i++ {
		if s := b.slotFor(b.nextSeq + uint16(i)); s != nil {
			s.valid = false
		}
	}
	b.stats.Skipped += uint64(n)
	b.nextSeq = newNext
	b.plcRun = 0
}

func (b *Buffer) take(s *slot, dst []byte) int {
	n := copy(dst, s.data[:s.n])
	s.valid = false
	return n
}

// plan decides what Pop does and copies the needed packets. Called with mu held.
func (b *Buffer) plan() (act action, curN, nxtN, drpN, plcIdx int) {
	b.ticks++
	b.relax()
	if b.st == idle {
		return actSilence, 0, 0, 0, 0
	}
	if b.st == buffering {
		b.waitFrames++
		if b.depth() >= b.target || b.haveEnd || b.waitFrames > b.target {
			b.st = playing
			b.plcRun, b.highCnt = 0, 0
		} else {
			return actSilence, 0, 0, 0, 0
		}
	}

	depth := b.depth()
	if depth > b.target+skipSlack {
		b.skipTo(b.highest - uint16(b.target) + 1)
		depth = b.depth()
	}
	if depth > b.target+driftSlack {
		b.highCnt++
	} else {
		b.highCnt = 0
	}
	if b.highCnt >= driftFrames {
		b.highCnt = 0
		if !(b.haveEnd && b.endSeq == b.nextSeq) {
			if s := b.slotFor(b.nextSeq); s != nil {
				drpN = b.take(s, b.drp)
			}
			b.nextSeq++
			b.stats.Dropped++
		}
	}

	if s := b.slotFor(b.nextSeq); s != nil {
		last := s.flags&FlagLast != 0
		curN = b.take(s, b.cur)
		b.nextSeq++
		b.plcRun = 0
		b.stats.Played++
		if last {
			b.endSpurt()
		}
		return actPlay, curN, 0, drpN, 0
	}

	if b.hasLater() {
		// The frame is lost for good: its successor (or a later one) is here.
		if nx := b.slotFor(b.nextSeq + 1); nx != nil && b.dec.HasFEC(nx.data[:nx.n]) {
			nxtN = copy(b.nxt, nx.data[:nx.n]) // stays in the ring for the next Pop
			b.nextSeq++
			b.plcRun = 0
			b.stats.Recovered++
			return actFEC, 0, nxtN, drpN, 0
		}
		b.nextSeq++
		if b.plcRun < maxPLC {
			idx := b.plcRun
			b.plcRun++
			b.stats.Concealed++
			return actPLC, 0, 0, drpN, idx
		}
		return actSilence, 0, 0, drpN, 0
	}

	// Nothing newer is queued: hold the position so a late packet can still
	// be played, concealing meanwhile; give up after maxPLC frames.
	if b.plcRun < maxPLC {
		if b.plcRun == 0 {
			b.hurt() // an underrun inside a talkspurt
		}
		idx := b.plcRun
		b.plcRun++
		b.stats.Concealed++
		return actPLC, 0, 0, drpN, idx
	}
	b.stats.RunOuts++
	b.endSpurt()
	return actSilence, 0, 0, drpN, 0
}

// Pop fills pcm (960 samples) with the next 20 ms of this user's audio and
// reports what it is. pcm is zeroed when the status is Silence.
func (b *Buffer) Pop(pcm []float32) Status {
	if len(pcm) != b.cfg.FrameLen {
		panic("jitter: Pop needs a buffer of one frame")
	}
	b.mu.Lock()
	act, curN, nxtN, drpN, plcIdx := b.plan()
	b.mu.Unlock()

	if drpN > 0 {
		// Keep decoder state continuous across the dropped frame.
		if b.dec.Decode(b.drp[:drpN], b.scratch) != nil {
			b.decErrors.Add(1)
		}
	}
	switch act {
	case actPlay:
		if err := b.dec.Decode(b.cur[:curN], pcm); err != nil {
			b.decErrors.Add(1)
			clear(pcm)
			return Silence
		}
		return Played
	case actFEC:
		if err := b.dec.DecodeFEC(b.nxt[:nxtN], pcm); err != nil {
			b.decErrors.Add(1)
			clear(pcm)
			return Silence
		}
		return Recovered
	case actPLC:
		if err := b.dec.PLC(pcm); err != nil {
			b.decErrors.Add(1)
			clear(pcm)
			return Silence
		}
		fade(pcm, plcIdx)
		return Concealed
	}
	clear(pcm)
	return Silence
}

// fade ramps the frame linearly from (maxPLC-idx)/maxPLC to (maxPLC-idx-1)/maxPLC.
func fade(pcm []float32, idx int) {
	g0 := float32(maxPLC-idx) / maxPLC
	g1 := float32(maxPLC-idx-1) / maxPLC
	step := (g1 - g0) / float32(len(pcm))
	g := g0
	for i := range pcm {
		pcm[i] *= g
		g += step
	}
}

// SetExtra adds n frames (0 or more) to the target depth, for example to hold
// a stream back so it stays in step with another one. It takes effect at the
// start of the next run of packets.
func (b *Buffer) SetExtra(n int) {
	b.mu.Lock()
	b.extra = max(n, 0)
	b.mu.Unlock()
}

// Trim discards up to n of the oldest queued frames (not the last one of a
// run) and reports how many it dropped, to catch up with a stream that is
// ahead. It keeps at least the target depth minus one frame queued.
func (b *Buffer) Trim(n int) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.st != playing {
		return 0
	}
	keep := max(b.target-1, 1)
	n = min(n, b.depth()-keep)
	if n <= 0 {
		return 0
	}
	b.skipTo(b.nextSeq + uint16(n))
	return n
}

// Depth returns the number of frames waiting (0 while idle).
func (b *Buffer) Depth() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.st == idle {
		return 0
	}
	return b.depth()
}

// Target returns the current target depth in frames.
func (b *Buffer) Target() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.target
}
