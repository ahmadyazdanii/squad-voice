package ui

import (
	"image"
	"image/color"
	"testing"
	"time"

	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"

	"squadvoice/internal/config"
	"squadvoice/internal/engine"
	"squadvoice/internal/share"
)

// Layout makes a viewer drawable by the screenshot helpers.
func (v *viewerWin) Layout(gtx C) D { return v.layout(gtx) }

func fakeSources() []engine.ShareSource {
	return []engine.ShareSource{
		{ID: "win:1", Window: true, Name: "Rocket League (64-bit, DX11, Cooked)", Exe: "RocketLeague.exe", W: 1920, H: 1080},
		{ID: "win:2", Window: true, Name: "SquadVoice design notes - Notepad", Exe: "notepad.exe", W: 820, H: 560},
		{ID: "win:3", Window: true, Name: "game-voice-chat - Visual Studio Code", Exe: "Code.exe", W: 1600, H: 900},
		{ID: "win:4", Window: true, Name: "علی رضایی - Telegram", Exe: "Telegram.exe", W: 900, H: 700},
		{ID: "win:5", Window: true, Name: "Discord", Exe: "Discord.exe", W: 1280, H: 720},
		{ID: "win:6", Window: true, Name: "Spotify Premium", Exe: "Spotify.exe", W: 1100, H: 700},
		{ID: "mon:1", Name: "Screen 1 (main), 1920x1080", Primary: true, W: 1920, H: 1080},
		{ID: "mon:2", Name: "Screen 2, 2560x1440", W: 2560, H: 1440},
	}
}

// shareRoom is a room snapshot where sharing works.
func shareRoom(host bool) engine.Snapshot {
	sn := roomSnap()
	if host {
		sn.Host = hostView()
		sn.Host.Pending = nil
		sn.Host.SharePolicy = config.PolicyEveryone
	} else {
		sn.Hosting, sn.Users[0].Host, sn.Users[1].Host = false, false, true
	}
	sn.ShareCaps = engine.ShareCapsView{Supported: true, MayShare: true, AudioSupported: true}
	return sn
}

func sharingSnap(host bool, paused bool) engine.Snapshot {
	sn := shareRoom(host)
	sn.MyShare = engine.MyShareView{Active: true, Paused: paused, SourceName: "Rocket League (64-bit, DX11, Cooked)",
		W: 1920, H: 1080, FPS: 30, Kbps: 2840, Viewers: 2, Encoder: "NVIDIA H.264 Encoder MFT (hardware)", Quality: "auto"}
	sn.Users[0].Sharing, sn.Users[0].SharePaused = true, paused
	return sn
}

// testPicture is a synthetic desktop-like RGBA picture.
func testPicture(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			c := color.RGBA{R: uint8(30 + 60*x/w), G: uint8(60 + 80*y/h), B: uint8(150 - 60*x/w), A: 255}
			switch {
			case y < h/14: // title bar
				c = color.RGBA{R: 40, G: 44, B: 52, A: 255}
			case x > w/10 && x < w*6/10 && y > h/6 && y < h*3/4: // a window
				c = color.RGBA{R: 235, G: 238, B: 242, A: 255}
				if (y/(h/30))%2 == 0 && x > w/8 && x < w*5/10 {
					c = color.RGBA{R: 190, G: 198, B: 210, A: 255}
				}
			case y > h*14/15: // task bar
				c = color.RGBA{R: 24, G: 26, B: 32, A: 255}
			}
			img.SetRGBA(x, y, c)
		}
	}
	return img
}

func viewerScenario(name string, w, h int, pic *image.RGBA, st share.ViewerStats, hidden bool) scenario {
	fb := &fakeBackend{snap: roomSnap(), frame: pic, vstats: st, vgen: 1}
	a := newShotApp(fb)
	v := newViewerWin(a, 2, "Sara")
	v.hide = autoHide{}
	if !hidden {
		v.hide.touch(time.Now().Add(time.Hour)) // still "recent" when the picture is rendered
	}
	return scenario{name: name, w: w, h: h, view: v}
}

