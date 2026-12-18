package dsp

import (
	"math/bits"
	"time"
)

const chainFrame = 960

// AI fallback: a frame that takes longer than aiSlowFrame counts as slow; when
// aiSlowTrip of the last 16 frames were slow, or the network state failed
// aiFailTrip times in a row, the AI suppressor is bypassed (the clean signal
// is used) for aiCoolFrames frames and then restarted from a reset state.
const (
	aiSlowFrame  = 10 * time.Millisecond
	aiSlowTrip   = 8
	aiFailTrip   = 3
	aiCoolFrames = 500 // 10 s
	// aiWarmFrames is how many frames after a reset the voice probability is
	// not trusted (the network is still settling).
	aiWarmFrames = 4
)

// EchoCanceller is what the chain needs of an acoustic echo canceller (the
// aec package): it removes from mic what the reference ref (the sound the
// loudspeakers played during the same 20 ms) contributed, writing the result to
// out (which may be mic).
type EchoCanceller interface {
	Process(mic, ref, out []float32)
	Reset()
}

// echoJudge is what a canceller may add: it tells, after Process, that the
// frame holds nothing but residual echo (the far end was audible and no
// near-end speech was found), and it can be told that the output has just
// switched to loudspeakers (Warm), when an echo is assumed until it is proven.
type echoJudge interface {
	EchoOnly() bool
	Warm()
}

// CaptureChain runs the capture side: input gain -> high-pass -> echo
// canceller (when set) -> noise suppressor -> level measurement -> AGC -> gate decision. The gate level is
// measured before the AGC so the threshold is relative to the microphone
// signal and does not move with AGC gain.
type CaptureChain struct {
	InputGainDB float64
	// Noise selects the suppressor. Changing it between frames is click-free:
	// the frame of the change is a cross-fade between the old and the new
	// output.
	Noise    NoiseMode
	AutoGain bool
	// AutoSens makes the voice-activation threshold follow the noise floor
	// (see NoiseFloor). While the floor has no estimate yet, and when it is
	// off, the threshold set on Gate applies. It has no effect on push to talk.
	AutoSens bool

	HP    *HighPass
	NS    *NoiseSuppressor
	AI    *AISuppressor
	AGC   *AGC
	Gate  *Gate
	Floor *NoiseFloor
	// LevelDB is the pre-AGC level of the last processed frame, for meters.
	LevelDB float64
	// ThresholdDB is the threshold the gate used for the last frame.
	ThresholdDB float64
	// VoiceProb is the AI voice probability used for the gate on the last
	// frame, or -1 when there was none.
	VoiceProb float64
	// AIFallbacks counts how often the AI suppressor was bypassed.
	AIFallbacks int

	// echo, when set, runs after the high-pass filter; echoRef fills it with the
	// reference of the frame. The reference is not gain-adjusted.
	echo      EchoCanceller
	echoRef   func(dst []float32)
	echoReset bool
	// warmOnReset: the next reset is a new echo path (the output switched), not
	// a gap in the audio: arm the canceller's warm-up.
	warmOnReset bool
	refBuf      [chainFrame]float32
	// EchoRefReady, when set, tells whether the reference stream is delivering
	// (the loopback of the echo canceller has started). While it is not, the
	// microphone may carry echo that nothing can be subtracted from, and the
	// frames count as echo only for up to echoRefWaitFrames in a row.
	EchoRefReady func() bool
	refWait      int
	// EchoOnly is whether the last frame was taken for residual echo: it did
	// not open the gate and did not move the AGC or the noise floor.
	EchoOnly bool

	// Now returns a monotonic time in nanoseconds; tests replace it.
	Now func() int64

	gainLin   float32
	gainDBCur float64
	cur       NoiseMode // suppressor in effect for the last frame
	curValid  bool
	aiWarm    int
	aiSlow    uint16
	aiFails   int
	aiCool    int
	fade      [chainFrame]float32

	// AI mode helper state, see runAI.
	nsBuf    [chainFrame]float32
	preFloor NoiseFloor
	nsFirst  bool    // the AI input comes from the standard suppressor
	nsMix    float32 // 0 raw input, 1 standard suppressor output (while cross-fading in between)
	preLevel float64 // level of the last frame in front of the suppressors
}

func NewCaptureChain() *CaptureChain {
	t0 := time.Now()
	return &CaptureChain{HP: NewHighPass80(), NS: NewNoiseSuppressor(), AI: NewAISuppressor(), AGC: NewAGC(), Gate: NewGate(),
		Floor: &NoiseFloor{}, gainLin: 1, Noise: NoiseAI, AutoGain: true, VoiceProb: -1,
		Now: func() int64 { return int64(time.Since(t0)) }}
}

