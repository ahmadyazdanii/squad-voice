package engine

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"squadvoice/internal/aec/sim"
	"squadvoice/internal/audio"
	"squadvoice/internal/config"
)

// echoFake is the fake audio factory of the other tests plus a loopback and
// the form factor of the output devices.
type echoFake struct {
	*fakeFactory
	mu       sync.Mutex
	ff       map[string]audio.FormFactor
	ffErr    error
	loops    []*fakeLoop
	renState func(audio.State)
	capState func(audio.State)
	// refScript, when set, is what a loopback delivers instead of silence (once,
	// from its first sample at the next frame; silence afterwards).
	refScript atomic.Pointer[scriptSrc]
}

func (f *echoFake) NewCapture(on func([]float32), st func(audio.State)) audio.CaptureStream {
	f.mu.Lock()
	f.capState = st
	f.mu.Unlock()
	return f.fakeFactory.NewCapture(on, st)
}

func (f *echoFake) NewRender(fill func([]float32), st func(audio.State)) audio.RenderStream {
	f.mu.Lock()
	f.renState = st
	f.mu.Unlock()
	return f.fakeFactory.NewRender(fill, st)
}

func (f *echoFake) OutputFormFactor(id string) (audio.FormFactor, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ffErr != nil {
		return audio.FormFactorUnknown, f.ffErr
	}
	if ff, ok := f.ff[id]; ok {
		return ff, nil
	}
	return audio.FormFactorUnknown, nil
}

func (f *echoFake) NewLoopback(on func([]float32), st func(audio.State)) audio.LoopbackStream {
	l := &fakeLoop{on: on, st: st, script: &f.refScript}
	f.mu.Lock()
	f.loops = append(f.loops, l)
	f.mu.Unlock()
	return l
}

func (f *echoFake) setFF(id string, ff audio.FormFactor) {
	f.mu.Lock()
	f.ff[id] = ff
	f.mu.Unlock()
}

// running returns how many loopback streams are running now and how many were
// ever created.
func (f *echoFake) running() (now, ever int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, l := range f.loops {
		if l.on != nil && l.isRunning() {
			now++
		}
	}
	return now, len(f.loops)
}

func (f *echoFake) lastLoop() *fakeLoop {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.loops) == 0 {
		return nil
	}
	return f.loops[len(f.loops)-1]
}

func (f *echoFake) sendRenState(s audio.State) {
	f.mu.Lock()
	fn := f.renState
	f.mu.Unlock()
	fn(s)
}

// fakeLoop delivers 20 ms of silence every 20 ms while running.
type fakeLoop struct {
	on      func([]float32)
	st      func(audio.State)
	script  *atomic.Pointer[scriptSrc]
	run     atomic.Bool
	dev     atomic.Pointer[string]
	starts  atomic.Int32
	stop    chan struct{}
	done    chan struct{}
	mu      sync.Mutex
	closeds int
}

func (l *fakeLoop) isRunning() bool { return l.run.Load() }

func (l *fakeLoop) Start(id string) {
	if l.run.Swap(true) {
		return
	}
	l.starts.Add(1)
	l.dev.Store(&id)
	l.stop, l.done = make(chan struct{}), make(chan struct{})
	l.st(audio.State{Phase: audio.PhaseRunning, DeviceID: "loop-" + id})
	go func() {
		defer close(l.done)
		tk := time.NewTicker(20 * time.Millisecond)
		defer tk.Stop()
		buf := make([]float32, audio.FrameSamples)
		for {
			select {
			case <-l.stop:
				return
			case <-tk.C:
				clear(buf)
				if l.script != nil {
					if sc := l.script.Load(); sc != nil {
						if sc.pos < len(sc.data) {
							copy(buf, sc.data[sc.pos:])
						}
						sc.pos += len(buf)
						sc.played.Store(int64(sc.pos))
					}
				}
				l.on(buf)
			}
		}
	}()
}

func (l *fakeLoop) SetDevice(id string) { l.dev.Store(&id) }
func (l *fakeLoop) State() audio.State  { return audio.State{} }
func (l *fakeLoop) Stop() {
	if l.run.Swap(false) {
		close(l.stop)
		<-l.done
	}
}
func (l *fakeLoop) Close() { l.mu.Lock(); l.closeds++; l.mu.Unlock() }