// synthThumb is a made-up window picture: a title bar and some lines in a
// colour of the seed, at most 320x180 like the real thumbnails.
func synthThumb(seed, w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	base := color.RGBA{R: uint8(40 + seed*37%90), G: uint8(60 + seed*61%100), B: uint8(110 + seed*23%120), A: 255}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			c := base
			switch {
			case y < h/10:
				c = color.RGBA{R: 38, G: 42, B: 50, A: 255}
			case x < w/5 && y >= h/10:
				c = color.RGBA{R: base.R / 2, G: base.G / 2, B: base.B / 2, A: 255}
			case (y/(h/12))%2 == 0 && x > w/4 && x < w*9/10 && y > h/6:
				c = color.RGBA{R: 225, G: 230, B: 238, A: 255}
			}
			img.SetRGBA(x, y, c)
		}
	}
	return img
}

// synthIcon is a made-up program icon.
func synthIcon(col color.RGBA) *image.RGBA {
	const n = 64
	img := image.NewRGBA(image.Rect(0, 0, n, n))
	for y := 0; y < n; y++ {
		for x := 0; x < n; x++ {
			dx, dy := float64(x)-31.5, float64(y)-31.5
			if dx*dx+dy*dy < 28*28 {
				c := col
				if dx*dx+dy*dy < 12*12 {
					c = color.RGBA{255, 255, 255, 255}
				}
				img.SetRGBA(x, y, c)
			}
		}
	}
	return img
}

// fakeThumbs are the previews of fakeSources: pictures of different shapes,
// a program icon for Telegram (the capture failed), nothing at all for
// Spotify, and Discord's still missing (being made).
func fakeThumbs() map[string]*thumb {
	return map[string]*thumb{
		"win:1": {img: synthThumb(1, 320, 180)},
		"win:2": {img: synthThumb(2, 246, 168)}, // a smaller, squarer window
		"win:3": {img: synthThumb(3, 320, 180)},
		"win:4": {icon: synthIcon(color.RGBA{R: 0x2a, G: 0xab, B: 0xee, A: 255})},
		"win:6": {},
		"mon:1": {img: synthThumb(4, 320, 180)},
		"mon:2": {img: synthThumb(5, 320, 180)},
	}
}

