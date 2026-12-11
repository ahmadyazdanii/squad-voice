package hotkey

import (
	"context"
	"sync"
	"time"
)

// Event is a press or release of an action's binding.
type Event struct {
	Action Action
	Down   bool
}

// Tracker turns key states into press/release events. It holds no OS state,
// so it is testable with a fake key state function.
type Tracker struct {
	binds [NumActions]Binding
	// suppress holds an action off until its key was seen released once, so a key
	// that was just captured does not fire from the same press.
	suppress [NumActions]bool
	down     [NumActions]bool
	buf      [NumActions]Event
}

// SetBindings replaces the bindings. An action that is held and loses its
// binding is released on the next Poll.
func (t *Tracker) SetBindings(b [NumActions]Binding) {
	for a := range b {
		if b[a] != t.binds[a] {
			t.suppress[a] = !b[a].IsZero()
		}
	}
	t.binds = b
}

// Poll queries only the keys that are bound and returns the changes since the
// last call. The returned slice is reused by the next call.
func (t *Tracker) Poll(isDown func(vk uint8) bool) []Event {
	n := 0
	for a := Action(0); a < NumActions; a++ {
		b := t.binds[a]
		held := false
		if !b.IsZero() {
			held = isDown(b.Key) &&
				(b.Mods&ModCtrl == 0 || isDown(VKControl)) &&
				(b.Mods&ModShift == 0 || isDown(VKShift)) &&
				(b.Mods&ModAlt == 0 || isDown(VKMenu))
		}
		if t.suppress[a] {
			if held {
				held = false
			} else {
				t.suppress[a] = false
			}
		}
		if held != t.down[a] {
			t.down[a] = held
			t.buf[n] = Event{Action: a, Down: held}
			n++
		}
	}
	return t.buf[:n]
}

// Held reports whether an action is currently held.
func (t *Tracker) Held(a Action) bool { return t.down[a] }

// Listener polls a Tracker on a timer.
type Listener struct {
	keyState func(vk uint8) bool
	interval time.Duration
	onEvent  func(Event)

	mu      sync.Mutex
	tracker Tracker
	cancel  context.CancelFunc
	done    chan struct{}
}

// DefaultInterval is the polling period required by the specification.
const DefaultInterval = 15 * time.Millisecond

// NewListener creates a stopped listener. keyState nil uses the system key
// state; interval zero uses DefaultInterval.
func NewListener(keyState func(vk uint8) bool, interval time.Duration, onEvent func(Event)) *Listener {
	if keyState == nil {
		keyState = SystemKeyState
	}
	if interval <= 0 {
		interval = DefaultInterval
	}
	return &Listener{keyState: keyState, interval: interval, onEvent: onEvent}
}

// SetBindings updates the bindings, effective on the next poll.
func (l *Listener) SetBindings(b [NumActions]Binding) {
	l.mu.Lock()
	l.tracker.SetBindings(b)
	l.mu.Unlock()
}

// Start begins polling. It does nothing when already running.
func (l *Listener) Start() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.cancel != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	l.cancel = cancel
	l.done = make(chan struct{})
	go l.run(ctx, l.done)
}

// Stop ends polling and releases any held action. Safe to call repeatedly.
func (l *Listener) Stop() {
	l.mu.Lock()
	cancel, done := l.cancel, l.done
	l.cancel = nil
	l.mu.Unlock()
	if cancel == nil {
		return
	}
	cancel()
	<-done
	l.mu.Lock()
	var rel []Event
	for a := Action(0); a < NumActions; a++ {
		if l.tracker.down[a] {
			l.tracker.down[a] = false
			rel = append(rel, Event{Action: a})
		}
	}
	l.mu.Unlock()
	for _, e := range rel {
		l.onEvent(e)
	}
}

func (l *Listener) run(ctx context.Context, done chan struct{}) {
	defer close(done)
	tk := time.NewTicker(l.interval)
	defer tk.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tk.C:
		}
		l.mu.Lock()
		evs := l.tracker.Poll(l.keyState)
		var local [NumActions]Event
		n := copy(local[:], evs)
		l.mu.Unlock()
		for _, e := range local[:n] {
			l.onEvent(e)
		}
	}
}

// Capturer finds the next key the user presses, for rebinding. Keys that are
// already down when it starts (the click that began the rebinding) are ignored
// until released. A modifier key (Ctrl, Shift, Alt, left or right) pressed and
// released on its own becomes a binding; pressed together with another key it
// is part of a combination such as Ctrl+M.
type Capturer struct {
	ignore  [256]bool
	init    bool
	pending uint8 // last lone modifier pressed, bound when all keys are released
}

// IsModifierKey reports whether vk is a left/right specific modifier key.
func IsModifierKey(vk uint8) bool { return vk >= 0xA0 && vk <= 0xA5 }

// Feed examines the key state. done is true when a binding was captured or
// the capture was cancelled with Escape (cancelled).
func (c *Capturer) Feed(isDown func(vk uint8) bool) (b Binding, done, cancelled bool) {
	var found uint8
	modDown := false
	for vk := 1; vk < 255; vk++ {
		k := uint8(vk)
		if !Bindable(k) {
			continue
		}
		d := isDown(k)
		if !c.init {
			c.ignore[k] = d
			continue
		}
		if !d {
			c.ignore[k] = false
			continue
		}
		if c.ignore[k] {
			continue
		}
		if IsModifierKey(k) {
			modDown = true
			c.pending = k
			continue
		}
		if found == 0 {
			found = k
		}
	}
	if !c.init {
		c.init = true
		return Binding{}, false, false
	}
	if found == 0 {
		if c.pending != 0 && !modDown {
			// Every key is up again and only modifiers were used.
			return Binding{Key: c.pending}, true, false
		}
		return Binding{}, false, false
	}
	if found == VKEscape {
		return Binding{}, true, true
	}
	var mods uint8
	if isDown(VKControl) {
		mods |= ModCtrl
	}
	if isDown(VKShift) {
		mods |= ModShift
	}
	if isDown(VKMenu) {
		mods |= ModAlt
	}
	return Binding{Key: found, Mods: mods}, true, false
}

// Capture polls until the user presses a bindable key, or ctx is cancelled.
// ok is false on cancel or Escape.
func Capture(ctx context.Context, keyState func(vk uint8) bool, interval time.Duration) (b Binding, ok bool) {
	if keyState == nil {
		keyState = SystemKeyState
	}
	if interval <= 0 {
		interval = DefaultInterval
	}
	var c Capturer
	tk := time.NewTicker(interval)
	defer tk.Stop()
	for {
		if b, done, cancelled := c.Feed(keyState); done {
			return b, !cancelled
		}
		select {
		case <-ctx.Done():
			return Binding{}, false
		case <-tk.C:
		}
	}
}
