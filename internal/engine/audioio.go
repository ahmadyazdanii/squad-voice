package engine

import (
	"math"
	"sync/atomic"
	"time"

	"squadvoice/internal/audio"
	"squadvoice/internal/client"
	"squadvoice/internal/codec"
	"squadvoice/internal/dsp"
	"squadvoice/internal/jitter"
)

const frameSamples = audio.FrameSamples

// MaxRemotes is the number of remote voices mixed at once.
const MaxRemotes = 16

// speakingHold keeps the speaking indicator on briefly after the last played
// frame so it does not flicker between packets.
const speakingHold = 250 * time.Millisecond

// capSettings is an immutable snapshot of what the capture thread needs. The
// capture thread applies it to its own dsp objects; no other goroutine ever
// touches them.
type capSettings struct {
	gainDB    float64
	noise     dsp.NoiseMode
	agc       bool
	ptt       bool
	threshold float64
	autoSens  bool
	quality   codec.Quality
	// echo is the echo canceller to run after the high-pass filter, or nil.
	echo dsp.EchoCanceller
}

// remote is one other user's playback state.
type remote struct {
	id      uint8
	name    atomicString
	created time.Time
	buf     *jitter.Buffer

	gain       atomic.Uint32 // float32 bits
	muted      atomic.Bool
	lastActive atomic.Int64 // unix nanoseconds of the last played frame
}

func (r *remote) setGain(g float32) { r.gain.Store(math.Float32bits(g)) }

// captureState is owned by the capture thread.
type captureState struct {
	chain *dsp.CaptureChain
	enc   *codec.Encoder
	// The mic test runs the voice through its own Opus pair so it sounds like
	// the selected quality and leaves enc and seq alone.
	testEnc     *codec.Encoder
	testDec     *codec.Decoder
	testTalking bool
	testOut     [frameSamples]float32
	applied     *capSettings
	gainLin     float32
	seq         uint16
	talking     bool
	fec         codec.FECController
	peak        float64
	pkt         [codec.MaxPacketBytes]byte
	pkt2        [codec.MaxPacketBytes]byte
	zero        [frameSamples]float32
	// take fills a frame with the echo reference; echoEp is the device epoch
	// the canceller was last restarted for.
	take   func([]float32)
	echoEp uint32
	diagN  int
	// ring keeps the last three processed frames: the gate can ask for up to
	// two frames before the one it opens on (see dsp.Gate.LookBack).
	ring    [3][frameSamples]float32
	ringPos int
	histN   int // valid frames before the current one, at most 2
}

func (c *captureState) apply(s *capSettings) {
	c.applied = s
	c.chain.InputGainDB = s.gainDB
	c.chain.Noise = s.noise
	c.chain.AutoGain = s.agc
	c.gainLin = dsp.DBToLinear(s.gainDB)
	if s.ptt {
		c.chain.Gate.SetMode(dsp.GatePTT)
	} else {
		c.chain.Gate.SetMode(dsp.GateVoice)
	}
	c.chain.Gate.SetThreshold(s.threshold)
	c.chain.AutoSens = s.autoSens
	c.chain.SetEcho(s.echo, c.take)
}

// renderState is owned by the render thread.
type renderState struct {
	mix [frameSamples]float32
	tmp [frameSamples]float32
	// Share sound: the stereo frame of one sharer and the sum of all of them.
	shTmp    [codec.MusicFrameValues]float32
	shL, shR [frameSamples]float32
	// voiceHeard: a remote voice was audible in this frame (set by mixVoice, read
	// by mixMusic for the ducking).
	voiceHeard bool
	cues       cuePlayer
	lim        *dsp.SoftLimiter
}

// loopRing is a single-producer single-consumer ring of frames used by the
// mic test to carry processed microphone audio to the render thread.
type loopRing struct {
	frames [8][frameSamples]float32
	head   atomic.Uint32 // written by the producer
	tail   atomic.Uint32 // written by the consumer
}

func (l *loopRing) write(frame []float32) {
	h, t := l.head.Load(), l.tail.Load()
	if h-t >= uint32(len(l.frames)) {
		return
	}
	copy(l.frames[h%uint32(len(l.frames))][:], frame)
	l.head.Store(h + 1)
}

// read returns the next frame, or nil. A small cushion is kept so clock
// differences between the two streams do not cause constant underruns.
func (l *loopRing) read() *[frameSamples]float32 {
	h, t := l.head.Load(), l.tail.Load()
	if h == t {
		return nil
	}
	f := &l.frames[t%uint32(len(l.frames))]
	l.tail.Store(t + 1)
	return f
}