func shareScenarios() []scenario {
	var out []scenario
	add := func(name string, w, h int, a *App) { out = append(out, scenario{name: name, w: w, h: h, app: a}) }
	room := func(sn engine.Snapshot) (*App, *fakeBackend) {
		fb := &fakeBackend{snap: sn, sources: fakeSources()}
		return newShotApp(fb), fb
	}

	// The room header: the share icon, idle, disabled and as the pill.
	hdr := func(name string, w, h int, sn engine.Snapshot, pre func(*App)) {
		a, _ := room(sn)
		if pre != nil {
			pre(a)
		}
		out = append(out, scenario{name: name, w: w, h: h, app: a, crop: 150})
	}
	hdr("20-header-idle", 420, 640, shareRoom(false), nil)
	hdr("20b-header-idle-host", 420, 640, shareRoom(true), nil)
	sn := shareRoom(false)
	sn.ShareCaps = engine.ShareCapsView{Supported: false, Reason: "The host needs SquadVoice 1.2 for screen sharing."}
	hdr("21-header-disabled", 420, 640, sn, nil)
	a, _ := room(sn)
	a.showToast(sn.ShareCaps.Reason)
	add("21b-header-disabled-hint", 420, 640, a)
	liveSnap := func(host bool, viewers int, paused bool) engine.Snapshot {
		sn := sharingSnap(host, paused)
		sn.MyShare.Viewers = viewers
		return sn
	}
	hdr("22-header-live-0", 420, 640, liveSnap(false, 0, false), nil)
	hdr("22b-header-live-3", 420, 640, liveSnap(false, 3, false), nil)
	hdr("22c-header-live-host-12", 420, 640, liveSnap(true, 12, false), nil)
	hdr("23-header-paused", 420, 640, liveSnap(false, 2, true), nil)
	// Mid-morph: the icon is turning into the pill.
	hdr("23b-header-morph-half", 420, 640, liveSnap(false, 3, false), func(a *App) {
		a.share.ctl = morph{init: true, cur: 0.4, from: 0.4, to: 1, t0: time.Now().Add(time.Hour)}
	})
	// The narrowest window, the host with its tabs.
	hdr("24-header-narrow-host-idle", 340, 560, shareRoom(true), nil)
	hdr("24b-header-narrow-host-live", 340, 560, liveSnap(true, 3, false), nil)
	hdr("24c-header-narrow-host-paused", 340, 560, liveSnap(true, 2, true), nil)
	hdr("24d-header-narrow-guest-live", 340, 560, liveSnap(false, 12, false), nil)
	hdr("24e-header-narrow-host-live-0", 340, 560, liveSnap(true, 0, false), nil)
	hdr("24f-header-narrow-guest-paused", 340, 560, liveSnap(false, 2, true), nil)
	hdr("24g-header-narrow-host-live-morph", 340, 560, liveSnap(true, 3, false), func(a *App) {
		a.share.ctl = morph{init: true, cur: 1, from: 1, to: 1}
		a.share.txt = morph{init: true, cur: 0.5, from: 1, to: 0, t0: time.Now().Add(time.Hour)}
	})
	hdr("24h-header-wide-host-live", 420, 640, liveSnap(true, 3, false), nil)

	pick := func(name string, tab int, sel string, errTxt string, w, h int) {
		a, _ := room(shareRoom(false))
		a.share.sheet, a.share.tab = sheetPicker, tab
		a.share.sources, a.share.loaded, a.share.sel, a.share.startErr = fakeSources(), true, sel, errTxt
		a.share.thumbs = fakeThumbs()
		add(name, w, h, a)
	}
	pick("60-picker-windows", 0, "win:2", "", 420, 700)
	pick("60b-picker-windows-scrolled-selected", 0, "win:5", "", 420, 700)
	pick("61-picker-screens", 1, "mon:1", "", 420, 700)
	pick("61b-picker-screens-small-window", 1, "mon:1", "", 420, 520)
	pick("61c-picker-screens-narrow", 1, "mon:2", "", 340, 600)
	pick("61d-picker-screens-error", 1, "mon:1", "Could not start the video encoder. Try a lower quality.", 420, 700)
	a, _ = room(shareRoom(false))
	a.share.sheet, a.share.tab = sheetPicker, 1
	a.share.sources, a.share.loaded, a.share.sel = fakeSources(), true, "mon:1"
	a.share.thumbs = fakeThumbs()
	a.cfg.Update(func(s *config.Settings) { s.ShareHideApp = false })
	add("61e-picker-screens-hide-off", 420, 700, a)
	pick("62-picker-error", 0, "win:1", "Could not start the video encoder. Try a lower quality.", 420, 700)
	pick("63-picker-small-window", 0, "win:3", "", 420, 520)
	pick("64-picker-narrow", 0, "win:1", "", 340, 600)
	a, _ = room(shareRoom(false))
	a.share.sheet = sheetPicker
	a.share.sources, a.share.loaded = fakeSources(), true // previews still being made
	add("65-picker-loading-previews", 420, 700, a)

	// Share sound: the toggle in the picker on both tabs, under the other toggles,
	// also in the smallest window, and disabled with its reason.
	sound := func(name string, tab int, on bool, supported bool, w, h int) {
		sn := shareRoom(false)
		if !supported {
			sn.ShareCaps.AudioSupported, sn.ShareCaps.AudioReason = false, "Needs Windows 10 version 2004 or newer."
		}
		a, _ := room(sn)
		a.cfg.Update(func(s *config.Settings) { s.ShareAudio = on })
		a.share.sheet, a.share.tab = sheetPicker, tab
		sel := "win:2"
		if tab == 1 {
			sel = "mon:1"
		}
		a.share.sources, a.share.loaded, a.share.sel = fakeSources(), true, sel
		a.share.thumbs = fakeThumbs()
		add(name, w, h, a)
	}
	sound("66-picker-windows-sound-off", 0, false, true, 420, 700)
	sound("66b-picker-windows-sound-on", 0, true, true, 420, 700)
	sound("66c-picker-screens-sound-on", 1, true, true, 420, 700)
	sound("66d-picker-windows-sound-on-small-window", 0, true, true, 420, 520)
	sound("66e-picker-screens-sound-on-small-window", 1, true, true, 420, 520)
	sound("66f-picker-windows-sound-unsupported", 0, true, false, 420, 700)
	sound("66g-picker-screens-sound-unsupported-small-window", 1, false, false, 420, 520)
	sound("66h-picker-windows-sound-on-narrow", 0, true, true, 340, 600)

	a, _ = room(sharingSnap(false, false))
	a.share.sheet = sheetStatus
	add("27-status-sheet", 420, 640, a)
	sn = sharingSnap(false, false)
	sn.MyShare.Audio, sn.MyShare.AudioKbps = true, 96
	a, _ = room(sn)
	a.share.sheet = sheetStatus
	add("27c-status-sheet-sound-on", 420, 640, a)
	sn = sharingSnap(false, false)
	sn.MyShare.AudioNote = "The program's sound is gone because it closed."
	a, _ = room(sn)
	a.share.sheet = sheetStatus
	add("27d-status-sheet-sound-failed", 420, 640, a)

	a, _ = room(sharingSnap(true, true))
	a.share.sheet = sheetStatus
	add("27b-status-sheet-paused", 420, 640, a)

	sn = shareRoom(false)
	sn.Users[1].Sharing, sn.Users[1].Viewing = true, true
	sn.Users[3].Sharing, sn.Users[3].SharePaused = true, true
	sn.Users[4].Watching = true
	sn.Users[2].Sharing = true
	sn.Users[0].Sharing, sn.Users[0].Watching = true, true
	sn.Users[1].ShareAudio, sn.Users[3].ShareAudio = true, true
	sn.MyShare = engine.MyShareView{Active: true, SourceName: "Screen 1", W: 1920, H: 1080, FPS: 30, Kbps: 2400}
	a, _ = room(sn)
	add("28-roster-live-paused-eye", 420, 640, a)

	sn = shareRoom(false)
	sn.MyShare.EndReason = "Screen sharing stopped because the window was closed."
	a, _ = room(sn)
	add("29-share-end-banner", 420, 640, a)

	sn = shareRoom(true)
	sn.Users[2].Sharing = true
	a, _ = room(sn)
	a.room.sheet.id = 3
	add("29b-host-stop-user-share", 420, 760, a)

	settingsApp := func(host bool) *App {
		sn := shareRoom(host)
		sn.Data.VideoUpBytes, sn.Data.VideoDownBytes = 48_300_000, 12_100_000
		if host {
			sn.Host.ShareUploadLimitKbps = 6000
			sn.Host.SharePolicy = config.PolicyHost
		}
		a, _ := room(sn)
		a.cfg.Update(func(s *config.Settings) { s.ShareQuality = config.ShareHigh })
		a.settings.open, a.settings.page = true, pageScreen
		return a
	}
	add("30-settings-share-guest", 420, 1900, settingsApp(false))
	add("31-settings-share-host", 420, 1900, settingsApp(true))

	pic := testPicture(1280, 720)
	live := share.ViewerStats{State: share.ViewerLive, W: 1280, H: 720, FPS: 30, Kbps: 2480, LossPct: 0}
	out = append(out, viewerScenario("40-viewer-waiting", 960, 600, nil, share.ViewerStats{State: share.ViewerWaiting}, false))
	out = append(out, viewerScenario("41-viewer-live", 960, 600, pic, live, false))
	out = append(out, viewerScenario("41b-viewer-live-bar-hidden", 960, 600, pic, live, true))
	out = append(out, viewerScenario("41c-viewer-live-narrow", 480, 700, pic, live, false))
	soundBar := func(name string, w, h int, av engine.ShareAudioView) {
		sc := viewerScenario(name, w, h, pic, live, false)
		sc.view.(*viewerWin).be.(*fakeBackend).audio = av
		sc.view.(*viewerWin).vol.Value = float32(av.Percent) / 200
		out = append(out, sc)
	}
	soundBar("45-viewer-sound-100", 960, 600, engine.ShareAudioView{Present: true, Percent: 100, Playing: true})
	soundBar("45b-viewer-sound-140", 960, 600, engine.ShareAudioView{Present: true, Percent: 140, Playing: true})
	soundBar("45c-viewer-sound-muted", 960, 600, engine.ShareAudioView{Present: true, Percent: 100, Muted: true, Playing: true})
	soundBar("45d-viewer-sound-narrow", 480, 700, engine.ShareAudioView{Present: true, Percent: 60, Playing: true})
	soundBar("45e-viewer-sound-min-width", 320, 400, engine.ShareAudioView{Present: true, Percent: 100, Playing: true})
	soundBar("45f-viewer-no-sound", 960, 600, engine.ShareAudioView{})
	poor := live
	poor.State = share.ViewerPoor
	out = append(out, viewerScenario("42-viewer-poor", 960, 600, pic, poor, true))
	paused := live
	paused.State = share.ViewerPaused
	out = append(out, viewerScenario("43-viewer-paused", 960, 600, pic, paused, true))
	ended := live
	ended.State = share.ViewerEnded
	out = append(out, viewerScenario("44-viewer-ended", 960, 600, pic, ended, false))
	return out
}

