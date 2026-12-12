package vstream

import (
	"sort"
	"time"
)

// Assembler limits and timing constants.
const (
	// MaxFramesInFlight bounds the number of partially received frames.
	MaxFramesInFlight = 64
	// MaxBuffered bounds the bytes reserved for frames in flight.
	MaxBuffered = 4 << 20
	// MaxNacks is the largest NACK list returned by one Poll.
	MaxNacks = 64
	// NackGrace is how long a gap may be due to reordering before it is NACKed.
	NackGrace = 5 * time.Millisecond
	// KeyframeInterval is the minimum spacing of keyframe requests.
	KeyframeInterval = 500 * time.Millisecond

	minRenack    = 40 * time.Millisecond
	minGiveUp    = 150 * time.Millisecond
	maxMissing   = 1024 // tracked missing sequence numbers
	maxStale     = 2048 // packets older than this behind the newest are dropped
	maxFrameJump = 512  // a larger forward jump of the frame number resyncs
	epochSilence = 3 * time.Second
)

// Frame is a completely received access unit.
type Frame struct {
	// Num is the wire frame number.
	Num uint16
	// Key reports whether this is a keyframe (decoding may start here).
	Key bool
	// TS is the sharer capture time in milliseconds.
	TS uint32
	// Data is the Annex-B access unit. It is only valid until the next call
	// to Push or Poll on the same Assembler.
	Data []byte
}

// Feedback is the result of Poll. The slices are only valid until the next
// call to Push or Poll.
type Feedback struct {
	// Nacks lists sequence numbers to request again (at most MaxNacks).
	Nacks []uint16
	// KeyframeRequest asks the sharer for a keyframe now.
	KeyframeRequest bool
	// GaveUp lists the frame numbers abandoned since the previous Poll
	// because parts of them could not be repaired in time (at most 64).
	GaveUp []uint16
}

type miss struct {
	seq      int64
	detected time.Time
	nack1    time.Time
	nacks    uint8
	counted  bool
}

type counters struct {
	packets, dups, rejected, stale, dropped, conflicts uint64
	repaired, lostPackets, framesOut, framesLost       uint64
	keyframes, chainBreaks                             uint64
}

// Assembler reassembles the packets of one video stream into frames. It
// repairs loss by producing NACKs, delivers frames in order and enforces the
// decoding chain rule: after a frame is lost nothing is delivered until the
// next keyframe. Hostile or malformed packets are rejected without panics and
// all memory use is bounded (MaxFramesInFlight, MaxBuffered).
type Assembler struct {
	rtt time.Duration

	stream   uint8
	started  bool
	lastPkt  time.Time
	haveSeq  bool
	high     int64
	missing  []miss // ascending by seq
	frames   []*frame
	buffered int

	haveFrame bool
	highFrame int64
	floor     int64 // highest frame number delivered or abandoned
	floorEnd  int64 // last sequence number of the last delivered frame

	needKey    bool
	keyAsked   bool
	lastKeyReq time.Time

	jitter      float64
	prevTransit int32
	haveTransit bool
	latency     minTracker
	lastLatency int32

	win window
	c   counters

	out        []Frame
	nacks      []uint16
	gaveUp     []uint16
	release    [][]byte
	freeBufs   [][]byte
	freeBytes  int
	freeFrames []*frame
}

// NewAssembler returns an assembler with an assumed RTT of 100 ms. It starts
// out waiting for a keyframe.
func NewAssembler() *Assembler {
	return &Assembler{rtt: 100 * time.Millisecond, needKey: true}
}

// SetRTT sets the round trip time used for NACK and give-up timing.
func (a *Assembler) SetRTT(rtt time.Duration) {
	if rtt > 0 {
		a.rtt = rtt
	}
}

// Epoch returns the stream epoch currently being assembled.
func (a *Assembler) Epoch() uint8 { return a.stream }

// Reset discards all state and waits for a keyframe, as after a stream
// epoch change. Counters and the keyframe request rate limit are kept.
func (a *Assembler) Reset() {
	a.recycle()
	for len(a.frames) > 0 {
		a.removeAt(0, false)
	}
	a.missing = a.missing[:0]
	a.haveSeq, a.haveFrame = false, false
	a.needKey = true
	a.haveTransit = false
	a.jitter = 0
	a.latency = minTracker{}
	a.win = window{}
}

func (a *Assembler) recycle() {
	for i, b := range a.release {
		a.putBuf(b)
		a.release[i] = nil
	}
	a.release = a.release[:0]
}

func (a *Assembler) giveUpDelay() time.Duration {
	allow := time.Duration(min(2*a.jitter, 100) * float64(time.Millisecond))
	return max(3*a.rtt, minGiveUp) + allow
}

func (a *Assembler) renackDelay() time.Duration {
	return max(a.rtt*3/2, minRenack)
}

// Push feeds one received packet and returns the frames that became
// deliverable, in decoding order. The returned slice and the frame data are
// valid until the next call to Push or Poll.
func (a *Assembler) Push(p Packet, now time.Time) []Frame {
	a.recycle()
	a.out = a.out[:0]
	if !p.Valid() {
		a.c.rejected++
		return a.out
	}
	if !a.acceptEpoch(p.Stream, now) {
		a.c.stale++
		return a.out
	}
	a.lastPkt = now
	a.c.packets++
	a.win.recv(now, len(p.Data))
	ext, ok := a.trackSeq(p.Seq, now)
	if !ok {
		a.c.stale++
		return a.out
	}
	a.insert(&p, ext, now)
	a.advance(now)
	return a.out
}

