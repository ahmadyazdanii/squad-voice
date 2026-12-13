package ui

import (
	"image"
	"sync"
	"testing"
	"time"

	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"

	"squadvoice/internal/engine"
	"squadvoice/internal/update"
)

type fakeUpdate struct {
	mu     sync.Mutex
	st     update.Status
	later  bool
	calls  []string
	opened string
}

func (f *fakeUpdate) Status() update.Status { f.mu.Lock(); defer f.mu.Unlock(); return f.st }
func (f *fakeUpdate) rec(s string)          { f.mu.Lock(); f.calls = append(f.calls, s); f.mu.Unlock() }
func (f *fakeUpdate) CheckNow()             { f.rec("check") }
func (f *fakeUpdate) SetAuto(on bool) {
	f.mu.Lock()
	f.calls = append(f.calls, map[bool]string{true: "auto-on", false: "auto-off"}[on])
	f.mu.Unlock()
}
func (f *fakeUpdate) InstallNow()        { f.rec("install") }
func (f *fakeUpdate) InstallAfterLeave() { f.rec("later"); f.mu.Lock(); f.later = true; f.mu.Unlock() }
func (f *fakeUpdate) AfterLeave() bool   { f.mu.Lock(); defer f.mu.Unlock(); return f.later }
func (f *fakeUpdate) OpenPage(u string)  { f.mu.Lock(); f.opened = u; f.mu.Unlock() }
func (f *fakeUpdate) did(s string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		if c == s {
			return true
		}
	}
	return false
}

func readyStatus() update.Status {
	return update.Status{State: update.StateReady, Version: "1.4.0", Current: "1.3.0", Auto: true,
		LastCheck: time.Now().Add(-5 * time.Minute), LastResult: "Version 1.4.0 is ready to install."}
}

func withUpdate(a *App, st update.Status) *fakeUpdate {
	f := &fakeUpdate{st: st}
	a.upd = f
	return f
}

func frameOf(a *App, w, h int) {
	var ops op.Ops
	for i := 0; i < 2; i++ {
		ops.Reset()
		a.Layout(layout.Context{Ops: &ops, Now: time.Now(), Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1}, Constraints: layout.Exact(image.Pt(w, h))})
	}
}

func TestUpdateRoomNoticeButtons(t *testing.T) {
	a := roomApp(calmRoom())
	f := withUpdate(a, readyStatus())
	frameOf(a, 420, 640)
	a.updUI.roomNow.Click()
	frameOf(a, 420, 640)
	// InstallNow runs in a goroutine.
	deadline := time.Now().Add(2 * time.Second)
	for !f.did("install") && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !f.did("install") {
		t.Fatal("Update now did not install")
	}
	a.updUI.roomLater.Click()
	frameOf(a, 420, 640)
	if !f.did("later") || !f.AfterLeave() {
		t.Fatal("After I leave not recorded")
	}
}

func TestUpdateNoticeOnlyWhenReady(t *testing.T) {
	a := roomApp(calmRoom())
	for _, st := range []update.Status{{State: update.StateIdle}, {State: update.StateChecking}, {State: update.StateDownloading, Version: "1.4.0"},
		{State: update.StateError}, {State: update.StateDisabled, DisabledReason: "x"}} {
		withUpdate(a, st)
		if a.roomUpdateNotice(calmRoom()) != nil {
			t.Fatalf("notice for %v", st.State)
		}
		if a.updateReady() {
			t.Fatalf("dot for %v", st.State)
		}
	}
	a.upd = nil
	if a.roomUpdateNotice(calmRoom()) != nil || a.updateReady() {
		t.Fatal("update UI without an updater")
	}
	withUpdate(a, readyStatus())
	if !a.updateReady() || a.roomUpdateNotice(calmRoom()) == nil {
		t.Fatal("ready update not shown")
	}
}

func TestUpdateHomeBannerRestart(t *testing.T) {
	a := newShotApp(&fakeBackend{})
	f := withUpdate(a, readyStatus())
	frameOf(a, 420, 640)
	a.updUI.homeRestart.Click()
	frameOf(a, 420, 640)
	deadline := time.Now().Add(2 * time.Second)
	for !f.did("install") && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !f.did("install") {
		t.Fatal("Restart to update did nothing")
	}
}

func TestUpdateManualOpensPage(t *testing.T) {
	a := newShotApp(&fakeBackend{})
	st := update.Status{State: update.StateManual, Version: "1.4.0", ReleaseURL: update.ReleasePageURL("v1.4.0")}
	f := withUpdate(a, st)
	frameOf(a, 420, 640)
	a.updUI.homeOpen.Click()
	frameOf(a, 420, 640)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		f.mu.Lock()
		o := f.opened
		f.mu.Unlock()
		if o != "" {
			if o != st.ReleaseURL {
				t.Fatal(o)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("page not opened")
}

func TestUpdateSettingsCard(t *testing.T) {
	a := settingsApp(pageGeneral, func(s *engine.Snapshot) {}, nil)
	f := withUpdate(a, update.Status{State: update.StateIdle, Auto: true, LastResult: "You have the latest version.", LastCheck: time.Now()})
	frameOf(a, 420, 700)
	a.updUI.cardCheck.Click()
	a.settings.updAuto.Update(layout.Context{}) // no-op: just make sure the widget exists
	frameOf(a, 420, 700)
	deadline := time.Now().Add(2 * time.Second)
	for !f.did("check") && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !f.did("check") {
		t.Fatal("Check now did nothing")
	}
	// Disabled build: the button does nothing and the reason is shown.
	st := update.Status{State: update.StateDisabled, DisabledReason: "This build has no update key, so updates are turned off."}
	if got := updateStatusText(st); got != st.DisabledReason {
		t.Fatal(got)
	}
	for _, s := range []update.Status{st, readyStatus(), {State: update.StateChecking}, {State: update.StateDownloading, Version: "1.4.0"},
		{State: update.StateError, LastResult: "Could not check for updates: x"}, {State: update.StateManual, Version: "1.4.0"}} {
		f.mu.Lock()
		f.st = s
		f.mu.Unlock()
		frameOf(a, 340, 700)
	}
}

func TestResumingAndHostUpdatingText(t *testing.T) {
	if connectingTitle(engine.Snapshot{Resuming: "Updating… rejoining"}) != "Updating… rejoining" {
		t.Fatal("title")
	}
	if connectingTitle(engine.Snapshot{}) != "Connecting…" {
		t.Fatal("plain title")
	}
	sn := calmRoom()
	sn.Phase, sn.HostUpdating = engine.PhaseReconnecting, true
	a := roomApp(sn)
	frameOf(a, 420, 640)
	if len(a.roomNotices(sn)) == 0 {
		t.Fatal("no notice while the host updates")
	}
}