func (l *loopRing) clear() { l.tail.Store(l.head.Load()) }

func f64bits(v float64) uint64 { return math.Float64bits(v) }
func bitsf64(b uint64) float64 { return math.Float64frombits(b) }

// onCapture runs on the capture audio thread for every 20 ms of microphone
// audio.
func (e *Engine) onCapture(frame []float32) {
	c := &e.cap
	if s := e.capSet.Load(); s != c.applied {
		c.apply(s)
	}
	if len(frame) != frameSamples {
		return
	}
	if ep := e.echo.epoch.Load(); ep != c.echoEp {
		c.echoEp = ep
		c.chain.ResetEcho() // a device changed: the old echo path is gone
	}
	// Adaptive FEC: the controller runs every frame so its 30 s hold-off
	// passes in real time even while nothing is sent.
	fecOn, fecHint := c.fec.Update(time.Now(), int(max(e.peerLoss.Load(), e.testLoss.Load())))
	micTest := e.micTest.Load()
	muted := e.muted.Load() || e.deaf.Load()
	sess := e.cur.Load()
	canSend := sess != nil && e.canSend.Load()

	if muted && !micTest {
		// Only the meter runs while muted: no filters, no encoding.
		dsp.ApplyGain(frame, c.gainLin)
		c.chain.SkipEcho()
		e.storeLevel(dsp.RMSdBFS(frame))
		if c.talking && canSend {
			e.sendLast(sess)
		}
		c.talking = false
		c.histN = 0
		c.chain.Gate.Reset()
		e.setTalking(false)
		return
	}

	send, last := c.chain.Process(frame, e.ptt.Load())
	if c.applied.echo != nil {
		e.checkReference()
		e.publishDiag(c.applied.echo)
	}
	pos := c.ringPos
	copy(c.ring[pos][:], frame)
	c.ringPos = (pos + 1) % len(c.ring)
	lb := 0
	if send {
		lb = min(c.chain.LookBack(), c.histN)
	}
	c.histN = min(c.histN+1, 2)
	e.storeLevel(c.chain.LevelDB)
	e.thrBits.Store(f64bits(c.chain.ThresholdDB))
	if micTest && send {
		for k := lb; k >= 1; k-- {
			e.loop.write(c.throughCodec(c.ring[(pos+len(c.ring)-k)%len(c.ring)][:]))
		}
		e.loop.write(c.throughCodec(frame))
	}
	if !send {
		c.testTalking = false
	}

	if muted || !canSend {
		if c.talking && canSend {
			e.sendLast(sess)
		}
		c.talking = false
		c.chain.Gate.Reset()
		e.setTalking(micTest && send)
		return
	}
	if !send {
		c.talking = false
		e.setTalking(false)
		return
	}
	if !c.talking {
		c.enc.Reset()
		c.talking = true
	}
	_ = c.enc.Apply(c.applied.quality.Settings(fecOn, fecHint))
	for k := lb; k >= 1; k-- {
		// Frames the voice check held back, sent first so speech is not cut.
		if n, err := c.enc.Encode(c.ring[(pos+len(c.ring)-k)%len(c.ring)][:], c.pkt[:]); err == nil {
			if sess.SendVoice(c.seq, 0, c.pkt[:n]) == nil {
				c.seq++
			}
		}
	}
	n, err := c.enc.Encode(frame, c.pkt[:])
	if err == nil {
		var flags byte
		if last {
			flags = jitter.FlagLast
		}
		if sess.SendVoice(c.seq, flags, c.pkt[:n]) == nil {
			c.seq++
		}
	}
	if last {
		c.talking = false
	}
	e.setTalking(true)
}

// sendLast ends an open talkspurt with a silent frame carrying the last flag.
func (e *Engine) sendLast(sess *client.Session) {
	c := &e.cap
	n, err := c.enc.Encode(c.zero[:], c.pkt[:])
	if err != nil {
		return
	}
	if sess.SendVoice(c.seq, jitter.FlagLast, c.pkt[:n]) == nil {
		c.seq++
	}
}

func (e *Engine) storeLevel(db float64) {
	c := &e.cap
	c.peak = math.Max(db, c.peak-0.6)
	e.levelBits.Store(f64bits(db))
	e.peakBits.Store(f64bits(c.peak))
}

