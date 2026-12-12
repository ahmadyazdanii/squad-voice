package ui

import (
	"sync"
	"testing"

	"squadvoice/internal/config"
	"squadvoice/internal/screen"
)

func TestWantExcluded(t *testing.T) {
	for _, sharing := range []bool{false, true} {
		for _, kind := range []screen.Kind{screen.KindMonitor, screen.KindWindow} {
			for _, option := range []bool{false, true} {
				want := sharing && kind == screen.KindMonitor && option
				if got := wantExcluded(sharing, kind, option); got != want {
					t.Errorf("wantExcluded(sharing=%v, kind=%v, option=%v) = %v, want %v", sharing, kind, option, got, want)
				}
			}
		}
	}
	// The one case that hides our windows, spelled out.
	if !wantExcluded(true, screen.KindMonitor, true) {
		t.Error("sharing a screen with the option on must exclude")
	}
	if wantExcluded(false, screen.KindMonitor, true) || wantExcluded(true, screen.KindWindow, true) || wantExcluded(true, screen.KindMonitor, false) {
		t.Error("not sharing, sharing a window or the option off must not exclude")
	}
}

type applyCall struct {
	hwnd     uintptr
	excluded bool
}

type fakeApply struct {
	mu    sync.Mutex
	calls []applyCall
}

func (f *fakeApply) apply(h uintptr, ex bool) error {
	f.mu.Lock()
	f.calls = append(f.calls, applyCall{h, ex})
	f.mu.Unlock()
	return nil
}

// take returns the calls so far and forgets them.
func (f *fakeApply) take() []applyCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.calls
	f.calls = nil
	return c
}

// step is set(want) followed by the flush the UI would run on a goroutine.
func step(tr *captureTracker, want bool) {
	if tr.set(want) {
		tr.flush()
	}
}

func TestCaptureTrackerNoRedundantCalls(t *testing.T) {
	var f fakeApply
	tr := &captureTracker{apply: f.apply}

	// Windows that appear while not sharing are already in WDA_NONE: no call.
	for _, h := range []uintptr{10, 20} {
		if tr.add(h) {
			t.Fatalf("window %d needs a flush while not sharing", h)
		}
	}
	for i := 0; i < 5; i++ { // a frame loop
		step(tr, false)
	}
	if c := f.take(); len(c) != 0 {
		t.Fatalf("calls while not sharing: %v", c)
	}

	// A share of a screen starts: each window once.
	step(tr, true)
	c := f.take()
	if len(c) != 2 {
		t.Fatalf("calls at share start = %v, want one per window", c)
	}
	seen := map[uintptr]bool{}
	for _, x := range c {
		if !x.excluded || seen[x.hwnd] {
			t.Fatalf("bad call %+v in %v", x, c)
		}
		seen[x.hwnd] = true
	}
	// Every frame and every engine change repeats the same state: nothing.
	for i := 0; i < 100; i++ {
		step(tr, true)
	}
	// The same window announced again (repeated view events): nothing.
	if tr.add(10) {
		t.Fatal("known window needs a flush")
	}
	tr.flush()
	if c := f.take(); len(c) != 0 {
		t.Fatalf("redundant calls: %v", c)
	}

	// The share stops: each window back to none, once.
	step(tr, false)
	step(tr, false)
	c = f.take()
	if len(c) != 2 || c[0].excluded || c[1].excluded {
		t.Fatalf("calls at share stop = %v", c)
	}
}

func TestCaptureTrackerNewWindowGetsCurrentState(t *testing.T) {
	var f fakeApply
	tr := &captureTracker{apply: f.apply}
	tr.add(1)
	step(tr, true)
	f.take()

	// A viewer window opens while sharing a screen: it is excluded at once,
	// and only that window is touched.
	if !tr.add(2) {
		t.Fatal("a new window during an excluded share needs a flush")
	}
	tr.flush()
	if c := f.take(); len(c) != 1 || c[0] != (applyCall{2, true}) {
		t.Fatalf("new window calls = %v, want only {2 true}", c)
	}

	// While the state is "not excluded" a new window needs nothing, also
	// after the share stopped.
	step(tr, false)
	f.take()
	if tr.add(3) {
		t.Fatal("a new window while not sharing needs a flush")
	}
	tr.flush()
	if c := f.take(); len(c) != 0 {
		t.Fatalf("calls for a window created while not sharing: %v", c)
	}

	// A closed window is forgotten and never touched again; its handle may be
	// reused by a later window, which starts from WDA_NONE.
	step(tr, true)
	f.take()
	tr.forget(2)
	step(tr, false)
	for _, x := range f.take() {
		if x.hwnd == 2 {
			t.Fatalf("forgotten window touched: %+v", x)
		}
	}
	if tr.add(2) {
		t.Fatal("reused handle needs a flush while not sharing")
	}
}

func TestCaptureTrackerPauseKeepsExclusion(t *testing.T) {
	// Pausing a share keeps MyShare.Active, so the state does not change.
	var f fakeApply
	tr := &captureTracker{apply: f.apply}
	tr.add(1)
	step(tr, wantExcluded(true, screen.KindMonitor, true))
	f.take()
	step(tr, wantExcluded(true, screen.KindMonitor, true)) // paused
	if c := f.take(); len(c) != 0 {
		t.Fatalf("pause changed the capture state: %v", c)
	}
}

// The App level: the engine's share state and the option decide, and changing
// the option in the middle of a share applies at once.
func TestAppSyncCapture(t *testing.T) {
	a := newShotApp(&fakeBackend{snap: roomSnap()})
	var f fakeApply
	a.capt.apply = f.apply
	a.capt.add(7)

	// syncCapture is what the frame loop runs; it flushes on a goroutine, and
	// the explicit flush makes the test deterministic (it waits for it).
	sync := func(sharing bool, kind screen.Kind) {
		a.syncCapture(sharing, kind)
		a.capt.flush()
	}
	if !a.cfg.Get().ShareHideApp {
		t.Fatal("the option must default to on")
	}
	sync(true, screen.KindWindow)
	if c := f.take(); len(c) != 0 {
		t.Fatalf("sharing a window excluded our windows: %v", c)
	}
	sync(true, screen.KindMonitor)
	if c := f.take(); len(c) != 1 || !c[0].excluded {
		t.Fatalf("sharing a screen: %v", c)
	}
	a.cfg.Update(func(s *config.Settings) { s.ShareHideApp = false }) // Settings, live
	sync(true, screen.KindMonitor)
	if c := f.take(); len(c) != 1 || c[0].excluded {
		t.Fatalf("option turned off during a share: %v", c)
	}
	a.cfg.Update(func(s *config.Settings) { s.ShareHideApp = true })
	sync(true, screen.KindMonitor)
	sync(false, screen.KindMonitor)
	if c := f.take(); len(c) != 2 || !c[0].excluded || c[1].excluded {
		t.Fatalf("on, then stop: %v", c)
	}
}
