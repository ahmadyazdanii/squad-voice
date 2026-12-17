package vcodec

import "time"

// Rebuilding the Media Foundation decoder is expensive (it creates COM
// objects and may allocate by what a stream announces), and a stream that
// only ever fails would make us do it for every access unit.
const (
	freeRebuilds   = 3           // rebuilds in a row, without a picture in between, that are not delayed
	rebuildBackoff = time.Second // the spacing after that
)

// rebuildLimiter lets a decoder rebuild freely while it recovers (after loss
// the next keyframe gives a picture again), but at most once per second once
// several rebuilds in a row have not produced one.
type rebuildLimiter struct {
	fails int
	last  time.Time
}

// allow reports whether a rebuild may happen now and, if so, counts it.
func (l *rebuildLimiter) allow(now time.Time) bool {
	if l.fails >= freeRebuilds && now.Sub(l.last) < rebuildBackoff {
		return false
	}
	l.fails++
	l.last = now
	return true
}

// picture records that the decoder delivered a picture: it works again.
func (l *rebuildLimiter) picture() { l.fails = 0 }
