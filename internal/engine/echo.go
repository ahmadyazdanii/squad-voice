package engine

import (
	"math"
	"sync"
	"sync/atomic"
	"time"

	"squadvoice/internal/aec"
	"squadvoice/internal/audio"
	"squadvoice/internal/config"
	"squadvoice/internal/dsp"
)

// Echo cancellation. When it is active the engine runs a loopback capture of
// the output device (the reference: what the speakers play), pairs it with the
// microphone frames (audio.RefPairer) and has the capture chain run the
// canceller (aec) after the high-pass filter. When it is not active none of
// that exists: no loopback stream, no canceller in the chain, the old path.
//
// "Active" is decided from the setting (config.EchoMode): on and off are what
// they say; auto means active unless the output device is headphones or a
// headset (form factor), where the microphone cannot hear the sound.

// echoFactory is implemented by audio factories that can capture loopback and
// tell the kind of an output device (the WASAPI one does; the fakes of most
// tests do not, and echo cancellation is then off).
type echoFactory interface {
	NewLoopback(onSamples func([]float32), onState func(audio.State)) audio.LoopbackStream
	OutputFormFactor(id string) (audio.FormFactor, error)
}

func (wasapiFactory) NewLoopback(f func([]float32), s func(audio.State)) audio.LoopbackStream {
	return audio.NewLoopback(f, s)
}

func (wasapiFactory) OutputFormFactor(id string) (audio.FormFactor, error) {
	return audio.OutputFormFactor(id)
}

// Status texts of the echo cancellation setting.
const (
	EchoStatusOff        = "Off"
	EchoStatusActive     = "Active"
	EchoStatusSpeakers   = "Active (speakers)"
	EchoStatusHeadphones = "Off (headphones)"
	EchoStatusHeadset    = "Off (headset)"
)

// EchoDiagView is what the echo canceller found out, for the settings page
// and for debugging a real room (see Snapshot.EchoDiag).
type EchoDiagView struct {
	// Active: the canceller is running and has produced figures.
	Active bool
	// Locked: the delay between the reference and the microphone is known;
	// DelayMs is that delay.
	Locked  bool
	DelayMs float64
	// ReductionDB is how much quieter the sent signal was than the microphone
	// while only the far end was heard; 0 until there was such a moment.
	ReductionDB float64
	// ERLE is the linear filter's own echo return loss enhancement.
	ERLE float64
	// RefDB is the level of the reference (what the speakers play), -100 when
	// silent.
	RefDB float64
	// Evidence: the microphone is known to hold an echo.
	Evidence bool
	// Underruns counts frames in which the reference stream had too little;
	// RefReady is false while it is not delivering.
	Underruns uint64
	RefReady  bool
	// NoReference: the app is playing sound but the reference is silent (the
	// loopback is on another device than the output, or not delivering): the
	// echo cannot be cancelled until it is back on the right device.
	NoReference bool
}

// echoStats is what a canceller offers for EchoDiagView.
type echoStats interface{ Stats() aec.Stats }

// diagEvery is how many capture frames lie between two publications (0.5 s).
const diagEvery = 25

// publishDiag runs on the capture thread.
func (e *Engine) publishDiag(ec dsp.EchoCanceller) {
	c := &e.cap
	c.diagN++
	if c.diagN%diagEvery != 0 {
		return
	}
	s, ok := ec.(echoStats)
	if !ok {
		return
	}
	st := s.Stats()
	ps := e.echo.pair.Stats()
	e.echo.diag.Store(&EchoDiagView{
		Active: true, Locked: st.DelayLocked, DelayMs: st.DelayMs, ReductionDB: st.ReductionDB, ERLE: st.ERLE,
		RefDB: st.RefDB, Evidence: st.Evidence, Underruns: ps.Underruns, RefReady: e.echo.pair.Ready(),
		NoReference: e.echo.noRef.Load(),
	})
}

// diagView is the last published figures, or the zero view when the canceller
// is not in use.
func (e *Engine) diagView() EchoDiagView {
	if e.echo.use.Load() == nil {
		return EchoDiagView{}
	}
	if d := e.echo.diag.Load(); d != nil {
		return *d
	}
	return EchoDiagView{}
}

