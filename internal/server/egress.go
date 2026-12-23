package server

import (
	"slices"
	"sync"
	"time"

	"squadvoice/internal/proto"
)

const (
	egressControl = iota // always sent (counted)
	egressVoice          // dropped when the cap is used up
	egressBulk           // video and music: dropped first
)

const (
	// bulkWindow is how long after its last video or music datagram a room still
	// counts as one that wants a share.
	bulkWindow = 500 * time.Millisecond
	// minBulkCredit is the least a room's share can save up: a few datagrams, so
	// that a small cap split over many rooms still lets whole ones through.
	minBulkCredit = 4 * proto.MaxDatagram
)

// Egress caps the bytes per second a relay sends, over all the rooms that share
// it. Voice of every room goes before video and music of any room, and what is
// left is shared equally among the rooms that want to send video or music.
type Egress struct{ c *egressCap }

// NewEgress returns a cap of bps bytes per second.
func NewEgress(bps int64) *Egress { return &Egress{c: newEgressCap(bps)} }

// egressCap is a token bucket for the total bytes a relay sends.
type egressCap struct {
	mu     sync.Mutex
	rate   float64 // bytes per second
	burst  float64
	tokens float64
	last   time.Time

	// The sharing between rooms. rooms are those that use the cap. pool is what
	// came into the bucket and was not sent as voice or control, and so is free to
	// be shared out; it is negative after more voice than that.
	rooms []*egressRoom
	pool  float64
}

// egressRoom is one room's part of an egressCap. All fields but c are guarded by
// c.mu.
type egressRoom struct {
	c *egressCap
	// credit is what this room may still send as video and music; it counts only
	// while another room wants a share too.
	credit float64
	want   time.Time // the last time it wanted to send video or music
}

func newEgressCap(bps int64) *egressCap {
	r := float64(bps)
	burst := max(r/2, 16<<10)
	return &egressCap{rate: r, burst: burst, tokens: burst}
}

func (c *egressCap) join() *egressRoom {
	r := &egressRoom{c: c}
	c.mu.Lock()
	c.rooms = append(c.rooms, r)
	c.mu.Unlock()
	return r
}

// leave takes a stopped room out of the sharing. A nil room is one without a cap.
func (r *egressRoom) leave() {
	if r == nil {
		return
	}
	r.c.mu.Lock()
	r.c.rooms = slices.DeleteFunc(r.c.rooms, func(o *egressRoom) bool { return o == r })
	r.c.mu.Unlock()
}

func (r *egressRoom) allow(n int, class int) bool { return r.c.allowRoomAt(r, time.Now(), n, class) }

// allowAt is the cap for one room alone, at the time now.
func (c *egressCap) allowAt(now time.Time, n int, class int) bool {
	return c.allowRoomAt(nil, now, n, class)
}

// allowRoomAt reports whether room (nil: nobody to share with) may send n bytes
// of the class at time now.
func (c *egressCap) allowRoomAt(room *egressRoom, now time.Time, n int, class int) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.last.IsZero() {
		came := now.Sub(c.last).Seconds() * c.rate
		c.tokens = min(c.burst, c.tokens+came)
		c.pool = min(c.burst, c.pool+came)
	}
	c.last = now
	need := float64(n)
	shared := false
	switch class {
	case egressControl:
		c.tokens = max(c.tokens-need, -c.burst)
		c.pool = max(c.pool-need, -c.burst)
		return true
	case egressBulk:
		need += c.burst / 4 // keep a reserve for voice
		if room != nil {
			room.want = now
			shared = c.shareOutLocked(now) > 1
		}
	}
	if c.tokens < need || (shared && room.credit < float64(n)) {
		return false
	}
	c.tokens -= float64(n)
	switch {
	case class == egressVoice:
		c.pool = max(c.pool-float64(n), -c.burst)
	case shared:
		room.credit -= float64(n)
	}
	return true
}

// shareOutLocked divides the pool equally among the rooms that want to send video
// or music and returns how many there are. What a room cannot save up any more
// goes to the others. A room alone is not held to a share: the bucket is its own.
func (c *egressCap) shareOutLocked(now time.Time) int {
	wants := func(r *egressRoom) bool { return !r.want.IsZero() && now.Sub(r.want) < bulkWindow }
	n := 0
	for _, r := range c.rooms {
		if wants(r) {
			n++
		} else {
			r.credit = 0
		}
	}
	if n < 2 {
		for _, r := range c.rooms {
			r.credit = 0
		}
		c.pool = min(c.pool, 0)
		return n
	}
	limit := max(c.burst/float64(n), minBulkCredit)
	for c.pool > 1 {
		open := 0
		for _, r := range c.rooms {
			if wants(r) && r.credit < limit {
				open++
			}
		}
		if open == 0 {
			c.pool = 0 // everybody has saved up all they can
			break
		}
		part := c.pool / float64(open)
		for _, r := range c.rooms {
			if wants(r) && r.credit < limit {
				give := min(part, limit-r.credit)
				r.credit += give
				c.pool -= give
			}
		}
	}
	return n
}
