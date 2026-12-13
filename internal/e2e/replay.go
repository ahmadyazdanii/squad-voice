package e2e

// replayWindowSize is the number of counters tracked below the highest.
const replayWindowSize = 1024

// replayWindow is a sliding window over 64-bit counters (RFC 6479 style, the
// same semantics as proto.ReplayWindow but wider). Counter 0 is never valid.
// It is not safe for concurrent use; its owners lock.
type replayWindow struct {
	top  uint64
	bits [replayWindowSize / 64]uint64
}

// check reports whether ctr could still be accepted, without recording it.
func (w *replayWindow) check(ctr uint64) bool {
	if ctr == 0 {
		return false
	}
	if ctr > w.top {
		return true
	}
	if w.top-ctr >= replayWindowSize {
		return false
	}
	i := ctr % replayWindowSize
	return w.bits[i/64]&(1<<(i%64)) == 0
}

// commit records ctr as seen; it returns false for a replay or a counter that
// is too old.
func (w *replayWindow) commit(ctr uint64) bool {
	if !w.check(ctr) {
		return false
	}
	if ctr > w.top {
		delta := ctr - w.top
		if delta >= replayWindowSize {
			w.bits = [replayWindowSize / 64]uint64{}
		} else {
			for k := uint64(1); k <= delta; k++ {
				i := (w.top + k) % replayWindowSize
				w.bits[i/64] &^= 1 << (i % 64)
			}
		}
		w.top = ctr
	}
	i := ctr % replayWindowSize
	w.bits[i/64] |= 1 << (i % 64)
	return true
}
