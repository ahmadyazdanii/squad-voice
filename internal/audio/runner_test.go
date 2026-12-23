package audio

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// devicePeriod is how often a fake device delivers audio (WASAPI: 10 ms). The
// runner sees a stop, a new device or an error when the next period ends.
const devicePeriod = 10 * time.Millisecond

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
	time.Sleep(min(d, devicePeriod))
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

// runner is a runner over the fake device with the product's timings. The
// tests that use it run in a synctest bubble, where those cost no real time.
func (e *fakeEnv) runner() *runner {
	return newRunner(runnerConfig{
		open:      e.open,
		defaultID: func() (string, error) { e.mu.Lock(); defer e.mu.Unlock(); return e.defaultID, nil },
		onState:   e.onState,
	})
}

// after lets d pass and then waits until the runner is blocked again.
func after(d time.Duration) {
	time.Sleep(d)
	synctest.Wait()
}

func running(r *runner, id string) bool {
	st := r.State()
	return st.Phase == PhaseRunning && st.DeviceID == id
}

func TestRunnerStartStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		env := &fakeEnv{defaultID: "A"}
		r := env.runner()
		r.Start(DefaultDeviceID)
		synctest.Wait()
		if st := r.State(); st.Phase != PhaseRunning || st.DeviceID != "A" || st.DeviceName != "name-A" {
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
		synctest.Wait()
		if !running(r, "B") {
			t.Fatalf("not running again: %+v", r.State())
		}
		r.Stop()
	})
}

func TestRunnerRetriesUntilDeviceAppears(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		env := &fakeEnv{defaultID: "A", openErr: ErrNoDevice}
		r := env.runner()
		r.Start(DefaultDeviceID)
		synctest.Wait()
		if st := r.State(); st.Phase != PhaseRetrying || !errors.Is(st.Err, ErrNoDevice) {
			t.Fatalf("%+v", st)
		}
		after(1750 * time.Millisecond) // attempts at 0, 0.5, 1 and 1.5 s
		if n := env.openCount(); n != 4 {
			t.Fatalf("%d attempts in 1.75 s, want 4", n)
		}
		env.setErr(nil)
		if r.State().Phase != PhaseRetrying {
			t.Fatalf("running before the next attempt: %+v", r.State())
		}
		after(500 * time.Millisecond)
		if !running(r, "A") {
			t.Fatalf("not running: %+v", r.State())
		}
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
	})
}

func TestRunnerReopensAfterDeviceLoss(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		env := &fakeEnv{defaultID: "A"}
		r := env.runner()
		r.Start("A")
		after(devicePeriod / 2) // between two periods from here on
		if !running(r, "A") {
			t.Fatalf("not running: %+v", r.State())
		}
		s1 := env.last()
		lost := error(ErrDeviceLost)
		s1.fail.Store(&lost)
		after(devicePeriod)
		if r.State().Phase != PhaseRetrying {
			t.Fatalf("state %+v", r.State())
		}
		if !s1.closed.Load() {
			t.Error("lost session not closed")
		}
		after(490 * time.Millisecond) // just short of the retry interval
		if env.openCount() != 1 {
			t.Fatalf("reopened too early (%d opens)", env.openCount())
		}
		after(devicePeriod)
		if !running(r, "A") || env.last() == s1 {
			t.Fatalf("not reopened: %+v", r.State())
		}
		r.Stop()
	})
}

func TestRunnerLiveDeviceChange(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		env := &fakeEnv{defaultID: "A"}
		r := env.runner()
		r.Start("A")
		synctest.Wait()
		if !running(r, "A") {
			t.Fatalf("not running on A: %+v", r.State())
		}
		r.SetDevice("B")
		after(devicePeriod)
		if !running(r, "B") {
			t.Fatalf("not running on B: %+v", r.State())
		}
		r.Stop()
	})
}

func TestRunnerFollowsDefault(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		env := &fakeEnv{defaultID: "A"}
		r := env.runner()
		r.Start(DefaultDeviceID)
		after(time.Second + devicePeriod/2)
		if !running(r, "A") {
			t.Fatalf("not running on A: %+v", r.State())
		}
		env.setDefault("B")
		after(time.Second - devicePeriod) // the default is polled every 2 s
		if !running(r, "A") {
			t.Fatalf("moved before the poll: %+v", r.State())
		}
		after(devicePeriod)
		if !running(r, "B") {
			t.Fatalf("did not follow to B: %+v", r.State())
		}
		r.Stop()

		// An explicit device does not follow default changes.
		env2 := &fakeEnv{defaultID: "A"}
		r2 := env2.runner()
		r2.Start("A")
		synctest.Wait()
		env2.setDefault("B")
		after(time.Minute)
		if !running(r2, "A") || env2.openCount() != 1 {
			t.Errorf("explicit device moved: %+v opens=%d", r2.State(), env2.openCount())
		}
		r2.Stop()
	})
}

func TestRunnerStopDuringRetryIsPrompt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		env := &fakeEnv{openErr: ErrAccessDenied}
		r := newRunner(runnerConfig{open: env.open, onState: env.onState, retry: 10 * time.Second})
		r.Start(DefaultDeviceID)
		synctest.Wait()
		if r.State().Phase != PhaseRetrying {
			t.Fatalf("state %+v", r.State())
		}
		start := time.Now()
		r.Stop()
		if d := time.Since(start); d != 0 {
			t.Fatalf("Stop took %v, it waited for the retry timer", d)
		}
	})
}

func TestRunnerThreadInitCleanup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var inited, cleaned atomic.Bool
		env := &fakeEnv{defaultID: "A"}
		r := newRunner(runnerConfig{
			open: env.open,
			initThread: func() func() {
				inited.Store(true)
				return func() { time.Sleep(time.Second); cleaned.Store(true) } // Stop must wait for it
			},
		})
		r.Start("A")
		synctest.Wait()
		if r.State().Phase != PhaseRunning {
			t.Fatalf("state %+v", r.State())
		}
		r.Stop()
		if !inited.Load() || !cleaned.Load() {
			t.Fatal("thread hooks not run")
		}
	})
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
