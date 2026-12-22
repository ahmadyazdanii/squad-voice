// Package aec is an acoustic echo canceller for 48 kHz mono audio in frames
// of 20 ms (960 samples).
//
// It removes from the microphone signal what the loudspeakers played, using a
// reference signal (a loopback capture of the render device) that arrives with
// an unknown, slowly drifting delay. The stages are:
//
//  1. a delay estimator (GCC-PHAT) and drift tracker that align the reference
//     to the microphone to within a few milliseconds, resampling it when the
//     two capture clocks run at different speeds (delay.go);
//  2. a linear canceller, a multi-delay block frequency domain adaptive filter
//     with a foreground and a background filter and a learning rate derived
//     from the estimated residual echo, so that it needs no separate
//     double-talk detector (mdf.go);
//  3. an optional residual echo suppressor, a frequency domain gain that
//     attenuates what the linear filter left (res.go).
//
// The linear canceller follows the Speex echo canceller (speexdsp mdf.c,
// BSD-3-Clause, Copyright 2003-2008 Jean-Marc Valin, Xiph.Org Foundation;
// J.-M. Valin, "On Adjusting the Learning Rate in Frequency Domain Echo
// Cancellation With Double-Talk", IEEE Trans. ASLP 15(3), 2007). The code is
// written from the published description; see THIRD_PARTY_LICENSES.txt.
//
// A Canceller is not safe for concurrent use. Process does not allocate.
package aec

import (
	"math"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// SampleRate is the only supported sample rate.
	SampleRate = 48000
	// FrameSize is the number of samples per Process call (20 ms).
	FrameSize = 960

	refRingLen       = 1 << 16
	pcmScale         = 32768.0
	leadTarget       = 480.0 // where the direct echo path should sit in the filter (samples)
	leadTol          = 360.0 // re-align when it is further away than this
	estEvery         = 12    // frames between delay estimates (0.24 s)
	estEveryUnlocked = 4     // and while no delay is locked (0.08 s)
	warmFrames       = 60    // frames of reference activity (1.2 s) of the warm-up
	// warmNoEcho is how many frames of reference activity (0.6 s) end the
	// warm-up early when no delay has been found by then and the filter has
	// shown nothing: an echo of the reference correlates with it and is found
	// within half a second, so a reference the microphone does not follow (a
	// headset, with the cancellation on) is not treated as echo for longer.
	warmNoEcho = 30
	// warmExtra is how many frames of reference activity (1.5 s) the warm-up may
	// be prolonged by while the coupling of the microphone to the reference is
	// likely but not proven (see coupling.go).
	warmExtra  = 75
	slowBlocks = 100    // active blocks after a reset in which the residual model learns fast
	dcRadius   = 0.9997 // DC notch, corner about 2 Hz: negligible phase shift in speech
)

// Config selects the canceller's size and features. The zero value of every
// field means "default".
type Config struct {
	// TailMs is the length of the adaptive filter in milliseconds: how much of
	// the room's echo tail (after the aligned direct path) it can cancel.
	// Rounded up to blocks of 10 ms. Default 200, maximum 1000.
	TailMs int
	// MaxDelayMs is the largest delay between reference and microphone the
	// estimator searches for. Default 400, maximum 500.
	MaxDelayMs int
	// NoSuppressor disables the residual echo suppressor (the linear canceller
	// and the output guard remain; the output is delayed by 10 ms either way).
	NoSuppressor bool
	// AsyncDelay runs the delay estimator (about 2 ms of CPU every 0.24 s) on
	// a worker goroutine instead of in the Process call that is due: Process
	// hands it a copy of the last 2 s of decimated audio and applies the
	// result at a later call. Process stays allocation free and takes a few
	// tens of microseconds longer on that call at most. The result depends on
	// the scheduler (when the worker finishes), so output is not reproducible
	// from run to run; tests that need that leave this off or call Flush after
	// every frame. Close must be called when the canceller is no longer used.
	AsyncDelay bool
}