func gtxFor(w, h int) layout.Context {
	return layout.Context{Now: time.Now(), Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1}, Constraints: layout.Exact(image.Pt(w, h))}
}

func TestLetterbox(t *testing.T) {
	cases := []struct {
		area, pic image.Point
		want      image.Rectangle
	}{
		{image.Pt(960, 600), image.Pt(1280, 720), image.Rect(0, 30, 960, 570)},
		{image.Pt(960, 540), image.Pt(1280, 720), image.Rect(0, 0, 960, 540)},
		{image.Pt(480, 700), image.Pt(1280, 720), image.Rect(0, 215, 480, 485)},
		{image.Pt(1000, 400), image.Pt(1280, 720), image.Rect(144, 0, 855, 400)},
		{image.Pt(600, 600), image.Pt(600, 600), image.Rect(0, 0, 600, 600)},
		{image.Pt(1920, 1080), image.Pt(640, 360), image.Rect(0, 0, 1920, 1080)}, // fits by scaling up
		{image.Pt(0, 600), image.Pt(1280, 720), image.Rectangle{}},
		{image.Pt(960, 600), image.Pt(0, 0), image.Rectangle{}},
	}
	for _, c := range cases {
		got := letterbox(c.area, c.pic)
		if got != c.want {
			t.Errorf("letterbox(%v, %v) = %v, want %v", c.area, c.pic, got, c.want)
		}
		if !got.Empty() && !got.In(image.Rectangle{Max: c.area}) {
			t.Errorf("letterbox(%v, %v) = %v leaves the area", c.area, c.pic, got)
		}
	}
	// Extreme aspect ratios never produce an empty picture.
	if r := letterbox(image.Pt(1000, 1000), image.Pt(10000, 1)); r.Empty() {
		t.Fatalf("empty for a very wide picture: %v", r)
	}
}