func echoNode(t *testing.T, mode config.EchoMode, out string, ff map[string]audio.FormFactor) (*node, *echoFake) {
	t.Helper()
	var ef *echoFake
	n := newNodeAt(t, "Echo", t.TempDir(), false, func(s *config.Settings) {
		s.EchoMode, s.OutputDevice = mode, out
	}, false, func(o *Options) {
		inner := o.Audio.(*fakeFactory)
		ef = &echoFake{fakeFactory: inner, ff: ff}
		o.Audio = ef
	})
	return n, ef
}

func status(n *node) string { return n.e.Snapshot().EchoStatus }

func waitStatus(t *testing.T, n *node, want string) {
	t.Helper()
	waitFor(t, "echo status "+want, func() bool { return status(n) == want })
}

func TestEchoAutoSpeakersRunsAndHeadphonesDoNot(t *testing.T) {
	n, f := echoNode(t, config.EchoAuto, "spk", map[string]audio.FormFactor{"spk": audio.FormFactorSpeakers, "hp": audio.FormFactorHeadphones, "hs": audio.FormFactorHeadset})
	waitStatus(t, n, EchoStatusSpeakers)
	n.e.SetMicTest(true)
	waitFor(t, "loopback running", func() bool { r, _ := f.running(); return r == 1 })
	waitFor(t, "canceller in the chain", func() bool { return n.e.echo.use.Load() != nil })
	// The reference reaches the microphone thread: live, paired, no underruns.
	waitFor(t, "paired reference", func() bool { s := n.e.echo.pair.Stats(); return s.Live && s.Fill > 0 })
	time.Sleep(300 * time.Millisecond)
	if s := n.e.echo.pair.Stats(); s.Underruns > 1 || s.Overruns != 0 {
		t.Errorf("pairing in a quiet run: %+v", s)
	}
	n.e.SetMicTest(false)
	waitFor(t, "loopback stopped with audio", func() bool { r, _ := f.running(); return r == 0 })
	if n.e.echo.use.Load() != nil {
		t.Error("canceller still in use after audio stopped")
	}

	// Headphones: the old path, no loopback at all, ever.
	for _, hp := range []struct {
		id, want string
	}{{"hp", EchoStatusHeadphones}, {"hs", EchoStatusHeadset}} {
		n2, f2 := echoNode(t, config.EchoAuto, hp.id, map[string]audio.FormFactor{"hp": audio.FormFactorHeadphones, "hs": audio.FormFactorHeadset})
		waitStatus(t, n2, hp.want)
		n2.e.SetMicTest(true)
		time.Sleep(300 * time.Millisecond)
		if _, ever := f2.running(); ever != 0 {
			t.Errorf("%s: %d loopback streams created for headphones", hp.id, ever)
		}
		if n2.e.echo.use.Load() != nil || n2.e.echo.pair.Stats().Live {
			t.Errorf("%s: echo cancellation active on headphones", hp.id)
		}
		n2.e.SetMicTest(false)
	}
}

func TestEchoAutoDecisionByFormFactor(t *testing.T) {
	cases := []struct {
		ff     audio.FormFactor
		err    error
		active bool
		status string
	}{
		{audio.FormFactorSpeakers, nil, true, EchoStatusSpeakers},
		{audio.FormFactorLineLevel, nil, true, EchoStatusSpeakers},
		{audio.FormFactorHDMI, nil, true, EchoStatusSpeakers},
		{audio.FormFactorSPDIF, nil, true, EchoStatusSpeakers},
		{audio.FormFactorUnknown, nil, true, EchoStatusActive},
		{audio.FormFactorSpeakers, errTest, true, EchoStatusActive}, // cannot tell: assume it may be speakers
		{audio.FormFactorHeadphones, nil, false, EchoStatusHeadphones},
		{audio.FormFactorHeadset, nil, false, EchoStatusHeadset},
	}
	for _, c := range cases {
		n, f := echoNode(t, config.EchoAuto, "dev", map[string]audio.FormFactor{"dev": c.ff})
		f.mu.Lock()
		f.ffErr = c.err
		f.mu.Unlock()
		n.cfg.Update(func(s *config.Settings) { s.OutputDevice = "dev2" }) // forces a new evaluation
		n.e.ApplyConfig()
		f.mu.Lock()
		f.ff["dev2"] = c.ff
		f.mu.Unlock()
		n.cfg.Update(func(s *config.Settings) { s.OutputDevice = "dev" })
		n.e.ApplyConfig()
		waitStatus(t, n, c.status)
		n.e.SetMicTest(true)
		waitFor(t, "audio", func() bool { return n.e.Snapshot().AudioRunning })
		time.Sleep(100 * time.Millisecond)
		now, _ := f.running()
		if (now == 1) != c.active {
			t.Errorf("form factor %d err %v: %d loopbacks running, active want %v", c.ff, c.err, now, c.active)
		}
		n.e.SetMicTest(false)
	}
}

