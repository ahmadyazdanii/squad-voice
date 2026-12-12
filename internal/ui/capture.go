package ui

import (
	"sync"

	"squadvoice/internal/screen"
)

// Our own windows (the main window and every viewer window) are kept out of
// screen capture only while that matters: this user is sharing a whole screen
// (also while the share is paused) and the option "Hide SquadVoice from the
// share" is on. Then a share of the screen never shows the share's own
// windows, and viewers do not see themselves in a hall of mirrors. In every
// other case (not sharing, sharing a single window, option off) the windows
// carry WDA_NONE, so PrintScreen, the Snipping Tool, OBS and Discord see them
// like any other window. Older Windows versions cannot exclude windows from
// capture; the windows are then simply visible, which is harmless.

// wantExcluded is the whole decision: whether our windows are excluded from
// capture, given whether this user is sharing, what is shared and the option.
func wantExcluded(sharing bool, kind screen.Kind, option bool) bool {
	return sharing && kind == screen.KindMonitor && option
}

// captureTracker applies the wanted capture state to our windows and
// remembers what it applied to each HWND, so nothing is applied twice. The
// zero value is ready to use and applies with screen.SetCaptureExcluded.
//
// set is cheap and meant for the UI goroutine: it never calls Windows. When
// something has to change it returns true, and the caller runs flush on
// another goroutine (the calls are quick, but must stay off the UI event
// goroutine). add and forget are for window goroutines.
type captureTracker struct {
	mu      sync.Mutex
	want    bool
	applied map[uintptr]bool // last applied state per window
	apply   func(hwnd uintptr, excluded bool) error

	applyMu sync.Mutex // serializes flushes so states cannot be applied out of order
}

// set records the wanted state and reports whether any window differs from it.
func (t *captureTracker) set(want bool) (pending bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.want = want
	return t.pendingLocked()
}

func (t *captureTracker) pendingLocked() bool {
	for _, got := range t.applied {
		if got != t.want {
			return true
		}
	}
	return false
}

// add registers a window. A new window starts with WDA_NONE, so it is only
// touched when the current state is "excluded". It reports whether a flush
// is needed.
func (t *captureTracker) add(hwnd uintptr) (pending bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.applied == nil {
		t.applied = map[uintptr]bool{}
	}
	if _, ok := t.applied[hwnd]; !ok {
		t.applied[hwnd] = false
	}
	return t.pendingLocked()
}

// forget drops a window that is gone.
func (t *captureTracker) forget(hwnd uintptr) {
	t.mu.Lock()
	delete(t.applied, hwnd)
	t.mu.Unlock()
}

// flush applies the wanted state to every window that is not in it yet. It
// blocks in the Windows calls, so call it off the UI goroutine. A failed call
// (an old Windows) is not retried until the wanted state changes again.
func (t *captureTracker) flush() {
	t.applyMu.Lock()
	defer t.applyMu.Unlock()
	t.mu.Lock()
	want := t.want
	var todo []uintptr
	for h, got := range t.applied {
		if got != want {
			todo = append(todo, h)
			t.applied[h] = want
		}
	}
	apply := t.apply
	t.mu.Unlock()
	if apply == nil {
		apply = screen.SetCaptureExcluded
	}
	for _, h := range todo {
		_ = apply(h, want)
	}
}

// syncCapture brings the capture state of our windows in line with the share
// and the option. It is cheap, and safe to call on every frame and engine
// change.
func (a *App) syncCapture(sharing bool, kind screen.Kind) {
	if a.capt.set(wantExcluded(sharing, kind, a.cfg.Get().ShareHideApp)) {
		go a.capt.flush()
	}
}

// captureWindow registers a new window (its handle just became known) and
// gives it the current state. It runs on its own goroutine.
func (a *App) captureWindow(hwnd uintptr) {
	if a.capt.add(hwnd) {
		a.capt.flush()
	}
}