// Stats is a snapshot of the canceller's internal estimates.
type Stats struct {
	// DelayMs is the current estimate of the delay of the microphone behind
	// the reference (0 until DelayLocked).
	DelayMs float64
	// DelayLocked reports that the delay estimator has found a stable delay.
	DelayLocked bool
	// DriftPPM is the estimated clock difference between the reference and the
	// microphone; the reference is resampled by this much.
	DriftPPM float64
	// ERLE is the recent echo return loss enhancement in dB (microphone power
	// over output power of the linear stage, measured while the reference is
	// active; it includes near-end speech and noise, so it reads low during
	// double-talk).
	ERLE float64
	// Converged is true when ERLE is at least 10 dB.
	Converged bool
	// DoubleTalk is true when the output holds clearly more than the expected
	// residual echo, i.e. a near-end talker is probably active.
	DoubleTalk bool
	// RefDB is the recent level of the reference in dBFS (-100 when silent).
	RefDB float64
	// ReductionDB is how much quieter the output was than the microphone, in
	// dB, over the recent frames in which only the far end was heard (the
	// suppressor included; 0 until there were such frames).
	ReductionDB float64
	// Evidence reports that the microphone is known to hold an echo of the
	// reference (the filter made a difference, or the levels follow each other).
	Evidence bool
	// EchoOnly says that, in the last frame, the far end was audible and the
	// output holds no near-end speech: whatever is left in the output is
	// residual echo and must not open a voice gate. It is also set while the
	// canceller is warming up (see Warm) and has no evidence of an echo yet.
	EchoOnly bool
	// Coupled reports that the microphone's level follows the reference's (see
	// coupling.go), CouplingR is the correlation of the two levels at the best
	// lag (0 while there is not enough to judge).
	Coupled   bool
	CouplingR float64
}

type chanState struct {
	x1, y1 float64 // DC notch
	p1     float64 // pre-emphasis
}

// Canceller removes echo from a microphone stream. Create it with New.
type Canceller struct {
	cfg  Config
	d    *dsp
	m    *mdf
	r    *res
	maxL int

	ring   [refRingLen]float32
	rCount int     // reference samples received
	mCount int     // microphone samples processed
	rp     float64 // reference read position for the next block
	rate   float64 // reference samples per microphone sample (1 - drift)

	micF, refF chanState
	deemph     float64

	micDec, refDec decimator
	est            *estimator
	trk            tracker
	frames         int

	dBlk, xBlk, eBlk, yBlk, oBlk [blockLen]float32
	tmpBlk                       [blockLen]float32
	refS                         [FrameSize]float32
	micE                         float64 // energy of the previous microphone block (the output's)
	refDB, redD, redO, redDB     float64
	micFrameE                    float64
	refHang                      int
	warm                         int  // frames of reference activity left in which an unproven echo is assumed
	warmOn                       bool // the warm-up is armed and not over
	warmAct                      int  // frames of reference activity since Warm
	echoOnly                     bool
	noGuard                      bool // tests only: fault injection
	cp                           coupling

	// Asynchronous delay estimation (Config.AsyncDelay).
	async  bool
	aest   *estimator // the worker's own, so that a sync fallback never races
	job    *delayJob
	jobs   chan struct{}
	busy   atomic.Bool
	resMu  sync.Mutex
	res    delayResult
	haveR  bool
	gen    uint64 // guarded by resMu
	closed bool
}

// delayJob is the snapshot the worker analyses; the audio thread does not
// touch it while busy is set.
type delayJob struct {
	mic, ref decimator
	maxL     int
	gen      uint64
}

type delayResult struct {
	d, tMid float64
	ok      bool
}

