package audio

import (
	"sync"
	"time"
)

// session is one open device stream. Implementations are platform specific;
// the runner only needs this much, which keeps it testable with fakes.
type session interface {
	ID() string
	Name() string
	// Pump waits up to maxWait for device events and moves audio. It must
	// return promptly (well within maxWait) when woken, and return an error
	// when the device is gone or stalled.
	Pump(maxWait time.Duration) error
	Close()
}

type runnerConfig struct {
	open       func(id string) (session, error)
	defaultID  func() (string, error)
	signal     func()                  // wakes a blocked Pump; may be nil
	initThread func() (cleanup func()) // runs on the audio goroutine; may be nil
	onState    func(State)
	retry      time.Duration // reopen interval after failure (default 500 ms)
	poll       time.Duration // default-device poll interval (default 2 s)
	pumpWait   time.Duration // default 100 ms
}

// runner owns the audio goroutine: open, pump, reopen on loss, follow the
// default device, switch devices on request, and stop cleanly.
type runner struct {
	cfg runnerConfig

	mu      sync.Mutex
	want    string
	stop    bool
	changed bool
	running bool
	state   State
	done    chan struct{}
	wake    chan struct{}
}

func newRunner(cfg runnerConfig) *runner {
	if cfg.retry == 0 {
		cfg.retry = 500 * time.Millisecond
	}
	if cfg.poll == 0 {
		cfg.poll = 2 * time.Second
	}
	if cfg.pumpWait == 0 {
		cfg.pumpWait = 100 * time.Millisecond
	}
	return &runner{cfg: cfg, wake: make(chan struct{}, 1)}
}

func (r *runner) State() State {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.state
}

// Start launches the audio goroutine; if already running it behaves like SetDevice.
func (r *runner) Start(id string) {
	r.mu.Lock()
	if r.running {
		r.mu.Unlock()
		r.SetDevice(id)
		return
	}
	r.running, r.stop, r.changed, r.want = true, false, false, id
	r.done = make(chan struct{})
	select {
	case <-r.wake:
	default:
	}
	done := r.done
	r.mu.Unlock()
	go r.loop(done)
}

func (r *runner) SetDevice(id string) {
	r.mu.Lock()
	if r.want != id {
		r.want, r.changed = id, true
	}
	r.mu.Unlock()
	r.poke()
}

// Stop ends the goroutine and waits for it. Safe to call repeatedly.
func (r *runner) Stop() {
	r.mu.Lock()
	if !r.running {
		r.mu.Unlock()
		return
	}
	r.stop = true
	done := r.done
	r.mu.Unlock()
	r.poke()
	<-done
}

func (r *runner) poke() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
	if r.cfg.signal != nil {
		r.cfg.signal()
	}
}

// interrupted reports (and consumes) a pending stop or device change.
func (r *runner) interrupted() (stop bool, id string, changed bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	changed = r.changed
	r.changed = false
	return r.stop, r.want, changed
}

func (r *runner) emit(s State) {
	r.mu.Lock()
	old := r.state
	r.state = s
	r.mu.Unlock()
	if r.cfg.onState == nil {
		return
	}
	sameErr := (old.Err == nil && s.Err == nil) || (old.Err != nil && s.Err != nil && old.Err.Error() == s.Err.Error())
	if old.Phase == s.Phase && old.DeviceID == s.DeviceID && sameErr {
		return
	}
	r.cfg.onState(s)
}

func (r *runner) loop(done chan struct{}) {
	defer close(done) // last: Stop returns only after the thread is cleaned up
	if r.cfg.initThread != nil {
		cleanup := r.cfg.initThread()
		defer cleanup()
	}
	defer func() {
		r.mu.Lock()
		r.running = false
		r.mu.Unlock()
		r.emit(State{Phase: PhaseStopped})
	}()

	r.emit(State{Phase: PhaseOpening})
	for {
		stop, id, _ := r.interrupted()
		if stop {
			return
		}
		sess, err := r.cfg.open(id)
		if err != nil {
			r.emit(State{Phase: PhaseRetrying, Err: err})
			if !r.sleep(r.cfg.retry) {
				return
			}
			continue
		}
		r.emit(State{Phase: PhaseRunning, DeviceID: sess.ID(), DeviceName: sess.Name()})
		stopped, err := r.pumpLoop(sess, id)
		sess.Close()
		if stopped {
			return
		}
		if err != nil {
			r.emit(State{Phase: PhaseRetrying, Err: err})
			if !r.sleep(r.cfg.retry) {
				return
			}
		}
		// err == nil: device change requested or default moved; reopen at once.
	}
}

// pumpLoop runs until stop (true), device change / default change (false, nil)
// or a device error (false, err).
func (r *runner) pumpLoop(sess session, openedFor string) (stopped bool, err error) {
	lastPoll := time.Now()
	for {
		if err := sess.Pump(r.cfg.pumpWait); err != nil {
			return false, err
		}
		stop, want, changed := r.interrupted()
		if stop {
			return true, nil
		}
		if changed && want != openedFor {
			return false, nil
		}
		if openedFor == DefaultDeviceID && r.cfg.defaultID != nil && time.Since(lastPoll) >= r.cfg.poll {
			lastPoll = time.Now()
			if id, derr := r.cfg.defaultID(); derr == nil && id != "" && id != sess.ID() {
				return false, nil
			}
		}
	}
}

// sleep waits d or until woken; it returns false when asked to stop.
func (r *runner) sleep(d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	for {
		select {
		case <-t.C:
			stop, _, _ := r.interrupted()
			return !stop
		case <-r.wake:
			stop, _, changed := r.interrupted()
			if stop {
				return false
			}
			if changed {
				return true // reopen immediately for the new device
			}
		}
	}
}