func TestAutoHide(t *testing.T) {
	var h autoHide
	t0 := time.Unix(1000, 0)
	if h.visible(t0) {
		t.Fatal("visible before any mouse movement")
	}
	h.touch(t0)
	for _, c := range []struct {
		d    time.Duration
		want bool
	}{{0, true}, {time.Second, true}, {overlayHold - time.Millisecond, true}, {overlayHold, false}, {time.Hour, false}} {
		if got := h.visible(t0.Add(c.d)); got != c.want {
			t.Errorf("after %v: visible = %v, want %v", c.d, got, c.want)
		}
	}
	if r := h.remaining(t0.Add(500 * time.Millisecond)); r != overlayHold-500*time.Millisecond {
		t.Errorf("remaining = %v", r)
	}
	if h.remaining(t0.Add(3*time.Second)) != 0 {
		t.Error("remaining after hide is not 0")
	}
	// Movement extends the time.
	h.touch(t0.Add(1500 * time.Millisecond))
	if !h.visible(t0.Add(3 * time.Second)) {
		t.Error("overlay hid although the mouse moved 1.5 s ago")
	}
	if h.visible(t0.Add(3600 * time.Millisecond)) {
		t.Error("overlay still visible 2.1 s after the last movement")
	}
}

func TestEndClock(t *testing.T) {
	var e endClock
	t0 := time.Unix(2000, 0)
	if f, c := e.update(false, t0); f || c {
		t.Fatal("reacted while live")
	}
	f, c := e.update(true, t0)
	if !f || c {
		t.Fatalf("first end frame: first=%v close=%v", f, c)
	}
	if f, c := e.update(true, t0.Add(2900*time.Millisecond)); f || c {
		t.Fatalf("at 2.9 s: first=%v close=%v", f, c)
	}
	if r := e.remaining(t0.Add(time.Second)); r != 2*time.Second {
		t.Fatalf("remaining = %v", r)
	}
	if f, c := e.update(true, t0.Add(3*time.Second)); f || !c {
		t.Fatalf("at 3 s: first=%v close=%v", f, c)
	}
	// A new share in the same window (state back to live) restarts the clock.
	e.update(false, t0.Add(4*time.Second))
	if f, c := e.update(true, t0.Add(5*time.Second)); !f || c {
		t.Fatalf("second end: first=%v close=%v", f, c)
	}
}