// New returns a canceller.
func New(cfg Config) *Canceller {
	if cfg.TailMs <= 0 {
		cfg.TailMs = 200
	}
	if cfg.TailMs > 1000 {
		cfg.TailMs = 1000
	}
	if cfg.MaxDelayMs <= 0 {
		cfg.MaxDelayMs = 400
	}
	if cfg.MaxDelayMs > 500 {
		cfg.MaxDelayMs = 500
	}
	k := (cfg.TailMs + 9) / 10
	c := &Canceller{cfg: cfg, d: newDSP(), est: newEstimator()}
	if cfg.AsyncDelay {
		c.async = true
		c.aest = newEstimator()
		c.job = new(delayJob)
		c.jobs = make(chan struct{}, 1)
		go c.worker(c.jobs)
	}
	c.m = newMDF(c.d, k)
	c.r = newRes(c.d)
	c.r.off = cfg.NoSuppressor
	c.maxL = cfg.MaxDelayMs * 8
	c.Reset()
	return c
}

// Latency is the number of samples by which the output lags the microphone
// input: always 480 (10 ms), the delay of the output guard (see res.go), which
// runs with and without the residual echo suppressor.
func (c *Canceller) Latency() int {
	return blockLen
}

// EchoOnly reports Stats().EchoOnly without the rest.
func (c *Canceller) EchoOnly() bool { return c.echoOnly }

// Warm arms the warm-up: during the next warmFrames frames in which the
// reference is audible and no echo has been proven yet, EchoOnly is set
// whatever the microphone holds. It is for the moment the output has just
// switched to loudspeakers, when the first second of an echo cannot be told
// from near-end speech.
func (c *Canceller) Warm() { c.warm, c.warmAct, c.warmOn = warmFrames, 0, true }

// Reset forgets the delay, the filters and all statistics.
func (c *Canceller) Reset() {
	c.resMu.Lock()
	c.gen++ // an estimate still being computed belongs to the old signal
	c.haveR = false
	c.resMu.Unlock()
	c.m.reset()
	if c.r != nil {
		c.r.reset()
	}
	clear(c.ring[:])
	c.rCount, c.mCount = 0, 0
	c.rp = 0
	c.rate = 1
	c.micF, c.refF, c.deemph = chanState{}, chanState{}, 0
	c.micDec.reset()
	c.refDec.reset()
	c.trk.reset()
	c.frames = 0
	c.micE = 0
	c.refDB, c.redD, c.redO, c.redDB = -100, 0, 0, 0
	c.warm, c.warmAct, c.refHang, c.warmOn = 0, 0, 0, false
	c.cp.reset()
	c.echoOnly = false
}

// Stats returns the current estimates.
func (c *Canceller) Stats() Stats {
	s := Stats{ERLE: c.m.erleDB, DoubleTalk: c.m.dt, RefDB: c.refDB, ReductionDB: c.redDB, Evidence: c.echoEvidence(), EchoOnly: c.echoOnly, Coupled: c.cp.on, CouplingR: c.cp.R}
	s.Converged = c.m.activeBlocks > 8 && c.m.erleDB >= 10
	if c.trk.valid {
		s.DelayLocked = true
		s.DelayMs = c.trk.predict(float64(c.mCount)) * 1000 / SampleRate
		s.DriftPPM = c.trk.slope * 1e6
	}
	return s
}

func sane(v float32) float32 {
	if v != v {
		return 0
	}
	if v > 16 {
		return 16
	}
	if v < -16 {
		return -16
	}
	return v
}