type testErr string

func (e testErr) Error() string { return string(e) }

const errTest = testErr("no property store")

func TestEchoOnAndOffIgnoreTheDevice(t *testing.T) {
	n, f := echoNode(t, config.EchoOn, "hp", map[string]audio.FormFactor{"hp": audio.FormFactorHeadphones})
	waitStatus(t, n, EchoStatusActive)
	n.e.SetMicTest(true)
	waitFor(t, "loopback with headphones when on", func() bool { r, _ := f.running(); return r == 1 })
	n.e.SetMicTest(false)

	n, f = echoNode(t, config.EchoOff, "spk", map[string]audio.FormFactor{"spk": audio.FormFactorSpeakers})
	waitStatus(t, n, EchoStatusOff)
	n.e.SetMicTest(true)
	waitFor(t, "audio", func() bool { return n.e.Snapshot().AudioRunning })
	time.Sleep(200 * time.Millisecond)
	if _, ever := f.running(); ever != 0 || n.e.echo.use.Load() != nil {
		t.Errorf("off: loopback created (%d) or canceller in use", ever)
	}
	n.e.SetMicTest(false)
}

// Changing the setting while audio runs takes effect without a restart.
func TestEchoSettingAppliesLive(t *testing.T) {
	n, f := echoNode(t, config.EchoOff, "spk", map[string]audio.FormFactor{"spk": audio.FormFactorSpeakers})
	n.e.SetMicTest(true)
	waitFor(t, "audio", func() bool { return n.e.Snapshot().AudioRunning })
	set := func(m config.EchoMode) {
		n.cfg.Update(func(s *config.Settings) { s.EchoMode = m })
		n.e.ApplyConfig()
	}
	set(config.EchoAuto)
	waitStatus(t, n, EchoStatusSpeakers)
	waitFor(t, "loopback starts", func() bool { r, _ := f.running(); return r == 1 })
	waitFor(t, "canceller in use", func() bool { return n.e.echo.use.Load() != nil })
	set(config.EchoOff)
	waitStatus(t, n, EchoStatusOff)
	waitFor(t, "loopback stops", func() bool { r, _ := f.running(); return r == 0 })
	if n.e.echo.use.Load() != nil {
		t.Error("canceller still in use")
	}
	set(config.EchoOn)
	waitStatus(t, n, EchoStatusActive)
	waitFor(t, "loopback starts again", func() bool { r, _ := f.running(); return r == 1 })
	if !n.e.Snapshot().AudioRunning {
		t.Error("audio restarted by a setting change")
	}
	n.e.SetMicTest(false)
}

// Auto follows the output device: a switch to headphones turns it off, back to
// speakers on, without anything else changing.
func TestEchoAutoFollowsTheOutputDevice(t *testing.T) {
	n, f := echoNode(t, config.EchoAuto, "", map[string]audio.FormFactor{"": audio.FormFactorSpeakers, "usb": audio.FormFactorHeadphones, "mon": audio.FormFactorSpeakers})
	n.e.SetMicTest(true)
	waitFor(t, "audio", func() bool { return n.e.Snapshot().AudioRunning })
	waitStatus(t, n, EchoStatusSpeakers)
	waitFor(t, "loopback", func() bool { r, _ := f.running(); return r == 1 })
	f.setFF("usb", audio.FormFactorHeadphones)
	// The default output moves to the headphones (the render stream reports it).
	f.sendRenState(audio.State{Phase: audio.PhaseRunning, DeviceID: "usb"})
	waitStatus(t, n, EchoStatusHeadphones)
	waitFor(t, "loopback stops for headphones", func() bool { r, _ := f.running(); return r == 0 })
	f.sendRenState(audio.State{Phase: audio.PhaseRunning, DeviceID: "mon"})
	waitStatus(t, n, EchoStatusSpeakers)
	waitFor(t, "loopback back", func() bool { r, _ := f.running(); return r == 1 })
	n.e.SetMicTest(false)
}