func (a *Assembler) acceptEpoch(stream uint8, now time.Time) bool {
	switch {
	case !a.started:
		a.started = true
	case stream == a.stream:
		return true
	case stream-a.stream <= 127 || now.Sub(a.lastPkt) > epochSilence:
		a.Reset()
	default:
		return false // late packet of an older epoch
	}
	a.stream = stream
	return true
}

// trackSeq updates sequence tracking and returns the extended sequence
// number of seq. It reports false for packets too old to be considered.
func (a *Assembler) trackSeq(seq uint16, now time.Time) (int64, bool) {
	if !a.haveSeq {
		a.haveSeq = true
		a.high = int64(seq)
		a.win.expect(now, 1)
		return a.high, true
	}
	d := int64(int16(seq - uint16(a.high)))
	ext := a.high + d
	switch {
	case d > 0:
		a.win.expect(now, int(d))
		a.noteGap(ext, now)
		a.high = ext
	case d < -maxStale:
		return 0, false
	case d < 0:
		a.fill(ext)
	}
	return ext, true
}

// noteGap records the sequence numbers between the current highest and ext as
// missing.
func (a *Assembler) noteGap(ext int64, now time.Time) {
	n := int(ext - a.high - 1)
	if n <= 0 {
		return
	}
	if n > maxMissing {
		a.win.lose(now, n)
		a.resync()
		return
	}
	if over := len(a.missing) + n - maxMissing; over > 0 {
		a.missing = a.missing[:copy(a.missing, a.missing[over:])]
		a.breakChain()
	}
	for s := a.high + 1; s < ext; s++ {
		a.missing = append(a.missing, miss{seq: s, detected: now})
	}
}

// resync drops everything in flight after a jump too large to repair.
func (a *Assembler) resync() {
	for len(a.frames) > 0 {
		a.removeAt(0, false)
	}
	a.missing = a.missing[:0]
	a.haveFrame = false
	a.breakChain()
}

func (a *Assembler) missIndex(seq int64) int {
	return sort.Search(len(a.missing), func(i int) bool { return a.missing[i].seq >= seq })
}

// fill removes seq from the missing set because it has arrived.
func (a *Assembler) fill(seq int64) {
	i := a.missIndex(seq)
	if i < len(a.missing) && a.missing[i].seq == seq {
		if a.missing[i].nacks > 0 {
			a.c.repaired++
		}
		a.missing = append(a.missing[:i], a.missing[i+1:]...)
	}
}

// dropMissing forgets missing entries with lo <= seq <= hi.
func (a *Assembler) dropMissing(lo, hi int64) {
	i := a.missIndex(lo)
	j := i
	for j < len(a.missing) && a.missing[j].seq <= hi {
		j++
	}
	if j > i {
		a.missing = append(a.missing[:i], a.missing[j:]...)
	}
}

// frameNumber extends the 16 bit frame number relative to the newest frame.
func (a *Assembler) frameNumber(n uint16) int64 {
	fe := int64(n)
	if a.haveFrame {
		d := int64(int16(n - uint16(a.highFrame)))
		fe = a.highFrame + d
		if d <= maxFrameJump {
			a.highFrame = max(a.highFrame, fe)
			return fe
		}
		// Far ahead: whatever is in flight is useless.
		a.resync()
	}
	a.haveFrame = true
	a.highFrame = fe
	a.floor = fe - 1
	return fe
}

func (a *Assembler) insert(p *Packet, ext int64, now time.Time) {
	fnum := a.frameNumber(p.Frame)
	if fnum <= a.floor {
		a.c.stale++
		return
	}
	base := ext - int64(p.Frag)
	f := a.find(fnum)
	switch {
	case f == nil:
		if f = a.newFrame(p, fnum, base, now); f == nil {
			a.c.dropped++
			return
		}
	case !f.matches(p, base):
		a.c.conflicts++
		return
	}
	i := int(p.Frag)
	if f.has(i) {
		a.c.dups++
		return
	}
	f.add(i, p.Data)
	f.last = now
	if i == 0 && !p.Retransmit() {
		a.sampleJitter(p.TS, now)
	}
	if f.got == f.frags {
		f.finish()
		a.sampleLatency(f.ts, now)
	}
}

func transit(ts uint32, now time.Time) int32 {
	return int32(uint32(now.UnixMilli()) - ts)
}

func (a *Assembler) sampleJitter(ts uint32, now time.Time) {
	t := transit(ts, now)
	if a.haveTransit {
		d := float64(t - a.prevTransit)
		if d < 0 {
			d = -d
		}
		a.jitter += (d - a.jitter) / 16
	}
	a.prevTransit, a.haveTransit = t, true
}

func (a *Assembler) sampleLatency(ts uint32, now time.Time) {
	t := transit(ts, now)
	a.latency.add(now, t)
	base, _ := a.latency.min(now, 10)
	a.lastLatency = t - base
}