type echoState struct {
	diag atomic.Pointer[EchoDiagView]
	// renderDB is the level (dBFS bits) of what the output stream played in the
	// last frame, refDB the smoothed level of the reference paired with the
	// microphone; noRef says that the first was audible while the second was
	// silent for noRefFrames in a row (see checkReference).
	renderDB, refDB atomic.Uint64
	renderProbe     func() float64 // tests only: replaces renderDB (set before the audio starts)
	noRef           atomic.Bool
	noRefN          int // capture thread only
	retargeting     atomic.Bool
	lastRetarget    atomic.Int64 // unix nanoseconds of the last restart of the loopback
	pair            *audio.RefPairer
	// epoch grows when the devices change; the capture thread then restarts
	// the canceller.
	epoch atomic.Uint32
	want  atomic.Bool // echo cancellation should run (while audio runs)
	use   atomic.Pointer[aec.Canceller]

	eval sync.Mutex // serializes evalEcho

	mu      sync.Mutex
	status  string
	lastKey string
	live    bool
	loopDev string

	// Guarded by Engine.audioMu.
	loop audio.LoopbackStream
	canc *aec.Canceller

	// Guarded by Engine.stMu.
	capDev, renDev string
}

func (s *echoState) setStatus(t string) {
	s.mu.Lock()
	s.status = t
	s.mu.Unlock()
}

func (s *echoState) statusText() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.status == "" {
		return EchoStatusOff
	}
	return s.status
}

// echoCanceller is the canceller the capture chain should run, or nil.
func (e *Engine) echoCanceller() dsp.EchoCanceller {
	if c := e.echo.use.Load(); c != nil {
		return c
	}
	return nil
}

// echoConfigChanged starts a new evaluation if the setting or the configured
// output device changed since the last one.
func (e *Engine) echoConfigChanged(s config.Settings) {
	key := string(s.EchoMode) + "|" + s.OutputDevice
	e.echo.mu.Lock()
	same := e.echo.lastKey == key
	e.echo.lastKey = key
	e.echo.mu.Unlock()
	if !same {
		go e.evalEcho()
	}
}

// evalEcho decides whether echo cancellation is active and starts or stops
// the loopback to match. It queries Windows for the kind of the output device,
// so it does not run on the caller's goroutine.
func (e *Engine) evalEcho() {
	e.echo.eval.Lock()
	defer e.echo.eval.Unlock()
	s := e.cfg.Get()
	f, ok := e.fac.(echoFactory)
	want, status := false, EchoStatusOff
	if ok {
		switch s.EchoMode {
		case config.EchoOn:
			want, status = true, EchoStatusActive
		case config.EchoAuto:
			dev := s.OutputDevice
			e.stMu.Lock()
			if e.echo.renDev != "" {
				dev = e.echo.renDev // what the output really is (also for "Default")
			}
			e.stMu.Unlock()
			ff, err := f.OutputFormFactor(dev)
			switch {
			case err == nil && ff == audio.FormFactorHeadphones:
				status = EchoStatusHeadphones
			case err == nil && ff == audio.FormFactorHeadset:
				status = EchoStatusHeadset
			case err == nil && ff != audio.FormFactorUnknown:
				want, status = true, EchoStatusSpeakers
			default:
				want, status = true, EchoStatusActive
			}
		}
	}
	e.echo.setStatus(status)
	e.echo.want.Store(want)
	e.audioMu.Lock()
	e.syncEchoLocked()
	if e.echo.loop != nil {
		// The output may have moved to another device: the loopback goes there
		// at once instead of finding out at its next look at the default device.
		e.echo.loop.SetDevice(e.loopTarget())
	}
	e.audioMu.Unlock()
	e.notify()
}

// syncEchoLocked starts or stops the loopback and the canceller to match
// echo.want and the audio state. audioMu must be held.
func (e *Engine) syncEchoLocked() {
	f, ok := e.fac.(echoFactory)
	want := ok && e.echo.want.Load() && e.audioOn
	switch {
	case want && e.echo.loop == nil:
		if e.echo.canc == nil {
			e.echo.canc = aec.New(aec.Config{AsyncDelay: true})
		}
		e.echo.pair.Reset()
		e.echo.loop = f.NewLoopback(e.echo.pair.Write, e.onLoopState)
		e.echo.diag.Store(nil)
		e.echo.use.Store(e.echo.canc)
		e.echo.loop.Start(e.loopTarget())
	case !want && e.echo.loop != nil:
		e.echo.use.Store(nil)
		e.stopLoopLocked()
	default:
		return
	}
	e.publishCap()
}

func (e *Engine) stopLoopLocked() {
	if e.echo.loop == nil {
		return
	}
	e.echo.loop.Stop()
	if c, ok := e.echo.loop.(interface{ Close() }); ok {
		c.Close()
	}
	e.echo.loop = nil
	e.echo.pair.SetLive(false)
	e.echo.mu.Lock()
	e.echo.live, e.echo.loopDev = false, ""
	e.echo.mu.Unlock()
}

