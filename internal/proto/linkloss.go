package proto

// LossWindow is the span, in seconds, over which LossMeter measures.
const LossWindow = 15

// LossMinSample is the number of expected packets below which LossMeter does
// not report a figure.
const LossMinSample = 10

// maxAdvance bounds what one counter jump adds to the expected count, so a
// huge gap cannot overflow the sums.
const maxAdvance = 1 << 16

// LossMeter measures the loss of one direction of a session from the AEAD
// packet counter. The sender increments the counter for every datagram it
// seals (voice, ping, roster, anything), so the advance of the highest counter
// is the number of datagrams sent and the number accepted is the number
// received. Late and reordered datagrams are not loss: they raise "received"
// when they arrive without raising "expected" a second time.
//
// The figures are kept in one-second buckets over the last LossWindow
// seconds. It is not safe for concurrent use and never allocates. A new
// session starts a new meter.
type LossMeter struct {
	started bool
	top     uint32
	cur     int64 // second of the newest bucket
	exp     [LossWindow]uint32
	rec     [LossWindow]uint32
}

func (m *LossMeter) rotate(sec int64) {
	if sec <= m.cur {
		return
	}
	if sec-m.cur >= LossWindow {
		m.exp, m.rec = [LossWindow]uint32{}, [LossWindow]uint32{}
	} else {
		for s := m.cur + 1; s <= sec; s++ {
			i := s % LossWindow
			m.exp[i], m.rec[i] = 0, 0
		}
	}
	m.cur = sec
}

// Observe records one accepted datagram with counter ctr at time nowNs (unix
// nanoseconds). Replays must have been rejected before.
func (m *LossMeter) Observe(ctr uint32, nowNs int64) {
	sec := nowNs / 1e9
	if !m.started {
		m.started, m.top, m.cur = true, ctr, sec
		i := sec % LossWindow
		m.exp[i], m.rec[i] = 1, 1
		return
	}
	m.rotate(sec)
	i := m.cur % LossWindow
	m.rec[i]++
	if d := ctr - m.top; d != 0 && int32(d) > 0 {
		m.top = ctr
		m.exp[i] += min(d, maxAdvance)
	}
}

// Percent returns the loss over the window in percent. ok is false while
// fewer than LossMinSample packets were expected in the window.
func (m *LossMeter) Percent(nowNs int64) (pct int, ok bool) {
	if !m.started {
		return 0, false
	}
	m.rotate(nowNs / 1e9)
	var e, r uint64
	for i := range m.exp {
		e += uint64(m.exp[i])
		r += uint64(m.rec[i])
	}
	if e < LossMinSample {
		return 0, false
	}
	if r >= e {
		return 0, true
	}
	return int((e-r)*100+e/2) / int(e), true
}