func TestPickerTracker(t *testing.T) {
	var p pickerTracker
	// Out of a room the counter reads 0; nothing happens.
	if p.observe(false, 0) {
		t.Fatal("request outside a room")
	}
	// Joining with an old counter value is a baseline, not a request.
	if p.observe(true, 3) {
		t.Fatal("baseline treated as a request")
	}
	if p.observe(true, 3) {
		t.Fatal("unchanged counter")
	}
	if !p.observe(true, 4) {
		t.Fatal("grown counter not reported")
	}
	if p.observe(true, 4) {
		t.Fatal("reported twice")
	}
	if !p.observe(true, 6) {
		t.Fatal("jump of two not reported")
	}
	// Leaving and joining again starts over.
	p.observe(false, 0)
	if p.observe(true, 6) {
		t.Fatal("rejoin with the same counter reported")
	}
	if !p.observe(true, 7) {
		t.Fatal("request after rejoin not reported")
	}
}

func TestSourceText(t *testing.T) {
	src := fakeSources()
	if got := sourceTitle(src[6]); got != "Screen 1" {
		t.Errorf("primary: %q", got)
	}
	if got := sourceDetail(src[6]); got != "Primary · 1920×1080" {
		t.Errorf("primary detail: %q", got)
	}
	if got := sourceDetail(src[7]); got != "2560×1440" {
		t.Errorf("second detail: %q", got)
	}
	if got := sourceDetail(engine.ShareSource{Primary: true}); got != "Primary" {
		t.Errorf("primary without size: %q", got)
	}
	if got := sourceTitle(src[7]); got != "Screen 2" {
		t.Errorf("second: %q", got)
	}
	if got := sourceTitle(src[0]); got != src[0].Name {
		t.Errorf("window title: %q", got)
	}
	if got := sourceDetail(src[1]); got != "notepad.exe · 820×560" {
		t.Errorf("window detail: %q", got)
	}
	if got := sourceDetail(engine.ShareSource{Window: true, Exe: "a.exe"}); got != "a.exe" {
		t.Errorf("window without size: %q", got)
	}
	if got := sourceTitle(engine.ShareSource{Name: "DISPLAY1", Primary: true}); got != "DISPLAY1" {
		t.Errorf("unlabelled primary: %q", got)
	}
	w, s := splitSources(src)
	if len(w) != 6 || len(s) != 2 || !w[0].Window || s[0].Window {
		t.Errorf("split: %d windows, %d screens", len(w), len(s))
	}
}

func TestStatText(t *testing.T) {
	if got := statLine(1920, 1080, 29.6, 2840); got != "1920×1080 · 30 fps · 2840 kbps" {
		t.Errorf("%q", got)
	}
	if got := statLine(0, 0, 0, 0); got != "" {
		t.Errorf("%q", got)
	}
	if got := statLine(1280, 720, 0, 0); got != "1280×720" {
		t.Errorf("%q", got)
	}
	for st, want := range map[share.ViewerState]string{
		share.ViewerWaiting: "Waiting for picture…", share.ViewerPaused: "Paused", share.ViewerEnded: "Stopped sharing",
		share.ViewerLive: "", share.ViewerPoor: "",
	} {
		if got, _ := viewerText(st); got != want {
			t.Errorf("viewerText(%v) = %q, want %q", st, got, want)
		}
	}
	if limitLabel(0) != "Auto" || limitLabel(6000) != "6" {
		t.Error("limit labels")
	}
	if len(config.ShareUploadLimits) > len((&settingsState{}).shareLimit) {
		t.Error("more upload limits than buttons")
	}
}

