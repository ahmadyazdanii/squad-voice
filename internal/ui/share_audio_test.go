package ui

import (
	"image"
	"strings"
	"testing"
	"time"

	"gioui.org/f32"
	"gioui.org/io/input"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"

	"squadvoice/internal/config"
	"squadvoice/internal/engine"
	"squadvoice/internal/share"
)

// frames lays out a window with a real input router so that clicks arrive.
type frames struct {
	r   input.Router
	ops op.Ops
	w   int
	h   int
}

func (f *frames) frame(l layouter) {
	f.ops.Reset()
	gtx := layout.Context{Ops: &f.ops, Now: time.Now(), Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1},
		Constraints: layout.Exact(image.Pt(f.w, f.h)), Source: f.r.Source()}
	l.Layout(gtx)
	f.r.Frame(&f.ops)
}

func (f *frames) click(l layouter, p image.Point) {
	pt := pointer.Event{Source: pointer.Mouse, Position: f32.Pt(float32(p.X), float32(p.Y)), Buttons: pointer.ButtonPrimary}
	pt.Kind = pointer.Move
	f.r.Queue(pt)
	pt.Kind = pointer.Press
	f.r.Queue(pt)
	f.frame(l)
	pt.Kind = pointer.Release
	pt.Buttons = 0
	f.r.Queue(pt)
	f.frame(l)
	f.frame(l)
}

func TestShareSoundText(t *testing.T) {
	ok := engine.Snapshot{ShareCaps: engine.ShareCapsView{AudioSupported: true}}
	if got := shareSoundDesc(ok, 0); got != "Only this app's sound is sent." {
		t.Errorf("windows tab: %q", got)
	}
	if got := shareSoundDesc(ok, 1); got != "Your computer's sound is sent, without SquadVoice." {
		t.Errorf("screens tab: %q", got)
	}
	if got := shareSoundDesc(ok, -1); !strings.Contains(got, "without SquadVoice") || !strings.Contains(got, "only that app") {
		t.Errorf("settings: %q", got)
	}
	no := engine.Snapshot{ShareCaps: engine.ShareCapsView{AudioReason: "Needs Windows 10 version 2004 or newer."}}
	for tab := -1; tab <= 1; tab++ {
		if got := shareSoundDesc(no, tab); got != "Needs Windows 10 version 2004 or newer." {
			t.Errorf("unsupported, tab %d: %q", tab, got)
		}
	}
	if got := shareSoundDesc(engine.Snapshot{}, 0); got == "" {
		t.Error("unsupported without a reason shows nothing")
	}
	if shareSoundTitle != "Share sound" {
		t.Errorf("title %q", shareSoundTitle)
	}
	for _, c := range []struct {
		my   engine.MyShareView
		want string
	}{
		{engine.MyShareView{Audio: true, AudioKbps: 96}, "On"},
		{engine.MyShareView{}, "Off"},
		{engine.MyShareView{AudioNote: "It closed."}, "Off. It closed."},
	} {
		if got := soundText(c.my); got != c.want {
			t.Errorf("soundText(%+v) = %q, want %q", c.my, got, c.want)
		}
	}
}

// clickToggle searches the picker for the Share sound toggle by clicking down
// its right edge, and reports whether the setting changed.
func clickToggle(t *testing.T, a *App, f *frames, from, to int, changed func() bool) bool {
	t.Helper()
	for y := from; y < to; y += 3 {
		f.click(a, image.Pt(f.w-40, y))
		if changed() {
			return true
		}
	}
	return false
}

// The toggle in the picker saves at once, on both tabs, and a disabled one
// cannot be used.
func TestPickerShareSoundToggle(t *testing.T) {
	for tab := 0; tab <= 1; tab++ {
		a, _ := func() (*App, *fakeBackend) {
			fb := &fakeBackend{snap: shareRoom(false), sources: fakeSources()}
			return newShotApp(fb), fb
		}()
		a.share.sheet, a.share.tab = sheetPicker, tab
		a.share.sources, a.share.loaded = fakeSources(), true
		f := &frames{w: 420, h: 700}
		f.frame(a)
		if a.cfg.Get().ShareAudio {
			t.Fatal("share sound is on by default")
		}
		// Nothing above the toggle area flips it before the click that does.
		if !clickToggle(t, a, f, 380, 690, func() bool { return a.cfg.Get().ShareAudio }) {
			t.Fatalf("tab %d: no click turned Share sound on", tab)
		}
		// Saved immediately: no other action is needed.
		if !a.cfg.Get().ShareAudio {
			t.Fatal("not saved")
		}
		if !clickToggle(t, a, f, 380, 690, func() bool { return !a.cfg.Get().ShareAudio }) {
			t.Fatalf("tab %d: no click turned Share sound off again", tab)
		}
	}

	// Unsupported system: the toggle is shown off, and clicks change nothing.
	sn := shareRoom(false)
	sn.ShareCaps.AudioSupported, sn.ShareCaps.AudioReason = false, "Needs Windows 10 version 2004 or newer."
	a := newShotApp(&fakeBackend{snap: sn, sources: fakeSources()})
	a.cfg.Update(func(s *config.Settings) { s.ShareAudio = true }) // left over from another PC
	a.share.sheet = sheetPicker
	a.share.sources, a.share.loaded = fakeSources(), true
	f := &frames{w: 420, h: 700}
	f.frame(a)
	if a.share.audio.Value {
		t.Fatal("the disabled toggle shows on")
	}
	if clickToggle(t, a, f, 380, 690, func() bool { return !a.cfg.Get().ShareAudio }) {
		t.Fatal("a disabled toggle changed the setting")
	}
}

