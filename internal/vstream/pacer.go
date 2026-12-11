package vstream

import (
	"math"
	"time"
)

// Pacer limits.
const (
	// PacerFactor is the drain rate relative to the target bitrate.
	PacerFactor = 1.5
	// PacerMinKbps is the lowest drain rate.
	PacerMinKbps = 500
	// PacerMaxDelayMs is the queue delay above which the queue is flushed.
	PacerMaxDelayMs = 500

	pacerBurst    = 5 * time.Millisecond  // credit kept while idle
	pacerCatchUp  = 20 * time.Millisecond // credit kept while backlogged
	pacerMinBurst = 1500
)

// Pacer spreads video datagrams over time so that bursts never queue in
// front of voice. Payloads leave in FIFO order at max(1.5 x target, 500 kbps).
// It has no timer of its own: the caller pushes payloads, asks Next what may
// be sent now and sleeps until the returned time.
type Pacer struct {
	rate    float64 // bytes per second
	q       [][]byte
	head    int
	queued  int // bytes in q[head:]
	tokens  float64
	last    time.Time
	started bool
	needKey bool
	flushed uint64
}

// NewPacer returns a pacer for the given target bitrate.
func NewPacer(targetKbps int) *Pacer {
	p := &Pacer{}
	p.setRate(targetKbps)
	return p
}

func (p *Pacer) setRate(targetKbps int) {
	kbps := math.Max(PacerFactor*float64(targetKbps), PacerMinKbps)
	p.rate = kbps * 1000 / 8
}

// burst is the largest credit in bytes: a short burst after idling, and a
// little more while backlogged so late timer wakeups do not lower the rate.
func (p *Pacer) burst() float64 {
	if p.Len() > 0 {
		return math.Max(p.rate*pacerCatchUp.Seconds(), pacerMinBurst)
	}
	return math.Max(p.rate*pacerBurst.Seconds(), pacerMinBurst)
}

func (p *Pacer) refill(now time.Time) {
	if !p.started {
		p.started, p.last, p.tokens = true, now, p.burst()
		return
	}
	if dt := now.Sub(p.last); dt > 0 {
		p.tokens = math.Min(p.tokens+p.rate*dt.Seconds(), p.burst())
		p.last = now
	}
}

// SetTarget changes the encoder target the drain rate follows.
func (p *Pacer) SetTarget(targetKbps int, now time.Time) {
	p.refill(now)
	p.setRate(targetKbps)
}

// Len returns the number of queued payloads.
func (p *Pacer) Len() int { return len(p.q) - p.head }

// QueuedBytes returns the number of queued payload bytes.
func (p *Pacer) QueuedBytes() int { return p.queued }

// QueueDelayMs returns the time in milliseconds the queue needs to drain at
// the current rate, rounded up.
func (p *Pacer) QueueDelayMs(now time.Time) int {
	p.refill(now)
	backlog := float64(p.queued) - math.Min(p.tokens, 0)
	if backlog <= 0 {
		return 0
	}
	return int(math.Ceil(backlog / p.rate * 1000))
}

// Push queues payloads that belong together (typically the packets of one
// frame) and never splits them. If the older backlog already exceeds
// PacerMaxDelayMs the old queue is flushed first, the keyframe flag is raised
// and the number of dropped payloads is returned. The new payloads are always
// queued. The pacer keeps the slices; callers must not modify them until they
// came out of Next.
func (p *Pacer) Push(now time.Time, payloads ...[]byte) (flushed int) {
	if p.QueueDelayMs(now) > PacerMaxDelayMs {
		flushed = p.Len()
		p.q = p.q[:0]
		p.head, p.queued = 0, 0
		p.tokens = math.Min(p.tokens, 0)
		p.needKey = true
		p.flushed += uint64(flushed)
	}
	for _, b := range payloads {
		p.q = append(p.q, b)
		p.queued += len(b)
	}
	return flushed
}

// Next appends to dst the payloads that may be sent at now and returns the
// time at which the next payload becomes sendable. The returned time is the
// zero Time when the queue is empty.
func (p *Pacer) Next(now time.Time, dst [][]byte) (out [][]byte, next time.Time) {
	p.refill(now)
	for p.head < len(p.q) && p.tokens > 0 {
		b := p.q[p.head]
		p.q[p.head] = nil
		p.head++
		p.queued -= len(b)
		p.tokens -= float64(len(b))
		dst = append(dst, b)
	}
	if p.head == len(p.q) {
		p.q, p.head = p.q[:0], 0
		return dst, time.Time{}
	}
	if p.head > 256 && p.head*2 > len(p.q) {
		n := copy(p.q, p.q[p.head:])
		clear(p.q[n:])
		p.q, p.head = p.q[:n], 0
	}
	wait := time.Duration(math.Ceil(-p.tokens/p.rate*1e9)+1) * time.Nanosecond
	return dst, now.Add(wait)
}

// TakeNeedKeyframe reports and clears the flag raised when the queue was
// flushed: the receiver lost video and needs a new keyframe.
func (p *Pacer) TakeNeedKeyframe() bool {
	k := p.needKey
	p.needKey = false
	return k
}

// Flushed returns the total number of payloads dropped by flushes.
func (p *Pacer) Flushed() uint64 { return p.flushed }