// The share hotkey: a grown counter opens the picker in the next frame, and
// raises the window or asks for one when none exists.
func TestSharePickerRequest(t *testing.T) {
	fb := &fakeBackend{snap: shareRoom(false), sources: fakeSources()}
	a := newShotApp(fb)
	asked := make(chan struct{}, 4)
	a.onOpenReq = func() { asked <- struct{}{} }

	a.shareHub(fb.snap) // baseline
	if a.share.want.Load() {
		t.Fatal("baseline requested the picker")
	}
	fb.snap.SharePickerRequests = 1
	a.shareHub(fb.snap)
	if !a.share.want.Load() {
		t.Fatal("request not noted")
	}
	select {
	case <-asked:
	case <-time.After(time.Second):
		t.Fatal("no window requested while none is open")
	}
	gtx := gtxFor(420, 640)
	a.shareInput(gtx, fb.snap)
	if a.share.sheet != sheetPicker {
		t.Fatalf("sheet = %v, want the picker", a.share.sheet)
	}
	deadline := time.Now().Add(time.Second)
	for {
		a.mu.Lock()
		n, loading := len(a.share.sources), a.share.loading
		a.mu.Unlock()
		if n == len(fakeSources()) && !loading {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("sources were not listed")
		}
		time.Sleep(5 * time.Millisecond)
	}

	// While sharing a request does not open the picker; a share that starts
	// while the picker is open closes it.
	a.share.sheet = sheetPicker
	sharing := sharingSnap(false, false)
	a.shareInput(gtx, sharing)
	if a.share.sheet != sheetNone {
		t.Fatal("picker stayed open although a share is running")
	}
	// Not allowed: a hint instead of the picker.
	deny := shareRoom(false)
	deny.ShareCaps = engine.ShareCapsView{Supported: true, MayShare: false, Reason: "The host turned screen sharing off."}
	a.share.want.Store(true)
	a.shareInput(gtx, deny)
	if a.share.sheet != sheetNone || a.currentToast() != deny.ShareCaps.Reason {
		t.Fatalf("sheet %v, toast %q", a.share.sheet, a.currentToast())
	}
	// Out of a room everything resets.
	a.share.sheet = sheetStatus
	a.shareInput(gtx, engine.Snapshot{})
	if a.share.sheet != sheetNone {
		t.Fatal("sheet open outside a room")
	}
}

func TestShareButton(t *testing.T) {
	fb := &fakeBackend{snap: shareRoom(false), sources: fakeSources()}
	a := newShotApp(fb)
	a.shareButtonClicked(engine.Snapshot{ShareCaps: engine.ShareCapsView{Supported: false, Reason: "old host"}})
	if a.share.sheet != sheetNone || a.currentToast() != "old host" {
		t.Fatalf("disabled click: sheet %v toast %q", a.share.sheet, a.currentToast())
	}
	a.shareButtonClicked(fb.snap)
	if a.share.sheet != sheetPicker {
		t.Fatalf("idle click: sheet %v", a.share.sheet)
	}
	sn := sharingSnap(false, false)
	a.shareButtonClicked(sn)
	if a.share.sheet != sheetStatus {
		t.Fatalf("sharing click: sheet %v", a.share.sheet)
	}
	a.shareButtonClicked(sn)
	if a.share.sheet != sheetNone {
		t.Fatalf("second sharing click: sheet %v", a.share.sheet)
	}
}