// Settings, Screen has the same toggle.
func TestSettingsShareSoundToggle(t *testing.T) {
	a := settingsApp(pageScreen, func(s *engine.Snapshot) { *s = shareRoom(false) }, nil)
	f := &frames{w: 420, h: 900}
	f.frame(a)
	if !clickToggle(t, a, f, 100, 890, func() bool { return a.cfg.Get().ShareAudio }) {
		t.Fatal("no click turned Share sound on in Settings")
	}
}

// The viewer window: the speaker button mutes, the slider sets the volume, and
// both reach the engine for this sharer.
func TestViewerSoundControls(t *testing.T) {
	fb := &fakeBackend{snap: roomSnap(), frame: testPicture(640, 360), vgen: 1,
		vstats: share.ViewerStats{State: share.ViewerLive, W: 640, H: 360, FPS: 30},
		audio:  engine.ShareAudioView{Present: true, Percent: 100, Playing: true}}
	a := newShotApp(fb)
	v := newViewerWin(a, 2, "Sara")
	v.hide.touch(time.Now().Add(time.Hour))
	f := &frames{w: 960, h: 600}
	f.frame(v)

	muted := func() bool { fb.mu.Lock(); defer fb.mu.Unlock(); return len(fb.muteSet) > 0 }
	found := false
	for x := 500; x < 940 && !found; x += 4 { // the bar's right part holds the controls
		f.click(v, image.Pt(x, 20))
		found = muted()
	}
	if !found {
		t.Fatal("no click on the top bar muted the sound")
	}
	fb.mu.Lock()
	if !fb.muteSet[0] || len(fb.volSet) != 0 {
		t.Fatalf("mute calls %v, volume calls %v", fb.muteSet, fb.volSet)
	}
	fb.mu.Unlock()

	// The slider: dragging sets a percentage in range, and moving it unmutes.
	fb.mu.Lock()
	fb.muteSet = nil
	fb.mu.Unlock()
	got := false
	for x := 500; x < 940 && !got; x += 4 {
		f.click(v, image.Pt(x, 20))
		fb.mu.Lock()
		got = len(fb.volSet) > 0
		fb.mu.Unlock()
	}
	if !got {
		t.Fatal("no click on the top bar changed the volume")
	}
	fb.mu.Lock()
	vs := fb.volSet[len(fb.volSet)-1]
	fb.mu.Unlock()
	if vs < 0 || vs > 200 {
		t.Fatalf("volume %d out of range", vs)
	}
	// Without sound in the share there are no controls at all.
	fb.mu.Lock()
	fb.audio = engine.ShareAudioView{}
	fb.volSet, fb.muteSet = nil, nil
	fb.mu.Unlock()
	for x := 400; x < 940; x += 6 {
		f.click(v, image.Pt(x, 20))
	}
	fb.mu.Lock()
	if len(fb.volSet) != 0 || len(fb.muteSet) != 0 {
		t.Fatalf("sound controls reacted without sound: %v %v", fb.volSet, fb.muteSet)
	}
	fb.mu.Unlock()
}

// The slider follows the engine (another window, the stored value) while it
// is not being dragged.
func TestViewerSliderFollowsEngine(t *testing.T) {
	fb := &fakeBackend{snap: roomSnap(), frame: testPicture(640, 360), vgen: 1,
		vstats: share.ViewerStats{State: share.ViewerLive, W: 640, H: 360, FPS: 30},
		audio:  engine.ShareAudioView{Present: true, Percent: 150, Playing: true}}
	v := newViewerWin(newShotApp(fb), 2, "Sara")
	v.hide.touch(time.Now().Add(time.Hour))
	f := &frames{w: 960, h: 600}
	f.frame(v)
	if v.vol.Value != 0.75 {
		t.Fatalf("slider at %.3f for 150%%", v.vol.Value)
	}
	fb.mu.Lock()
	fb.audio.Percent = 40
	fb.mu.Unlock()
	f.frame(v)
	if v.vol.Value != 0.2 {
		t.Fatalf("slider at %.3f for 40%%", v.vol.Value)
	}
}
