package audio

import "sync"

// RefPairer pairs the loopback capture (the echo canceller's reference) with
// the microphone. The loopback thread writes reference samples whenever it has
// some (Write); the microphone thread asks, once per microphone frame, for the
// 960 reference samples of the same 20 ms (Take).
//
// Both streams run on their own device clocks and deliver in bursts, so the
// pairing is by sample count, not by timestamps: the reference is a ring, Take
// removes the oldest 960 samples, and the ring is kept at a target fill by
// first writing and then reading with a margin. Reference samples that are
// ahead of the microphone by the target stay in the ring, so the reference a
// frame gets is about target samples older than "now" in the loopback's own
// time; the echo canceller measures and removes that constant offset.
//
// Slow clock differences (tens of ppm) are taken out by dropping or repeating
// a single sample now and then (counted as Slips), which keeps the fill at
// the target for ever and is inaudible to the canceller, which sees a step of
// 21 microseconds. Real trouble is counted: an Underrun is a Take that found
// too little reference (it returns zeros for the rest and waits for the ring
// to refill), an Overrun is a ring that grew far beyond the target (the
// oldest samples are dropped). Both are rare and only happen when a device
// stalls.
type RefPairer struct {
	mu     sync.Mutex
	buf    []float32
	r, w   uint64 // read and write positions (samples since start)
	target int
	live   bool
	primed bool
	lost   bool // the ring was full and the oldest samples were dropped by Write

	underruns, overruns, slips uint64
}

const (
	// RefTarget is the default number of reference samples kept in the ring
	// after a Take (20 ms): the margin that absorbs scheduling jitter of the
	// two threads.
	RefTarget = 960
	// refDeadband is how far the fill may stray from the target before single
	// samples are dropped or repeated.
	refDeadband = 480
	// refSlack is how far beyond the target (plus the frame) the ring may grow
	// before the oldest samples are discarded as an overrun.
	refSlack = 4800
	refCap   = 1 << 15
)

// PairStats are the counters of a RefPairer.
type PairStats struct {
	Underruns uint64 // Takes that found too little reference
	Overruns  uint64 // times the ring overflowed and old reference was dropped
	Slips     uint64 // single samples dropped or repeated to follow the clock difference
	Fill      int    // reference samples in the ring now
	Live      bool
}

// NewRefPairer returns a pairer that keeps target samples (RefTarget if zero or
// negative) of reference in hand. It starts not live: Take returns zeros.
func NewRefPairer(target int) *RefPairer {
	if target <= 0 {
		target = RefTarget
	}
	return &RefPairer{buf: make([]float32, refCap), target: target}
}

func (p *RefPairer) fill() int { return int(p.w - p.r) }

// SetLive says whether the loopback is delivering. While it is not, Take
// returns zeros and nothing is counted; going live starts from an empty ring.
func (p *RefPairer) SetLive(live bool) {
	p.mu.Lock()
	if live != p.live {
		p.live = live
		p.r, p.w = 0, 0
		p.primed, p.lost = false, false
	}
	p.mu.Unlock()
}

// Reset empties the ring and forgets that it was primed (the counters stay).
func (p *RefPairer) Reset() {
	p.mu.Lock()
	p.r, p.w = 0, 0
	p.primed, p.lost = false, false
	p.mu.Unlock()
}

// Write appends reference samples. It is called by the loopback thread.
func (p *RefPairer) Write(x []float32) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.live {
		return
	}
	if len(x) > refCap-FrameSamples {
		x = x[len(x)-(refCap-FrameSamples):]
		p.r = p.w // all of the old content is older than what is kept
		p.lost = true
	}
	for _, v := range x {
		p.buf[p.w%refCap] = v
		p.w++
	}
	// Never overwrite what is unread: when full, drop the oldest. Take counts
	// it (once per episode) and then trims the ring to the target.
	if f := p.fill(); f > refCap-FrameSamples {
		p.r = p.w - (refCap - FrameSamples)
		p.lost = true
	}
}

// Take fills dst (FrameSamples long) with the reference of the microphone
// frame that has just arrived. It is called by the microphone thread, does not
// allocate and holds its lock for a few microseconds.
func (p *RefPairer) Take(dst []float32) {
	n := len(dst)
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.live {
		clear(dst)
		return
	}
	need := n + p.target
	if !p.primed {
		// Wait for a full frame plus the margin; if far more than that has
		// piled up (the thread started late), skip the oldest.
		if p.fill() < need {
			clear(dst)
			return
		}
		p.primed = true
		if f := p.fill(); f > need {
			p.r += uint64(f - need)
		}
	}
	if f := p.fill(); f > need+refSlack || p.lost {
		if f > need {
			p.r += uint64(f - need)
		}
		p.overruns++
		p.lost = false
	}
	if p.fill() < n {
		// Underrun: what there is, then zeros; refill before going on.
		k := p.fill()
		for i := 0; i < k; i++ {
			dst[i] = p.buf[(p.r+uint64(i))%refCap]
		}
		clear(dst[k:])
		p.r = p.w
		p.primed = false
		p.underruns++
		return
	}
	// Clock difference: with the fill far from the target after this frame,
	// read one sample more or less than the frame holds.
	skip, dup := 0, false
	switch after := p.fill() - n; {
	case after > p.target+refDeadband:
		skip = 1
	case after < p.target-refDeadband:
		dup = true
	}
	mid := n / 2
	src := p.r
	for i := 0; i < n; i++ {
		if skip == 1 && i == mid {
			src++ // drop one sample
			p.slips++
		}
		dst[i] = p.buf[src%refCap]
		if dup && i == mid {
			p.slips++ // repeat one sample
			continue
		}
		src++
	}
	p.r = src
}

// Ready reports that the loopback is delivering and a frame can be paired: it
// is live and the ring holds what Take needs (false before the first frames
// arrived and after an underrun, until the ring has refilled).
func (p *RefPairer) Ready() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.live && p.primed
}

// Stats returns the counters.
func (p *RefPairer) Stats() PairStats {
	p.mu.Lock()
	defer p.mu.Unlock()
	return PairStats{Underruns: p.underruns, Overruns: p.overruns, Slips: p.slips, Fill: p.fill(), Live: p.live}
}