// A viewer reports its size once per change, asks for a frame per redraw and
// uploads a new image only when the generation changed.
func TestViewerLayout(t *testing.T) {
	fb := &fakeBackend{snap: roomSnap(), frame: testPicture(640, 360),
		vstats: share.ViewerStats{State: share.ViewerLive, W: 640, H: 360, FPS: 30, Kbps: 900}, vgen: 1}
	a := newShotApp(fb)
	v := newViewerWin(a, 2, "Sara")
	gtx := gtxFor(960, 600)
	gtx.Ops = new(op.Ops)
	v.layout(gtx)
	gtx.Ops.Reset()
	v.layout(gtx)
	if fb.vsize[2] != image.Pt(960, 600) {
		t.Fatalf("size reported: %v", fb.vsize[2])
	}
	if fb.vcalls != 2 {
		t.Fatalf("VideoFrame called %d times for 2 redraws", fb.vcalls)
	}
	if !v.hasPic || v.pic != image.Pt(640, 360) || v.gen != 1 {
		t.Fatalf("picture state: has=%v pic=%v gen=%d", v.hasPic, v.pic, v.gen)
	}
	first := v.img
	fb.vgen = 1
	gtx.Ops.Reset()
	v.layout(gtx)
	if v.img != first {
		t.Fatal("picture uploaded again without a new generation")
	}
	fb.frame, fb.vgen = testPicture(320, 180), 2
	gtx.Ops.Reset()
	v.layout(gtx)
	if v.img == first || v.pic != image.Pt(320, 180) {
		t.Fatalf("new generation not taken: pic=%v", v.pic)
	}
	// A state-only change keeps the last picture.
	fb.frame, fb.vgen = nil, 0
	fb.vstats.State = share.ViewerEnded
	gtx.Ops.Reset()
	v.layout(gtx)
	if !v.hasPic || v.pic != image.Pt(320, 180) {
		t.Fatal("last picture lost when the share ended")
	}
	// The window resize is reported.
	gtx2 := gtxFor(500, 300)
	gtx2.Ops = gtx.Ops
	gtx.Ops.Reset()
	v.layout(gtx2)
	if fb.vsize[2] != image.Pt(500, 300) {
		t.Fatalf("resize reported: %v", fb.vsize[2])
	}
	// Ended: the engine is told to drop the viewer.
	deadline := time.Now().Add(time.Second)
	for {
		fb.mu.Lock()
		w, ok := fb.watched[2]
		fb.mu.Unlock()
		if ok && !w {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Watch(false) not called when the share ended")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// The hub keeps viewers while reconnecting and drops them outside a room.
func TestHubViewersOutsideRoom(t *testing.T) {
	fb := &fakeBackend{snap: shareRoom(false)}
	a := newShotApp(fb)
	v := newViewerWin(a, 2, "Sara")
	a.viewers.wins = map[uint8]*viewerWin{2: v}
	a.shareHub(engine.Snapshot{Phase: engine.PhaseReconnecting})
	if a.viewers.get(2) != v {
		t.Fatal("viewer removed while reconnecting")
	}
	if !roomEnded(engine.PhaseIdle) || !roomEnded(engine.PhaseWaiting) || roomEnded(engine.PhaseConnected) {
		t.Fatal("roomEnded")
	}
}

// The previews are made in the background, fall back to the icon, and are
// dropped when the picker closes.
func TestPickerThumbnails(t *testing.T) {
	fb := &fakeBackend{snap: shareRoom(false), sources: fakeSources(),
		thumbs: map[string]*image.RGBA{"mon:1": synthThumb(1, 320, 180), "win:1": synthThumb(2, 320, 180)},
		icons:  map[string]*image.RGBA{"win:4": synthIcon(color.RGBA{A: 255})}}
	a := newShotApp(fb)
	a.openPicker()
	waitFor := func(what string, ok func() bool) {
		t.Helper()
		for end := time.Now().Add(2 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal("timeout: " + what)
			}
		}
	}
	get := func(id string) *thumb {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.share.thumbs[id]
	}
	waitFor("all previews", func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return len(a.share.thumbs) == len(fakeSources())
	})
	if th := get("mon:1"); th == nil || th.img == nil || th.img.Bounds().Dx() > 320 {
		t.Errorf("screen preview: %+v", th)
	}
	if th := get("win:4"); th == nil || th.img != nil || th.icon == nil {
		t.Errorf("window without a picture should have its icon: %+v", th)
	}
	if th := get("win:6"); th == nil || th.img != nil || th.icon != nil {
		t.Errorf("window with neither: %+v", th)
	}
	// Refresh rebuilds them.
	a.mu.Lock()
	gen := a.share.thumbGen
	a.mu.Unlock()
	a.refreshSources()
	waitFor("rebuilt", func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.share.thumbGen > gen && len(a.share.thumbs) == len(fakeSources())
	})
	// Closing the picker drops them.
	a.share.sheet = sheetNone
	a.pruneThumbs()
	a.mu.Lock()
	n := len(a.share.thumbs)
	a.mu.Unlock()
	if n != 0 || a.share.thumbs != nil {
		t.Fatalf("%d previews kept after closing", n)
	}
}

func TestMorph(t *testing.T) {
	var m morph
	t0 := time.Unix(100, 0)
	if v, moving := m.step(t0, 0); v != 0 || moving {
		t.Fatalf("start: %v %v", v, moving)
	}
	if v, moving := m.step(t0, 1); v != 0 || !moving {
		t.Fatalf("begin: %v %v", v, moving)
	}
	mid, moving := m.step(t0.Add(morphDur/2), 1)
	if !moving || mid <= 0.5 || mid >= 1 { // ease-out is past the middle at half time
		t.Fatalf("mid: %v %v", mid, moving)
	}
	if v, moving := m.step(t0.Add(morphDur), 1); v != 1 || moving {
		t.Fatalf("end: %v %v", v, moving)
	}
	// Reversing starts from where it is.
	m.step(t0.Add(time.Second), 0)
	if v, _ := m.step(t0.Add(time.Second+morphDur/4), 0); v >= 1 || v <= 0 {
		t.Fatalf("reverse: %v", v)
	}
	if b := breath(time.Unix(0, 0)); b < 0 || b > 1 {
		t.Fatalf("breath %v", b)
	}
}