// Process cancels the echo in one frame. mic is the microphone signal and ref
// the reference captured during the same 20 ms (what the render device played
// while those microphone samples were recorded); both must hold FrameSize
// samples in [-1, 1]. The result is written to out, which may be the same
// slice as mic. The output lags the input by Latency() samples. A frame of
// the wrong size is passed through unchanged. Not-a-number and out of range
// inputs are tolerated; the output is always finite and within [-1, 1].
func (c *Canceller) Process(mic, ref, out []float32) {
	if len(mic) != FrameSize || len(ref) != FrameSize || len(out) < FrameSize {
		if len(out) > 0 {
			copy(out, mic)
		}
		return
	}
	c.micFrameE = 0
	// Reference into the ring and the delay estimator's decimators. The
	// microphone is copied block by block below (out may alias mic).
	for i, v := range ref {
		v = sane(v)
		c.refS[i] = v
		c.ring[(c.rCount+i)&(refRingLen-1)] = v
	}
	c.rCount += FrameSize
	c.refDec.push(c.refS[:])
	for b := 0; b < 2; b++ {
		mb := mic[b*blockLen : (b+1)*blockLen]
		micE := 0.0
		for _, v := range mb {
			v = sane(v)
			micE += float64(v) * float64(v)
		}
		c.micFrameE += micE
		c.prepMic(mb, c.dBlk[:])
		c.micDec.push(mb) // before out, which may alias mic, is written
		c.alignedRef(c.tmpBlk[:])
		c.prepRef(c.tmpBlk[:], c.xBlk[:])
		c.m.block(c.dBlk[:], c.xBlk[:], c.eBlk[:], c.yBlk[:])
		if e := energy32(c.eBlk[:]); e != e || e > 1e30 {
			// Numerical breakdown (not expected, even for extreme input): start over.
			c.m.reset()
			if c.r != nil {
				c.r.reset()
			}
			copy(c.eBlk[:], c.dBlk[:])
			clear(c.yBlk[:])
		}
		o := c.eBlk[:]
		lam := 0.0
		if !c.cfg.NoSuppressor && c.m.activeBlocks > 0 && c.m.sxxSm > activeSxx*blockLen {
			lam = c.m.lam
		}
		c.r.block(c.eBlk[:], c.yBlk[:], c.xBlk[:], lam, c.dBlk[:], !c.trk.valid || c.m.activeBlocks < slowBlocks, c.echoEvidence(), c.oBlk[:])
		o = c.oBlk[:]
		dst := out[b*blockLen : (b+1)*blockLen]
		eo0 := 0.0
		for n := range dst {
			v := float64(o[n]) + preemph*c.deemph
			c.deemph = v
			f := float32(v / pcmScale)
			if f > 1 {
				f = 1
			} else if f < -1 {
				f = -1
			}
			if f != f {
				f = 0
				c.deemph = 0
			}
			dst[n] = f
			eo0 += float64(f) * float64(f)
		}
		// Time domain guard: the block (which belongs to the microphone block
		// before this one) may not hold more energy than that microphone block.
		if eo0 > c.micE && !c.noGuard {
			g := float32(math.Sqrt(c.micE / eo0))
			for n := range dst {
				dst[n] *= g
			}
		}
		c.micE = micE
		c.mCount += blockLen
		c.rp += blockLen * c.rate
	}
	c.frames++
	c.updateDelay()
	c.frameStats(mic, out)
}

// frameStats updates the per-frame figures behind Stats. mic must still hold
// the input (out is a different slice) or the call is made with the same slice
// (then the reduction reads 0 dB, which only costs the statistic).
func (c *Canceller) frameStats(_, out []float32) {
	var rp, op float64
	for _, v := range c.refS {
		rp += float64(v) * float64(v)
	}
	for _, v := range out[:FrameSize] {
		op += float64(v) * float64(v)
	}
	rdb := 10 * math.Log10(rp/FrameSize+1e-10)
	c.refDB += 0.5 * (rdb - c.refDB)
	c.cp.push(10*math.Log10(c.micFrameE/FrameSize+1e-10), rdb)
	refAudible := rdb > -70
	far := c.r.farActive && !c.r.nearEnd
	hold := false
	if refAudible {
		// The echo outlasts the reference by the room's tail and by the delay of
		// the path (a wireless speaker can add 300 ms).
		c.refHang = 15
		if c.trk.valid {
			c.refHang += int(math.Max(0, math.Min(c.trk.predict(float64(c.mCount))*50/SampleRate, 25)))
		}
	} else if c.refHang > 0 {
		c.refHang--
	}
	if c.warmOn && c.refHang > 0 {
		// The warm-up is over after warmFrames frames of reference activity, or
		// earlier when nothing of the reference is in the microphone; it goes on
		// (for warmExtra frames at most) while the levels look coupled but the
		// coupling is not proven yet.
		pending := !c.cp.on && c.cp.R >= couplingPending && c.warmAct < warmFrames+warmExtra
		if refAudible {
			c.warmAct++
			if c.warm > 0 {
				c.warm--
			}
			if c.warmAct >= warmNoEcho && !c.trk.valid && !c.echoEvidence() && !pending {
				c.warm = 0 // nothing of the reference is in the microphone
			}
		}
		if c.warm == 0 && !pending {
			c.warmOn = false
		}
		hold = c.warmOn && !c.echoEvidence()
	}
	// The microphone follows the reference's level but the filter has not
	// learned the path (misaligned, jittering or distorted beyond what a linear
	// filter can show): the echo is there and nothing else can be told about the
	// output, so it does not open the gate either.
	coupled := c.cp.on && c.refHang > 0 && !c.linearEvidence()
	c.echoOnly = far || hold || coupled
	if far {
		c.redD = 0.9*c.redD + 0.1*c.micFrameE
		c.redO = 0.9*c.redO + 0.1*op
		if c.redD > 0 {
			c.redDB = math.Max(0, math.Min(60, 10*math.Log10((c.redD+1e-12)/(c.redO+1e-12))))
		}
	}
}