// A device change must restart the canceller: the epoch moves on.
func TestEchoDeviceChangeBumpsEpoch(t *testing.T) {
	n, f := echoNode(t, config.EchoOn, "spk", map[string]audio.FormFactor{})
	n.e.SetMicTest(true)
	waitFor(t, "loopback", func() bool { r, _ := f.running(); return r == 1 })
	e0 := n.e.echo.epoch.Load()
	f.sendRenState(audio.State{Phase: audio.PhaseRunning, DeviceID: "other"})
	waitFor(t, "epoch", func() bool { return n.e.echo.epoch.Load() != e0 })
	e1 := n.e.echo.epoch.Load()
	f.mu.Lock()
	cs := f.capState
	f.mu.Unlock()
	cs(audio.State{Phase: audio.PhaseRunning, DeviceID: "mic2"})
	if n.e.echo.epoch.Load() == e1 {
		t.Error("a new microphone did not move the epoch")
	}
	// The same device again changes nothing.
	e2 := n.e.echo.epoch.Load()
	cs(audio.State{Phase: audio.PhaseRunning, DeviceID: "mic2"})
	if n.e.echo.epoch.Load() != e2 {
		t.Error("the same device moved the epoch")
	}
	n.e.SetMicTest(false)
}

func TestEchoNeedsLoopbackSupport(t *testing.T) {
	// The plain fake has no loopback: whatever the setting, nothing runs and the
	// status says off.
	n := newNode(t, "Plain", func(s *config.Settings) { s.EchoMode = config.EchoOn })
	n.e.SetMicTest(true)
	waitFor(t, "audio", func() bool { return n.e.Snapshot().AudioRunning })
	if st := status(n); st != EchoStatusOff {
		t.Errorf("status %q", st)
	}
	n.e.SetMicTest(false)
}

// The reported case: the headphones go away, the default output becomes the
// speakers, and the far end must not hear itself. The canceller has to become
// active by itself and the frames that follow must be suppressed.
func TestEchoOutputSwitchesToSpeakersMidCall(t *testing.T) {
	n, f := echoNode(t, config.EchoAuto, "", map[string]audio.FormFactor{"": audio.FormFactorHeadphones, "spk": audio.FormFactorSpeakers})
	n.e.SetMicTest(true)
	waitFor(t, "audio", func() bool { return n.e.Snapshot().AudioRunning })
	f.sendRenState(audio.State{Phase: audio.PhaseRunning, DeviceID: "usb"})
	f.setFF("usb", audio.FormFactorHeadphones)
	waitStatus(t, n, EchoStatusHeadphones)
	if r, _ := f.running(); r != 0 {
		t.Fatal("loopback runs on headphones")
	}
	if n.e.Snapshot().EchoDiag.Active {
		t.Fatal("diagnostics active on headphones")
	}

	// 7 s of far-end speech through a small loudspeaker and a room, 9 dB louder
	// at the microphone than a talker would be.
	const sec = 7
	sc := sim.NewScene(sec*audio.SampleRate, 5, 0.1, 0.085, 0.25, 40, sim.Speaker{TiltDB: -4, Knee: 0.25, H2: 0.1, H3: 0.08})
	mic := sim.Add(sc.Echo, sim.Noise(len(sc.Echo), 6, 0.0003))

	f.setFF("spk", audio.FormFactorSpeakers)
	f.sendRenState(audio.State{Phase: audio.PhaseRunning, DeviceID: "spk"})
	waitStatus(t, n, EchoStatusSpeakers)
	waitFor(t, "loopback", func() bool { r, _ := f.running(); return r == 1 })
	// The far end and its echo start together (the reference must not run ahead
	// of the microphone while the test waits for the loopback), and everything
	// below is counted in samples played, not in wall-clock time, so a slow
	// machine only makes the test longer.
	ms := &scriptSrc{data: mic}
	f.refScript.Store(&scriptSrc{data: sc.Ref})
	f.c().script.Store(ms)

	// From 1.5 s to 6.5 s of the script the microphone level after the
	// canceller must be far below the echo (-21 dBFS), the diagnostics must
	// report it, and the reference must not be silent while the echo is there.
	var loud, total, audibleRef int
	deadline := time.Now().Add(90 * time.Second)
	for ms.played.Load() < 6.5*audio.SampleRate {
		if time.Now().After(deadline) {
			t.Fatalf("the microphone script stopped at %d samples", ms.played.Load())
		}
		time.Sleep(10 * time.Millisecond)
		if ms.played.Load() < 1.5*audio.SampleRate {
			continue
		}
		total++
		snap := n.e.Snapshot()
		if snap.MicLevelDB > -45 {
			loud++
		}
		if snap.EchoDiag.RefDB > -50 {
			audibleRef++
		}
	}
	d := n.e.Snapshot().EchoDiag
	t.Logf("after the switch: %d of %d level samples above -45 dBFS, the reference audible in %d of them; diag %+v", loud, total, audibleRef, d)
	// Speech has pauses, so the reference is quiet in some samples; it must not
	// be silent throughout (the echo was there, nothing to subtract it with).
	if audibleRef*4 < total {
		t.Errorf("the reference was audible in only %d of %d samples while the microphone carried echo", audibleRef, total)
	}
	if d.NoReference {
		t.Errorf("diagnostics report no reference: %+v", d)
	}
	if !d.Active || !d.Locked {
		t.Errorf("diagnostics %+v: not active and locked", d)
	}
	if d.ReductionDB < 20 {
		t.Errorf("reported reduction %.1f dB", d.ReductionDB)
	}
	if loud*10 > total { // at most 10 %
		t.Errorf("%d of %d level samples above -45 dBFS: the echo gets through", loud, total)
	}
	n.e.SetMicTest(false)
}

