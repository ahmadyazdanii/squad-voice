package audio

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeSession struct {
	id     string
	pumps  atomic.Int64
	closed atomic.Bool
	fail   atomic.Pointer[error]
}

func (s *fakeSession) ID() string   { return s.id }
func (s *fakeSession) Name() string { return "name-" + s.id }
func (s *fakeSession) Close()       { s.closed.Store(true) }
func (s *fakeSession) Pump(d time.Duration) error {
	if e := s.fail.Load(); e != nil {
		return *e
	}
	s.pumps.Add(1)
	time.Sleep(time.Millisecond)
	return nil
}

type fakeEnv struct {
	mu        sync.Mutex
	opens     []string
	sessions  []*fakeSession
	openErr   error
	defaultID string
	states    []State
}

func (e *fakeEnv) open(id string) (session, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.opens = append(e.opens, id)
	if e.openErr != nil {
		return nil, e.openErr
	}
	real := id
	if id == DefaultDeviceID {
		real = e.defaultID
	}
	s := &fakeSession{id: real}
	e.sessions = append(e.sessions, s)
	return s, nil
}

func (e *fakeEnv) setErr(err error) { e.mu.Lock(); e.openErr = err; e.mu.Unlock() }
func (e *fakeEnv) setDefault(id string) {
	e.mu.Lock()
	e.defaultID = id
	e.mu.Unlock()
}
func (e *fakeEnv) openCount() int { e.mu.Lock(); defer e.mu.Unlock(); return len(e.opens) }
func (e *fakeEnv) last() *fakeSession {
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.sessions) == 0 {
		return nil
	}
	return e.sessions[len(e.sessions)-1]
}
func (e *fakeEnv) onState(s State) { e.mu.Lock(); e.states = append(e.states, s); e.mu.Unlock() }
func (e *fakeEnv) stateList() []State {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]State(nil), e.states...)
}