// prepMic scales, DC-notches and pre-emphasizes one block of the microphone.
func (c *Canceller) prepMic(in, out []float32) {
	filterBlock(&c.micF, in, out, true)
}

func (c *Canceller) prepRef(in, out []float32) {
	filterBlock(&c.refF, in, out, false)
}

func filterBlock(s *chanState, in, out []float32, sanitize bool) {
	for n, v := range in {
		if sanitize {
			v = sane(v)
		}
		x := float64(v) * pcmScale
		y := x - s.x1 + dcRadius*s.y1
		s.x1, s.y1 = x, y
		out[n] = float32(y - preemph*s.p1)
		s.p1 = y
	}
}

// echoEvidence says that the microphone does hold an echo of the reference:
// the linear filter has made a difference (3 dB), or the microphone's level
// follows the reference's (coupling.go), which needs no filter at all.
func (c *Canceller) echoEvidence() bool {
	return c.linearEvidence() || c.cp.on
}

// linearEvidence is the part of the evidence that the filter provides.
func (c *Canceller) linearEvidence() bool {
	return c.m.activeBlocks > 8 && c.m.erleHold >= 3
}

func (c *Canceller) get(i int) float32 {
	if i >= c.rCount {
		i = c.rCount - 1
	}
	if i < 0 || i < c.rCount-refRingLen+8 {
		return 0
	}
	return c.ring[i&(refRingLen-1)]
}

// alignedRef reads one block of the reference at the current alignment,
// interpolating when the clocks are not in sync.
func (c *Canceller) alignedRef(dst []float32) {
	pos := c.rp
	for n := range dst {
		i0 := int(math.Floor(pos))
		t := float32(pos - float64(i0))
		if t < 1e-6 {
			dst[n] = c.get(i0)
		} else {
			ym, y0, y1, y2 := c.get(i0-1), c.get(i0), c.get(i0+1), c.get(i0+2)
			dst[n] = -t*(t-1)*(t-2)/6*ym + (t+1)*(t-1)*(t-2)/2*y0 - (t+1)*t*(t-2)/2*y1 + (t+1)*t*(t-1)/6*y2
		}
		pos += c.rate
	}
}

// updateDelay runs the delay estimator every estEvery frames (it has been fed
// by Process) and updates the delay model and the alignment. With AsyncDelay
// the estimate is made by the worker and applied at the first call after it
// is done.
func (c *Canceller) updateDelay() {
	if c.async {
		c.resMu.Lock()
		r, have := c.res, c.haveR
		c.haveR = false
		c.resMu.Unlock()
		if have && r.ok {
			c.applyDelay(r.d, r.tMid)
		}
		if c.frames%c.estPeriod() == 0 {
			c.startJob()
		}
		return
	}
	if c.frames%c.estPeriod() != 0 {
		return
	}
	d, _, tMid, ok := c.est.estimate(&c.micDec, &c.refDec, c.maxL)
	if ok {
		c.applyDelay(d, tMid)
	}
}