// Process runs the chain in place on one 960-sample frame. send and last come
// from the gate; when send is false the frame must not be encoded. LookBack
// then tells how many earlier frames to send first.
func (c *CaptureChain) Process(frame []float32, pttHeld bool) (send, last bool) {
	if c.InputGainDB != c.gainDBCur {
		// Every level moves with the gain; keep what the floor has learned.
		c.Floor.Shift(c.InputGainDB - c.gainDBCur)
		c.gainDBCur = c.InputGainDB
		c.gainLin = DBToLinear(c.InputGainDB)
	}
	ApplyGain(frame, c.gainLin)
	sanitize(frame)
	c.HP.Process(frame)
	echoOnly := false
	if c.echo != nil {
		echoOnly = c.cancelEcho(frame)
	}
	c.EchoOnly = echoOnly

	eff := c.Noise
	if eff == NoiseAI && c.aiCool > 0 {
		c.aiCool--
		eff = NoiseStandard
	}
	voice := c.suppress(frame, eff)
	c.VoiceProb = voice

	c.LevelDB = RMSdBFS(frame)
	if c.AutoGain {
		if echoOnly {
			c.AGC.Hold(frame)
		} else {
			c.AGC.Process(frame)
		}
	}
	if c.AutoSens && c.Gate.Mode() == GateVoice {
		if t, ok := c.Floor.Threshold(); ok {
			c.Gate.SetThreshold(t)
		}
	}
	c.ThresholdDB = c.Gate.Threshold()
	gateLevel := c.LevelDB
	if eff == NoiseAI && c.Gate.Mode() == GateVoice {
		// The network is not reliable for loud steady noise (see aiNSOnDB): it
		// can let it through in bursts, and noise level near the threshold keeps
		// an open gate open. The gate therefore also needs the input to be clearly
		// above the steady noise in front of the chain, to open and to stay open
		// (after the usual hang time).
		if fl, ok := c.preFloor.Floor(); ok && c.preLevel < fl+aiInputMarginDB {
			gateLevel = FloorDB
		}
	}
	if echoOnly {
		// What is left of an echo is no voice: it does not open the gate (a push
		// to talk key still sends the frame, which is as quiet as the suppressor
		// made it).
		gateLevel, voice = FloorDB, -1
	}
	send, last = c.Gate.UpdateVoice(gateLevel, pttHeld, voice)
	if !echoOnly {
		c.Floor.Update(c.LevelDB, c.Gate.Open())
	}
	return send, last
}

// SetEcho turns echo cancellation on (ec and ref non-nil: ref must write the 960
// reference samples of the frame being processed) or off (ec nil). Turning it
// on or off, or changing the canceller, starts it from a reset state, and the
// noise floor estimate starts over (the echo changes what it measures). With it
// off the chain is exactly what it was without the feature.
func (c *CaptureChain) SetEcho(ec EchoCanceller, ref func(dst []float32)) {
	if ec == nil || ref == nil {
		ec, ref = nil, nil
	}
	if ec == c.echo {
		c.echoRef = ref
		return
	}
	c.echo, c.echoRef, c.echoReset = ec, ref, ec != nil
	c.warmOnReset = ec != nil
	c.refWait = 0
	c.Floor.Reset(true)
}

// EchoActive reports whether the echo canceller is set.
func (c *CaptureChain) EchoActive() bool { return c.echo != nil }

// ResetEcho makes the canceller start over at the next frame (after a device
// change); no effect when it is off.
func (c *CaptureChain) ResetEcho() { c.echoReset = c.echo != nil; c.warmOnReset = c.echo != nil }

// SkipEcho is for frames that do not go through the chain while the canceller
// is set (the microphone is muted): the reference of the frame is consumed so
// that it stays in step, and the canceller starts over when the chain runs
// again, because it has missed audio.
func (c *CaptureChain) SkipEcho() {
	if c.echo == nil {
		return
	}
	c.echoRef(c.refBuf[:])
	c.echoReset = true
}

// echoRefWaitFrames is how long (1 s) frames count as echo while the reference
// stream is not there.
const echoRefWaitFrames = 50

// cancelEcho runs the canceller on the frame and reports whether the frame is
// to be taken for residual echo.
func (c *CaptureChain) cancelEcho(frame []float32) bool {
	j, _ := c.echo.(echoJudge)
	if c.echoReset {
		c.echo.Reset()
		c.echoReset = false
		if c.warmOnReset && j != nil {
			j.Warm()
		}
		c.warmOnReset = false
	}
	c.echoRef(c.refBuf[:])
	c.echo.Process(frame, c.refBuf[:], frame)
	if c.EchoRefReady != nil && !c.EchoRefReady() {
		if c.refWait < echoRefWaitFrames {
			c.refWait++
			return true
		}
		return false
	}
	c.refWait = 0
	return j != nil && j.EchoOnly()
}

// LookBack is Gate.LookBack for the last frame.
func (c *CaptureChain) LookBack() int { return c.Gate.LookBack() }

// run applies one suppressor to buf and returns the AI voice probability, or
// -1. ok is false when the AI state failed.
func (c *CaptureChain) run(mode NoiseMode, buf []float32) (voice float64, ok bool) {
	switch mode {
	case NoiseStandard:
		c.NS.Process(buf)
	case NoiseAI:
		return c.runAI(buf)
	}
	return -1, true
}

