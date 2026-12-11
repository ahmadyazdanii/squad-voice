package proto

// ReplayWindow is a sliding window over 32-bit counters (RFC 6479 style).
// It is not safe for concurrent use.
type ReplayWindow struct {
	top  uint32
	bits [ReplayWindowSize / 64]uint64
}

// ReplayWindowSize is the number of counters tracked below the highest.
const ReplayWindowSize = 1024

// Check reports whether ctr could still be accepted (without recording it).
func (w *ReplayWindow) Check(ctr uint32) bool {
	if ctr == 0 {
		return false
	}
	if ctr > w.top {
		return true
	}
	if w.top-ctr >= ReplayWindowSize {
		return false
	}
	i := ctr % ReplayWindowSize
	return w.bits[i/64]&(1<<(i%64)) == 0
}

// Commit records ctr as seen. It returns false if ctr is a replay or too old,
// and true (with newest reporting whether it is a new maximum) otherwise.
func (w *ReplayWindow) Commit(ctr uint32) (ok, newest bool) {
	if !w.Check(ctr) {
		return false, false
	}
	if ctr > w.top {
		delta := ctr - w.top
		if delta >= ReplayWindowSize {
			w.bits = [ReplayWindowSize / 64]uint64{}
		} else {
			for k := uint32(1); k <= delta; k++ {
				i := (w.top + k) % ReplayWindowSize
				w.bits[i/64] &^= 1 << (i % 64)
			}
		}
		w.top = ctr
		newest = true
	}
	i := ctr % ReplayWindowSize
	w.bits[i/64] |= 1 << (i % 64)
	return true, newest
}