// estPeriod is how many frames lie between delay estimates: more often while
// no delay is locked.
func (c *Canceller) estPeriod() int {
	if c.trk.valid {
		return estEvery
	}
	return estEveryUnlocked
}

// applyDelay folds one delay estimate into the model and realigns.
func (c *Canceller) applyDelay(d, tMid float64) {
	was := c.trk.valid
	jump := c.trk.add(tMid, d) && was // the first lock is not a jump of an established delay
	if !c.trk.valid {
		return
	}
	c.rate = 1 - c.trk.slope
	now := float64(c.mCount)
	lead := c.trk.predict(now) - (now - c.rp)
	dev := lead - leadTarget
	if math.Abs(dev) <= leadTol && !jump {
		return
	}
	k := int(math.Round(dev / blockLen))
	if k == 0 {
		return
	}
	c.realign(k, jump)
}

// startJob copies what the estimator needs and wakes the worker. If the
// worker is still busy the estimate is skipped (the next one comes in 0.24 s).
func (c *Canceller) startJob() {
	if c.busy.Load() {
		return
	}
	j := c.job
	seg := gccSeg
	if c.micDec.n < gccSeg+gccMaxLag {
		seg = min(c.micDec.n, gccSeg)
	}
	from := max(0, c.micDec.n-max(seg, 0)-gccMaxLag)
	j.mic.copyWindow(&c.micDec, from)
	j.ref.copyWindow(&c.refDec, from)
	j.maxL = c.maxL
	c.resMu.Lock()
	j.gen = c.gen
	c.resMu.Unlock()
	c.busy.Store(true)
	select {
	case c.jobs <- struct{}{}:
	default: // cannot happen: busy was false
		c.busy.Store(false)
	}
}

func (c *Canceller) worker(jobs chan struct{}) {
	for range jobs {
		j := c.job
		d, _, tMid, ok := c.aest.estimate(&j.mic, &j.ref, j.maxL)
		c.resMu.Lock()
		if j.gen == c.gen {
			c.res, c.haveR = delayResult{d: d, tMid: tMid, ok: ok}, true
		}
		c.resMu.Unlock()
		c.busy.Store(false)
	}
}

// Flush waits until the worker has finished the estimate it is working on, if
// any; the result is applied by the next Process call. It exists for tests
// that want AsyncDelay to behave reproducibly, and is a no-op without it.
func (c *Canceller) Flush() {
	for c.busy.Load() {
		runtime.Gosched()
		time.Sleep(20 * time.Microsecond)
	}
}

// Close stops the worker of AsyncDelay. The canceller stays usable and
// estimates the delay synchronously afterwards. Close must not be called
// concurrently with Process.
func (c *Canceller) Close() {
	if !c.async || c.closed {
		return
	}
	c.closed = true
	c.async = false
	c.Flush()
	close(c.jobs)
}

// realign moves the reference alignment by k blocks (k > 0: read older
// reference, the echo path in the filter moves k blocks earlier). If the
// delay itself jumped, the old filter is useless and is cleared; otherwise
// (first lock, correction of the estimate) the filter weights move with the
// path.
func (c *Canceller) realign(k int, jump bool) {
	c.rp -= float64(k * blockLen)
	if jump {
		c.m.resetFilters()
	} else {
		c.m.shiftFilters(k)
	}
	// Rebuild the reference history of the filter at the new alignment.
	K := c.m.k
	save := c.rp
	c.rp -= float64(K * blockLen)
	c.refF = chanState{}
	for j := 0; j < K; j++ {
		c.alignedRef(c.tmpBlk[:])
		c.prepRef(c.tmpBlk[:], c.xBlk[:])
		c.m.pushRef(c.xBlk[:])
		c.rp += blockLen * c.rate
	}
	c.rp = save
}

func energy32(x []float32) float64 {
	var s float64
	for _, v := range x {
		s += float64(v) * float64(v)
	}
	return s
}
