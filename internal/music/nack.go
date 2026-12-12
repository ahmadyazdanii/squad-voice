package music

import "time"

// NACK bookkeeping of the listener: which frames never arrived and should be
// asked for, once or twice, before the jitter buffer needs them.

const (
	maxMissing = 32
	// nackGrace waits this long for a reordered frame before asking.
	nackGrace = 12 * time.Millisecond
	// nackRetry is the wait before asking a second time.
	nackRetry = 90 * time.Millisecond
	// nackGiveUp forgets a frame that never came.
	nackGiveUp = 500 * time.Millisecond
	// maxGap is the largest jump of the sequence treated as loss; a bigger one
	// is a restart of the sequence and is not repaired.
	maxGap = 48
)

type missing struct {
	seq   uint16
	since int64 // unix nanos
	last  int64 // when it was last asked for (0: never)
	tries uint8
	used  bool
}

// gaps tracks the missing frames of one stream. It is not safe for concurrent
// use; the listener guards it.
type gaps struct {
	have bool
	high uint16
	list [maxMissing]missing
}

func (g *gaps) reset() { *g = gaps{} }

// see records the arrival of seq at now.
func (g *gaps) see(seq uint16, now int64) {
	if !g.have {
		g.have, g.high = true, seq
		return
	}
	d := int(int16(seq - g.high))
	switch {
	case d > 1 && d <= maxGap:
		for q := g.high + 1; q != seq; q++ {
			g.add(q, now)
		}
		g.high = seq
	case d > maxGap:
		for i := range g.list {
			g.list[i].used = false
		}
		g.high = seq
	case d == 1:
		g.high = seq
	default: // older: a repair, or a duplicate
		for i := range g.list {
			if g.list[i].used && g.list[i].seq == seq {
				g.list[i].used = false
			}
		}
	}
}

func (g *gaps) add(seq uint16, now int64) {
	for i := range g.list {
		if !g.list[i].used {
			g.list[i] = missing{seq: seq, since: now, used: true}
			return
		}
	}
}

// due appends the frames to ask for now to dst (at most cap(dst) of them, in
// sequence order for a given gap) and counts the asks.
func (g *gaps) due(dst []uint16, now int64) []uint16 {
	for i := range g.list {
		m := &g.list[i]
		if !m.used {
			continue
		}
		if now-m.since > int64(nackGiveUp) || m.tries >= 2 {
			m.used = false
			continue
		}
		ready := m.tries == 0 && now-m.since >= int64(nackGrace) ||
			m.tries == 1 && now-m.last >= int64(nackRetry)
		if ready && len(dst) < cap(dst) {
			dst = append(dst, m.seq)
			m.tries++
			m.last = now
		}
	}
	return dst
}

// pending counts the frames still missing.
func (g *gaps) pending() int {
	n := 0
	for i := range g.list {
		if g.list[i].used {
			n++
		}
	}
	return n
}
