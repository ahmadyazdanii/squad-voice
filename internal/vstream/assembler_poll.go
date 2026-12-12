package vstream

import "time"

// wanted reports whether repairing seq still helps decoding. While waiting
// for a keyframe only the packets of keyframes in flight matter.
func (a *Assembler) wanted(seq int64) bool {
	if !a.needKey {
		return true
	}
	for _, f := range a.frames {
		if f.key && seq >= f.base && seq <= f.end() {
			return true
		}
	}
	return false
}

// giveUpEntry abandons missing[i]: the frame containing it is lost and the
// decoding chain breaks.
func (a *Assembler) giveUpEntry(i int) {
	seq := a.missing[i].seq
	if a.wanted(seq) {
		for _, f := range a.frames {
			if seq >= f.base && seq <= f.end() {
				f.dead = true
			}
		}
		a.breakChain()
		a.c.lostPackets++
	}
	a.missing = append(a.missing[:i], a.missing[i+1:]...)
}

func (a *Assembler) keyInFlight(now time.Time) bool {
	for _, f := range a.frames {
		if f.key && !a.isDead(f, now) {
			return true
		}
	}
	return false
}

// Poll runs the timers: it returns the NACKs that are due, abandons packets
// and frames whose repair deadline has passed, and tells whether a keyframe
// should be requested. Call it regularly, for example every 5-10 ms while
// packets are missing and at least every 100 ms otherwise.
//
// A packet is NACKed NackGrace after the gap was noticed, NACKed once more
// after max(1.5*RTT, 40 ms) and given up after max(3*RTT, 150 ms) plus a
// jitter allowance. Giving up breaks the decoding chain; keyframe requests are
// repeated every KeyframeInterval until a keyframe is delivered.
func (a *Assembler) Poll(now time.Time) Feedback {
	a.recycle()
	a.out = a.out[:0]
	a.nacks = a.nacks[:0]
	a.gaveUp = a.gaveUp[:0]
	giveUp, renack := a.giveUpDelay(), a.renackDelay()
	for i := 0; i < len(a.missing); {
		m := &a.missing[i]
		age := now.Sub(m.detected)
		if age >= giveUp {
			a.giveUpEntry(i)
			continue
		}
		if age >= NackGrace {
			if !m.counted {
				m.counted = true
				a.win.lose(now, 1)
			}
			if len(a.nacks) < MaxNacks && a.wanted(m.seq) {
				switch {
				case m.nacks == 0:
					m.nacks, m.nack1 = 1, now
					a.nacks = append(a.nacks, uint16(m.seq))
				case m.nacks == 1 && now.Sub(m.nack1) >= renack:
					m.nacks = 2
					a.nacks = append(a.nacks, uint16(m.seq))
				}
			}
		}
		i++
	}
	a.advance(now)
	fb := Feedback{Nacks: a.nacks, GaveUp: a.gaveUp}
	if a.needKey && !a.keyInFlight(now) &&
		(!a.keyAsked || now.Sub(a.lastKeyReq) >= KeyframeInterval) {
		a.keyAsked, a.lastKeyReq = true, now
		fb.KeyframeRequest = true
	}
	return fb
}