func (c *CaptureChain) enter(mode NoiseMode) {
	switch mode {
	case NoiseStandard:
		c.NS.Reset()
	case NoiseAI:
		c.NS.Reset()
		c.AI.Reset()
		c.preFloor.Reset(false)
		c.nsFirst, c.nsMix = false, 0
		c.aiWarm = aiWarmFrames
		c.aiSlow, c.aiFails = 0, 0
	}
}

// suppress applies the effective mode to frame and returns the voice
// probability to gate with, or -1.
func (c *CaptureChain) suppress(frame []float32, eff NoiseMode) float64 {
	changed := c.curValid && eff != c.cur
	if changed {
		// The noise level changes by up to 12 dB or more.
		c.Floor.Reset(true)
		// Keep the old suppressor running for this frame and cross-fade, so
		// the switch (and the different delays) cannot click.
		copy(c.fade[:], frame)
		old := c.cur
		c.enter(eff)
		c.cur = eff
		voice := c.runChecked(eff, frame)
		c.run(old, c.fade[:])
		n := float32(len(frame))
		for i := range frame {
			t := float32(i+1) / n
			frame[i] = c.fade[i]*(1-t) + frame[i]*t
		}
		return voice
	}
	if !c.curValid {
		c.enter(eff)
		c.cur, c.curValid = eff, true
	}
	return c.runChecked(eff, frame)
}

// runChecked runs the mode with the AI guards: NaN or invalid state gives the
// clean input for the frame, a slow processor switches the AI off for a while.
func (c *CaptureChain) runChecked(eff NoiseMode, frame []float32) float64 {
	if eff != NoiseAI {
		v, _ := c.run(eff, frame)
		return v
	}
	t0 := c.Now()
	v, ok := c.run(NoiseAI, frame)
	dt := c.Now() - t0
	c.aiSlow <<= 1
	if time.Duration(dt) > aiSlowFrame {
		c.aiSlow |= 1
	}
	if !ok {
		c.aiFails++
		c.aiWarm = aiWarmFrames
	} else {
		c.aiFails = 0
	}
	if c.aiFails >= aiFailTrip || bits.OnesCount16(c.aiSlow) >= aiSlowTrip {
		c.aiCool = aiCoolFrames
		c.AIFallbacks++
		c.aiFails, c.aiSlow = 0, 0
		return -1
	}
	if !ok {
		return -1
	}
	if c.aiWarm > 0 {
		c.aiWarm--
		return -1
	}
	return v
}

// sanitize replaces NaN with 0 and limits the magnitude to 8 (+18 dB over
// full scale), so that a bad sample cannot poison the recursive state of the
// filters and suppressors.
func sanitize(x []float32) {
	for i, v := range x {
		if !(v > -8 && v < 8) {
			switch {
			case v >= 8:
				x[i] = 8
			case v <= -8:
				x[i] = -8
			default:
				x[i] = 0
			}
		}
	}
}

// Loud steady noise: the network can take it for voice and pass it (white noise
// at -45 dBFS and louder, pink noise at -30 dBFS, with nothing else heard), while
// the standard suppressor takes it down by 12 dB within a second. So the AI
// input comes from the standard suppressor while the steady noise in front of
// the chain is loud (floor above aiNSOnDB, until it is below aiNSOffDB), and
// from the raw signal otherwise. The raw path is preferred: the standard
// suppressor changes the shape of clicks so that the network is less sure they
// are not voice.
const (
	aiNSOnDB  = -40.0
	aiNSOffDB = -44.0
	// aiInputMarginDB is how far above the steady input noise the gate needs the
	// input to be in AI mode.
	aiInputMarginDB = 9.0
)

// runAI is the AI mode: the standard suppressor runs on a copy all the time
// (so that it is warm), and its output replaces the AI input while nsFirst is
// set; changes are cross-faded over the frame. It returns the voice
// probability and whether the network state was valid.
func (c *CaptureChain) runAI(buf []float32) (float64, bool) {
	c.preLevel = RMSdBFS(buf)
	c.preFloor.Update(c.preLevel, c.Gate.Open())
	if fl, ok := c.preFloor.Floor(); ok {
		switch {
		case !c.nsFirst && fl > aiNSOnDB:
			c.nsFirst = true
			c.AI.Reset()
			c.aiWarm = aiWarmFrames
			c.Floor.Reset(true) // the level after the suppressors changes
		case c.nsFirst && fl < aiNSOffDB:
			c.nsFirst = false
			c.AI.Reset()
			c.aiWarm = aiWarmFrames
			c.Floor.Reset(true)
		}
	}
	copy(c.nsBuf[:], buf)
	c.NS.Process(c.nsBuf[:])
	target := float32(0)
	if c.nsFirst {
		target = 1
	}
	switch {
	case c.nsMix == target && target == 1:
		copy(buf, c.nsBuf[:])
	case c.nsMix != target:
		n := float32(len(buf))
		for i := range buf {
			t := float32(i+1) / n
			w := c.nsMix + (target-c.nsMix)*t
			buf[i] += (c.nsBuf[i] - buf[i]) * w
		}
		c.nsMix = target
	}
	return c.AI.Process(buf)
}