func (e *fakeEnv) runner() *runner {
	return newRunner(runnerConfig{
		open:      e.open,
		defaultID: func() (string, error) { e.mu.Lock(); defer e.mu.Unlock(); return e.defaultID, nil },
		onState:   e.onState,
		retry:     20 * time.Millisecond,
		poll:      30 * time.Millisecond,
		pumpWait:  5 * time.Millisecond,
	})
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timeout waiting for %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func TestRunnerStartStop(t *testing.T) {
	env := &fakeEnv{defaultID: "A"}
	r := env.runner()
	r.Start(DefaultDeviceID)
	waitFor(t, "running", func() bool { return r.State().Phase == PhaseRunning })
	if st := r.State(); st.DeviceID != "A" || st.DeviceName != "name-A" {
		t.Fatalf("%+v", st)
	}
	r.Stop()
	if !env.last().closed.Load() {
		t.Fatal("session not closed")
	}
	if r.State().Phase != PhaseStopped {
		t.Fatalf("state %v", r.State())
	}
	r.Stop() // idempotent
	// Restart works.
	r.Start("B")
	waitFor(t, "running again", func() bool { return r.State().Phase == PhaseRunning && r.State().DeviceID == "B" })
	r.Stop()
}

func TestRunnerRetriesUntilDeviceAppears(t *testing.T) {
	env := &fakeEnv{defaultID: "A", openErr: ErrNoDevice}
	r := env.runner()
	r.Start(DefaultDeviceID)
	waitFor(t, "retrying", func() bool { return r.State().Phase == PhaseRetrying })
	if !errors.Is(r.State().Err, ErrNoDevice) {
		t.Fatalf("err %v", r.State().Err)
	}
	waitFor(t, "several attempts", func() bool { return env.openCount() >= 4 })
	env.setErr(nil)
	waitFor(t, "running", func() bool { return r.State().Phase == PhaseRunning })
	r.Stop()
	// The retry state was reported exactly once (no callback spam).
	n := 0
	for _, s := range env.stateList() {
		if s.Phase == PhaseRetrying {
			n++
		}
	}
	if n != 1 {
		t.Errorf("retry state reported %d times", n)
	}
}

func TestRunnerReopensAfterDeviceLoss(t *testing.T) {
	env := &fakeEnv{defaultID: "A"}
	r := env.runner()
	r.Start("A")
	waitFor(t, "running", func() bool { return r.State().Phase == PhaseRunning })
	s1 := env.last()
	lost := error(ErrDeviceLost)
	s1.fail.Store(&lost)
	waitFor(t, "retrying", func() bool { return r.State().Phase == PhaseRetrying })
	if !s1.closed.Load() {
		t.Error("lost session not closed")
	}
	waitFor(t, "reopened", func() bool { return r.State().Phase == PhaseRunning && env.last() != s1 })
	r.Stop()
}

func TestRunnerLiveDeviceChange(t *testing.T) {
	env := &fakeEnv{defaultID: "A"}
	r := env.runner()
	r.Start("A")
	waitFor(t, "running A", func() bool { return r.State().DeviceID == "A" && r.State().Phase == PhaseRunning })
	r.SetDevice("B")
	waitFor(t, "running B", func() bool { return r.State().DeviceID == "B" && r.State().Phase == PhaseRunning })
	r.Stop()
}

func TestRunnerFollowsDefault(t *testing.T) {
	env := &fakeEnv{defaultID: "A"}
	r := env.runner()
	r.Start(DefaultDeviceID)
	waitFor(t, "running A", func() bool { return r.State().DeviceID == "A" })
	env.setDefault("B")
	waitFor(t, "followed to B", func() bool { return r.State().DeviceID == "B" && r.State().Phase == PhaseRunning })
	r.Stop()

	// An explicit device does not follow default changes.
	env2 := &fakeEnv{defaultID: "A"}
	r2 := env2.runner()
	r2.Start("A")
	waitFor(t, "running", func() bool { return r2.State().Phase == PhaseRunning })
	env2.setDefault("B")
	time.Sleep(120 * time.Millisecond)
	if r2.State().DeviceID != "A" || env2.openCount() != 1 {
		t.Errorf("explicit device moved: %+v opens=%d", r2.State(), env2.openCount())
	}
	r2.Stop()
}

func TestRunnerStopDuringRetryIsPrompt(t *testing.T) {
	env := &fakeEnv{openErr: ErrAccessDenied}
	r := newRunner(runnerConfig{open: env.open, onState: env.onState, retry: 10 * time.Second})
	r.Start(DefaultDeviceID)
	waitFor(t, "retrying", func() bool { return r.State().Phase == PhaseRetrying })
	start := time.Now()
	r.Stop()
	if d := time.Since(start); d > 500*time.Millisecond {
		t.Fatalf("Stop took %v", d)
	}
}

func TestRunnerThreadInitCleanup(t *testing.T) {
	var inited, cleaned atomic.Bool
	env := &fakeEnv{defaultID: "A"}
	r := newRunner(runnerConfig{
		open:       env.open,
		initThread: func() func() { inited.Store(true); return func() { cleaned.Store(true) } },
		pumpWait:   5 * time.Millisecond,
	})
	r.Start("A")
	waitFor(t, "running", func() bool { return r.State().Phase == PhaseRunning })
	r.Stop()
	if !inited.Load() || !cleaned.Load() {
		t.Fatal("thread hooks not run")
	}
}

func TestHRESULTMapping(t *testing.T) {
	cases := map[uint32]error{
		0x80070490: ErrNoDevice,
		0x80070005: ErrAccessDenied,
		0x8889000A: ErrDeviceInUse,
		0x88890004: ErrDeviceLost,
		0x88890008: ErrFormat,
	}
	for hr, want := range cases {
		if err := error(&HRESULTError{Op: "x", HR: hr}); !errors.Is(err, want) {
			t.Errorf("0x%08X does not map to %v", hr, want)
		}
	}
	if (&HRESULTError{Op: "x", HR: 0x12345678}).Error() == "" {
		t.Error("empty message")
	}
}