// The loopback follows the output device: when the output stream moves to
// another device the loopback is sent there at once (and starts on the device
// the output really plays to when the setting is "Default"), instead of
// finding out at its next look at the default device while it captures
// silence from the old one.
func TestEchoLoopbackFollowsTheOutputDevice(t *testing.T) {
	n, f := echoNode(t, config.EchoOn, "", map[string]audio.FormFactor{"spk": audio.FormFactorSpeakers, "mon": audio.FormFactorSpeakers})
	n.e.SetMicTest(true)
	waitFor(t, "audio", func() bool { return n.e.Snapshot().AudioRunning })
	f.sendRenState(audio.State{Phase: audio.PhaseRunning, DeviceID: "spk"})
	waitFor(t, "loopback on the output's device", func() bool {
		l := f.lastLoop()
		d := l != nil && l.dev.Load() != nil && *l.dev.Load() == "spk"
		r, _ := f.running()
		return d && r == 1
	})
	f.sendRenState(audio.State{Phase: audio.PhaseRunning, DeviceID: "mon"})
	waitFor(t, "loopback follows the output", func() bool {
		l := f.lastLoop()
		return l != nil && l.dev.Load() != nil && *l.dev.Load() == "mon"
	})
	n.e.SetMicTest(false)
}

// While the app plays sound and the reference stays silent (the loopback
// captures another device than the output) the canceller cannot work: that is
// reported ("no reference"), the frames count as echo for a bounded time, and
// the loopback is reopened. When the reference is there again, all of that
// ends.
func TestEchoSilentReferenceWhileRenderingIsFlaggedAndRepaired(t *testing.T) {
	n, f := echoNode(t, config.EchoOn, "", map[string]audio.FormFactor{"spk": audio.FormFactorSpeakers})
	var rendered atomic.Uint64 // the level of what the output plays (dBFS bits); the fake output plays nothing itself
	rendered.Store(f64bits(-100))
	n.e.echo.renderProbe = func() float64 { return bitsf64(rendered.Load()) }
	n.e.SetMicTest(true)
	waitFor(t, "audio", func() bool { return n.e.Snapshot().AudioRunning })
	f.sendRenState(audio.State{Phase: audio.PhaseRunning, DeviceID: "spk"})
	waitFor(t, "loopback", func() bool { r, _ := f.running(); return r == 1 })
	waitFor(t, "paired reference", func() bool { return n.e.echo.pair.Ready() })

	// Quiet render: nothing to judge, no fault.
	time.Sleep(300 * time.Millisecond)
	if n.e.echo.noRef.Load() {
		t.Fatal("no reference reported while nothing is played")
	}
	_, started := f.running()

	// The output plays and the loopback delivers silence.
	rendered.Store(f64bits(-20))
	waitFor(t, "no-reference flag", func() bool { return n.e.echo.noRef.Load() })
	waitFor(t, "diagnostics line", func() bool { return n.e.Snapshot().EchoDiag.NoReference })
	if n.e.cap.chain.EchoRefReady() {
		t.Error("the chain takes the reference for ready")
	}
	waitFor(t, "loopback reopened", func() bool { _, ever := f.running(); return ever > started })
	if r, _ := f.running(); r != 1 {
		t.Errorf("%d loopbacks running after the repair", r)
	}

	// The reference comes back: a script of speech through the loopback.
	f.refScript.Store(&scriptSrc{data: sim.Speech(20*audio.SampleRate, 3, 0.1)})
	waitFor(t, "flag cleared", func() bool { return !n.e.echo.noRef.Load() })
	rendered.Store(f64bits(-100))
	n.e.SetMicTest(false)
}
