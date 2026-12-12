package vstream

import "time"

const (
	bucketDur  = 100 * time.Millisecond
	numBuckets = 20 // 2 s
	// LossWindow is the span of the loss, rate and fps statistics.
	LossWindow = numBuckets * bucketDur
)

type bucket struct {
	idx      int64
	expected uint32
	lost     uint32
	bytes    uint32
	frames   uint32
}

// window accumulates counters over the last LossWindow in 100 ms buckets.
type window struct {
	b     [numBuckets]bucket
	first time.Time
}

func (w *window) at(now time.Time) *bucket {
	if w.first.IsZero() {
		w.first = now
	}
	idx := now.UnixNano() / int64(bucketDur)
	b := &w.b[uint64(idx)%numBuckets]
	if b.idx != idx {
		*b = bucket{idx: idx}
	}
	return b
}

func (w *window) recv(now time.Time, n int)   { w.at(now).bytes += uint32(n) }
func (w *window) expect(now time.Time, n int) { w.at(now).expected += uint32(n) }
func (w *window) lose(now time.Time, n int)   { w.at(now).lost += uint32(n) }
func (w *window) frame(now time.Time)         { w.at(now).frames++ }

// sum returns the counters of the buckets that are still inside the window
// and the covered span (shorter than LossWindow right after start).
func (w *window) sum(now time.Time) (s bucket, span time.Duration) {
	cur := now.UnixNano() / int64(bucketDur)
	for i := range w.b {
		b := &w.b[i]
		if b.idx > cur-numBuckets && b.idx <= cur {
			s.expected += b.expected
			s.lost += b.lost
			s.bytes += b.bytes
			s.frames += b.frames
		}
	}
	if w.first.IsZero() {
		return s, 0
	}
	span = min(now.Sub(w.first), LossWindow)
	return s, max(span, 0)
}

// minTracker keeps the minimum of samples per second for up to 32 seconds.
type minTracker struct {
	b [32]struct {
		sec int64
		v   int32
		ok  bool
	}
}

func (m *minTracker) add(now time.Time, v int32) {
	sec := now.Unix()
	b := &m.b[uint64(sec)%uint64(len(m.b))]
	if !b.ok || b.sec != sec {
		b.sec, b.v, b.ok = sec, v, true
		return
	}
	b.v = min(b.v, v)
}

// min returns the smallest sample of the last windowSec seconds (<= 32).
func (m *minTracker) min(now time.Time, windowSec int) (int32, bool) {
	cur := now.Unix()
	var best int32
	found := false
	for i := range m.b {
		b := &m.b[i]
		if b.ok && b.sec > cur-int64(windowSec) && b.sec <= cur && (!found || b.v < best) {
			best, found = b.v, true
		}
	}
	return best, found
}