// mixVoice mixes the voice of everyone and the mic test into r.mix (mono) and
// reports whether the user is deaf. Every jitter buffer is popped, also while
// deaf, so that they keep their pace.
func (e *Engine) mixVoice() (deaf bool) {
	r := &e.ren
	deaf = e.deaf.Load()
	clear(r.mix[:])
	r.voiceHeard = false
	var now int64
	for i := range e.remotes {
		rm := e.remotes[i].Load()
		if rm == nil {
			continue
		}
		if !rm.buf.Pop(r.tmp[:]).Active() {
			continue
		}
		if now == 0 {
			now = time.Now().UnixNano()
		}
		rm.lastActive.Store(now)
		if deaf || rm.muted.Load() {
			continue
		}
		r.voiceHeard = true
		g := math.Float32frombits(rm.gain.Load())
		for j, v := range r.tmp {
			r.mix[j] += v * g
		}
	}
	if f := e.loop.read(); f != nil && e.micTest.Load() && !deaf {
		for j, v := range f {
			r.mix[j] += v
		}
	}
	return deaf
}

// onRender is the mono render callback (a render stream that cannot play two
// channels, as the test fakes): voice, cues and the share sound downmixed to
// mono ((L+R)/2). It runs on the render audio thread and does not allocate.
func (e *Engine) onRender(out []float32) {
	r := &e.ren
	if len(out) != frameSamples {
		clear(out)
		return
	}
	if bits := e.cueReq.Swap(0); bits != 0 {
		r.cues.start(bits)
	}
	deaf := e.mixVoice()
	sound := e.mixShare(deaf)
	if e.mixMusic(deaf) {
		sound = true
	}
	if deaf {
		r.cues = cuePlayer{}
		clear(out)
		e.setRenderLevel(dsp.FloorDB)
		return
	}
	r.cues.mix(r.mix[:])
	m := math.Float32frombits(e.master.Load())
	for j, v := range r.mix {
		if sound {
			v += 0.5 * (r.shL[j] + r.shR[j])
		}
		r.mix[j] = v * m
	}
	r.lim.Process(r.mix[:])
	copy(out, r.mix[:])
	e.setRenderLevel(dsp.RMSdBFS(out))
}

// onRenderStereo is the render callback of a stream that plays two channels (the
// WASAPI one): the voice and the cues, which are mono, go to both channels
// equally, and the share sound keeps its stereo image. It runs on the render
// audio thread and does not allocate.
func (e *Engine) onRenderStereo(l, rt []float32) {
	r := &e.ren
	if len(l) != frameSamples || len(rt) != frameSamples {
		clear(l)
		clear(rt)
		return
	}
	if bits := e.cueReq.Swap(0); bits != 0 {
		r.cues.start(bits)
	}
	deaf := e.mixVoice()
	sound := e.mixShare(deaf)
	if e.mixMusic(deaf) {
		sound = true
	}
	if deaf {
		r.cues = cuePlayer{}
		clear(l)
		clear(rt)
		e.setRenderLevel(dsp.FloorDB)
		return
	}
	r.cues.mix(r.mix[:])
	m := math.Float32frombits(e.master.Load())
	for j, v := range r.mix {
		a, b := v, v
		if sound {
			a += r.shL[j]
			b += r.shR[j]
		}
		l[j], rt[j] = a*m, b*m
	}
	r.lim.Process(l)
	r.lim.Process(rt)
	e.setRenderLevel(dsp.RMSdBFS(l))
}

// atomicString is a string readable from any goroutine.
type atomicString struct{ p atomic.Pointer[string] }

func (a *atomicString) get() string {
	if s := a.p.Load(); s != nil {
		return *s
	}
	return ""
}

func (a *atomicString) set(s string) { a.p.Store(&s) }

// throughCodec returns frame after a round trip through the real Opus path at
// the selected quality (FEC off), for the mic test. It uses only the test
// encoder and decoder, never touches the network, and does not allocate. If
// the codec fails it returns the frame unchanged.
func (c *captureState) throughCodec(frame []float32) []float32 {
	if c.testEnc == nil || c.testDec == nil {
		return frame
	}
	if !c.testTalking {
		c.testEnc.Reset()
		c.testDec.Reset()
		c.testTalking = true
	}
	_ = c.testEnc.Apply(c.applied.quality.Settings(false, 0))
	n, err := c.testEnc.Encode(frame, c.pkt2[:])
	if err != nil || c.testDec.Decode(c.pkt2[:n], c.testOut[:]) != nil {
		return frame
	}
	return c.testOut[:]
}
