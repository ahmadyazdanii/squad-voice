package client

import (
	"sync"
	"time"
)

// lossTracker estimates the loss of the relayed streams from per-sender
// sequence numbers. seq counts only frames the sender actually sent, so a gap
// is real loss, while a late or reordered packet fills its gap and is not
// counted as lost.
type lossTracker struct {
	mu sync.Mutex
	s  [256]senderLoss
}

type senderLoss struct {
	active             bool
	highest            uint16
	seen               uint64 // bit i set: seq highest-i was received
	expected, received uint32
	last               int64 // unix nanos of the last packet
}

const (
	resyncDistance = 1000
	lossWindow     = 500
	activeFor      = 3 * time.Second
)

func (t *lossTracker) observe(uid uint8, seq uint16, now int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	s := &t.s[uid]
	s.last = now
	if !s.active {
		*s = senderLoss{active: true, highest: seq, seen: 1, expected: 1, received: 1, last: now}
		return
	}
	d := int(int16(seq - s.highest))
	switch {
	case d > resyncDistance || d < -resyncDistance:
		*s = senderLoss{active: true, highest: seq, seen: 1, expected: 1, received: 1, last: now}
	case d > 0:
		s.expected += uint32(d)
		s.received++
		if d >= 64 {
			s.seen = 1
		} else {
			s.seen = s.seen<<uint(d) | 1
		}
		s.highest = seq
	default:
		back := uint(-d)
		if back >= 64 || s.seen&(1<<back) != 0 {
			return // duplicate, or too old to matter
		}
		s.seen |= 1 << back
		if s.received < s.expected {
			s.received++
		}
	}
	if s.expected > lossWindow {
		s.expected /= 2
		s.received /= 2
	}
}

// percent returns the loss over senders heard from recently.
func (t *lossTracker) percent(now int64) int {
	t.mu.Lock()
	defer t.mu.Unlock()
	var exp, rec uint64
	for i := range t.s {
		s := &t.s[i]
		if !s.active || now-s.last > int64(activeFor) {
			continue
		}
		exp += uint64(s.expected)
		rec += uint64(s.received)
	}
	if exp == 0 || rec >= exp {
		return 0
	}
	return int((exp - rec) * 100 / exp)
}

func (t *lossTracker) reset() {
	t.mu.Lock()
	t.s = [256]senderLoss{}
	t.mu.Unlock()
}