// stopEchoLocked ends everything of echo cancellation when audio stops, after
// the capture thread is gone. audioMu must be held.
func (e *Engine) stopEchoLocked() {
	e.echo.use.Store(nil)
	e.echo.noRef.Store(false)
	e.setRenderLevel(dsp.FloorDB)
	e.stopLoopLocked()
	if e.echo.canc != nil {
		e.echo.canc.Close()
		e.echo.canc = nil
	}
	e.publishCap()
}

// onLoopState runs on the loopback goroutine.
func (e *Engine) onLoopState(st audio.State) {
	live := st.Phase == audio.PhaseRunning
	e.echo.mu.Lock()
	changed := live != e.echo.live || (live && st.DeviceID != e.echo.loopDev)
	e.echo.live, e.echo.loopDev = live, st.DeviceID
	e.echo.mu.Unlock()
	e.echo.pair.SetLive(live) // starts from an empty ring when it changes
	if changed {
		e.echo.pair.Reset()
		e.echo.epoch.Add(1)
	}
}

// The reference is checked against what the app itself plays: when the output
// stream plays sound (a far-end voice, a cue) at least renderAudibleDB loud and
// the reference that arrives with it is quieter than refSilentDB for
// noRefFrames frames (200 ms), the loopback is not capturing the device the
// sound goes to (it still follows the old default device, or has stalled).
// Until it is repaired the frames count as echo (bounded by the chain's wait
// for the reference), the diagnostics say "no reference", and the loopback is
// reopened on the output's device, at most once per retargetEvery.
const (
	renderAudibleDB = -50.0
	refSilentDB     = -85.0
	noRefFrames     = 10
	retargetEvery   = 3 * time.Second
)

// setRenderLevel is called by the render thread with the frame it played.
func (e *Engine) setRenderLevel(db float64) { e.echo.renderDB.Store(f64bits(db)) }

// takeRef is the capture chain's source of the reference: the pairer's frame,
// whose level is noted for checkReference.
func (e *Engine) takeRef(dst []float32) {
	e.echo.pair.Take(dst)
	var s float64
	for _, v := range dst {
		s += float64(v) * float64(v)
	}
	db := 10 * math.Log10(s/float64(len(dst))+1e-10)
	e.echo.refDB.Store(f64bits(db))
}

// checkReference runs on the capture thread after every frame while the
// canceller is in use.
func (e *Engine) checkReference() {
	r, ref := bitsf64(e.echo.renderDB.Load()), bitsf64(e.echo.refDB.Load())
	if e.echo.renderProbe != nil {
		r = e.echo.renderProbe()
	}
	if r > renderAudibleDB && ref < refSilentDB && e.echo.pair.Ready() {
		if e.echo.noRefN < noRefFrames {
			e.echo.noRefN++
		}
		if e.echo.noRefN == noRefFrames && !e.echo.noRef.Swap(true) {
			e.retargetLoop()
		}
		return
	}
	e.echo.noRefN = 0
	e.echo.noRef.Store(false)
}

// retargetLoop reopens the loopback on the device the output plays to, off the
// capture thread, at most once per retargetEvery.
func (e *Engine) retargetLoop() {
	now := time.Now().UnixNano()
	if now-e.echo.lastRetarget.Load() < int64(retargetEvery) || e.echo.retargeting.Swap(true) {
		return
	}
	e.echo.lastRetarget.Store(now)
	go func() {
		defer e.echo.retargeting.Store(false)
		e.audioMu.Lock()
		defer e.audioMu.Unlock()
		if e.echo.loop == nil || !e.audioOn {
			return
		}
		e.stopLoopLocked()
		e.syncEchoLocked()
	}()
}

// loopTarget is the device the loopback is to capture: the configured output,
// or, for "Default", the device the output stream is really playing to (so
// that the two cannot follow the default device at different moments).
func (e *Engine) loopTarget() string {
	dev := e.cfg.Get().OutputDevice
	if dev == "" {
		e.stMu.Lock()
		dev = e.echo.renDev
		e.stMu.Unlock()
	}
	return dev
}

// noteDevice records the device of a stream and reports whether it changed.
// stMu must be held.
func (e *Engine) noteDevice(slot *string, id string) bool {
	if id == "" || id == *slot {
		return false
	}
	*slot = id
	e.echo.epoch.Add(1)
	return true
}
