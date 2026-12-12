package ui

import (
	"image"
	"testing"
	"time"

	"gioui.org/io/input"
	"gioui.org/io/key"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"
)

func TestStepTab(t *testing.T) {
	if stepTab(tabGeneral, false) != tabAudio || stepTab(tabHosting, false) != tabGeneral {
		t.Error("forward")
	}
	if stepTab(tabGeneral, true) != tabHosting || stepTab(tabVoice, true) != tabAudio {
		t.Error("backward")
	}
	if stepTab(tabScreen, false) != tabMusic || stepTab(tabMusic, false) != tabShortcuts || stepTab(tabShortcuts, true) != tabMusic {
		t.Error("the Music tab sits between Screen and Shortcuts")
	}
	if tabMusic.meterPage() {
		t.Error("Music has no live numbers")
	}
}

// settingsFrames runs layouts of the settings screen with a real input router,
// so that key events reach it.
type settingsFrames struct {
	t   *testing.T
	a   *App
	r   input.Router
	ops op.Ops
}

func (f *settingsFrames) frame() {
	f.ops.Reset()
	gtx := layout.Context{Ops: &f.ops, Now: time.Now(), Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1},
		Constraints: layout.Exact(image.Pt(420, 700)), Source: f.r.Source()}
	f.a.Layout(gtx)
	f.r.Frame(&f.ops)
}

func (f *settingsFrames) press(name key.Name, mods key.Modifiers) {
	f.r.Queue(key.Event{Name: name, Modifiers: mods, State: key.Press})
	f.frame()
}

func TestSettingsTabNavigation(t *testing.T) {
	a := newShotApp(quiet0())
	f := &settingsFrames{t: t, a: a}
	a.openSettings()
	f.frame() // registers the key filters
	st := &a.settings
	if st.tab != tabGeneral {
		t.Fatalf("opens on %v", st.tab)
	}
	f.press(key.NameTab, key.ModCtrl)
	if st.tab != tabAudio {
		t.Fatalf("Ctrl+Tab: %v", st.tab)
	}
	f.press(key.NameTab, key.ModCtrl)
	f.press(key.NameTab, key.ModCtrl|key.ModShift)
	if st.tab != tabAudio {
		t.Fatalf("Ctrl+Tab, Ctrl+Shift+Tab: %v", st.tab)
	}
	f.press(key.NameTab, key.ModCtrl|key.ModShift)
	f.press(key.NameTab, key.ModCtrl|key.ModShift)
	if st.tab != tabHosting {
		t.Fatalf("wraps backwards to %v", st.tab)
	}
	f.press(key.NameTab, key.ModCtrl)
	if st.tab != tabGeneral {
		t.Fatalf("wraps forwards to %v", st.tab)
	}
	f.press(key.NameTab, 0) // plain Tab moves focus, not the page
	if st.tab != tabGeneral {
		t.Fatalf("plain Tab changed the page to %v", st.tab)
	}
	// The page is kept when Settings is closed and opened again.
	st.tab = tabShortcuts
	f.press(key.NameEscape, 0)
	if st.open {
		t.Fatal("Esc did not close Settings")
	}
	a.openSettings()
	if st.tab != tabShortcuts {
		t.Fatalf("reopened on %v, want the last page", st.tab)
	}
	// While a shortcut is being captured the keys do nothing.
	f.frame()
	a.mu.Lock()
	st.capturing = 1
	a.mu.Unlock()
	f.press(key.NameEscape, 0)
	f.press(key.NameTab, key.ModCtrl)
	if !st.open || st.tab != tabShortcuts {
		t.Fatalf("keys acted during capture: open=%v tab=%v", st.open, st.tab)
	}
}

func TestSettingsTabClick(t *testing.T) {
	a := newShotApp(quiet0())
	a.settings.open = true
	for i := range a.settings.tabBtn {
		a.settings.tab = settingsTab(i)
		var ops op.Ops
		gtx := layout.Context{Ops: &ops, Now: time.Now(), Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1}, Constraints: layout.Exact(image.Pt(340, 600))}
		if d := a.Layout(gtx); d.Size.X <= 0 {
			t.Fatalf("page %d did not lay out", i)
		}
	}
}
