package vstream

import (
	"sort"
	"time"
)

// breakChain records that the decoding chain is broken: nothing but a
// keyframe may be delivered until the next keyframe has been completed.
func (a *Assembler) breakChain() {
	if !a.needKey {
		a.needKey = true
		a.c.chainBreaks++
	}
}

func (a *Assembler) frameTimeout() time.Duration {
	return a.giveUpDelay() + 100*time.Millisecond
}

func (a *Assembler) isDead(f *frame, now time.Time) bool {
	return f.dead || now.Sub(f.last) >= a.frameTimeout()
}

// firstCompleteKey returns the index of the oldest completed keyframe in
// flight, or -1.
func (a *Assembler) firstCompleteKey() int {
	for i, f := range a.frames {
		if f.complete && f.key {
			return i
		}
	}
	return -1
}

// pendingGap reports whether packets between two sequence numbers (both
// exclusive) are still being repaired.
func (a *Assembler) pendingGap(lo, hi int64) bool {
	i := sort.Search(len(a.missing), func(i int) bool { return a.missing[i].seq > lo })
	return i < len(a.missing) && a.missing[i].seq < hi
}

// deliver hands frames[i] to the caller.
func (a *Assembler) deliver(i int, now time.Time) {
	f := a.frames[i]
	a.out = append(a.out, Frame{Num: uint16(f.num), Key: f.key, TS: f.ts, Data: f.buf[:f.size]})
	a.floor = f.num
	a.floorEnd = f.end()
	if f.key {
		a.needKey = false
		a.c.keyframes++
	}
	a.dropMissingBelow(f.base)
	a.c.framesOut++
	a.win.frame(now)
	a.removeAt(i, true)
}

func (a *Assembler) dropMissingBelow(seq int64) {
	i := a.missIndex(seq)
	if i > 0 {
		a.missing = append(a.missing[:0], a.missing[i:]...)
	}
}

// discard throws frames[i] away. With report the frame number is listed in
// the next Feedback.GaveUp.
func (a *Assembler) discard(i int, report bool) {
	f := a.frames[i]
	a.floor = max(a.floor, f.num)
	a.dropMissing(f.base, f.end())
	if report {
		a.c.framesLost++
		if len(a.gaveUp) < 64 {
			a.gaveUp = append(a.gaveUp, uint16(f.num))
		}
	}
	a.removeAt(i, false)
}

// advance delivers what is deliverable and discards what can no longer be
// used, until the oldest frame in flight has to wait for more packets.
func (a *Assembler) advance(now time.Time) {
	for len(a.frames) > 0 {
		f := a.frames[0]
		if f.num <= a.floor {
			a.removeAt(0, false)
			continue
		}
		if f.complete && !a.needKey && f.num == a.floor+1 {
			a.deliver(0, now)
			continue
		}
		// A completed keyframe supersedes everything before it.
		if k := a.firstCompleteKey(); k >= 0 {
			for ; k > 0; k-- {
				a.discard(0, false)
			}
			a.deliver(0, now)
			continue
		}
		dead := a.isDead(f, now)
		switch {
		case f.key:
			if !dead {
				return
			}
			a.breakChain()
			a.discard(0, true)
		case a.needKey:
			a.discard(0, dead && !f.complete)
		case f.num != a.floor+1:
			if a.pendingGap(a.floorEnd, f.base) {
				return
			}
			a.breakChain()
			a.discard(0, !f.complete)
		case dead:
			a.breakChain()
			a.discard(0, true)
		default:
			return
		}
	}
}
