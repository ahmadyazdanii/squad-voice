package ui

import (
	"image"
	"strings"
	"testing"
	"time"

	"gioui.org/io/input"
	"gioui.org/io/key"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"

	"squadvoice/internal/audio"
	"squadvoice/internal/config"
	"squadvoice/internal/engine"
	"squadvoice/internal/update"
)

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

func (f *settingsFrames) press(name key.Name) {
	f.r.Queue(key.Event{Name: name, State: key.Press})
	f.frame()
}

func TestSearchSettings(t *testing.T) {
	titles := func(q string) []string {
		var out []string
		for _, e := range searchSettings(q) {
			out = append(out, e.title)
		}
		return out
	}
	has := func(q, title string) bool {
		for _, got := range titles(q) {
			if got == title {
				return true
			}
		}
		return false
	}
	// A keyword finds the setting.
	for _, c := range []struct{ q, want string }{
		{"keyboard", "Noise removal"},
		{"fan", "Noise removal"},
		{"suppression", "Noise removal"},
		{"noise", "Noise removal"},
		{"headphones", "Output device"},
		{"mouse", "Show cursor"},
		{"port", "UDP port"},
		{"ducking", "Lower music while people talk"},
	} {
		if !has(c.q, c.want) {
			t.Errorf("%q does not find %q: %v", c.q, c.want, titles(c.q))
		}
	}
	// Case does not matter, nor spaces around the query.
	if a, b := titles("NOISE"), titles("  noise "); strings.Join(a, "|") != strings.Join(b, "|") || len(a) == 0 {
		t.Errorf("case or spaces change the result: %v / %v", a, b)
	}
	// A title match comes before a keyword match: "Automatic gain" has the word
	// "auto" in its title, "Screen share quality" only as a keyword.
	got := titles("auto")
	if len(got) < 3 || got[0] != "Automatic sensitivity" || got[1] != "Automatic gain" {
		t.Errorf("title matches first: %v", got)
	}
	if !has("auto", "Screen share quality") {
		t.Errorf("the keyword match is missing: %v", got)
	}
	// Substring, not prefix.
	if !has("sensitiv", "Automatic sensitivity") || !has("tivity", "Automatic sensitivity") {
		t.Error("a substring of the title does not match")
	}
	// Nothing typed, or nothing found.
	if len(searchSettings("")) != 0 || len(searchSettings("   ")) != 0 {
		t.Error("an empty query matches")
	}
	if len(searchSettings("zzzz")) != 0 {
		t.Error("nonsense matches")
	}
	// Every entry is found by its own title, and points at a real sub page.
	seen := map[string]bool{}
	for _, e := range settingsIndex {
		if seen[e.key+e.title] {
			t.Errorf("duplicate entry %q", e.title)
		}
		seen[e.key+e.title] = true
		if e.page <= pageHome || e.page >= numSettingsPages {
			t.Errorf("%q is on page %d", e.title, e.page)
		}
		if !has(e.title, e.title) {
			t.Errorf("%q does not find itself", e.title)
		}
	}
}

// Every row of every page can be found by search, and every entry of the index
// points at a row that exists on its page (the room rules need a host and the
// push-to-talk key push-to-talk mode, the updater an updater).
func TestSettingsIndexReachesEveryRow(t *testing.T) {
	a := settingsApp(pageHome, func(s *engine.Snapshot) { *s = shareRoom(true) }, func(a *App) {
		a.cfg.Update(func(s *config.Settings) { s.GateMode = config.GatePTT })
	})
	withUpdate(a, readyStatus())
	d := pageCtx{snap: a.be.Snapshot(), s: a.cfg.Get(), devIn: a.devCap, devOut: a.devRen}

	onPage := map[settingsPage]map[string]bool{}
	for p := pageMic; p < numSettingsPages; p++ {
		onPage[p] = map[string]bool{}
		for _, it := range a.pageItems(p, d) {
			for _, k := range it.keys {
				onPage[p][k] = true
			}
		}
	}
	indexed := map[string]bool{}
	for _, e := range settingsIndex {
		indexed[e.key] = true
		if !onPage[e.page][e.key] {
			t.Errorf("%q (%s) has no row on the %s page", e.title, e.key, settingsPageInfo[e.page].name)
		}
	}
	for p, keys := range onPage {
		for k := range keys {
			if !indexed[k] {
				t.Errorf("row %s on the %s page cannot be found by search", k, settingsPageInfo[p].name)
			}
		}
	}

	// The settings of the old seven-tab screen, by the key of the row that has
	// them now.
	old := map[string]settingsPage{
		"mic.device": pageMic, "mic.volume": pageMic, "mic.noise": pageMic, "mic.agc": pageMic,
		"mic.test": pageMic, "mic.mode": pageMic, "mic.auto": pageMic, "mic.level": pageMic, "mic.ptt": pageMic,
		"mic.quality": pageMic, "spk.device": pageSpeakers, "spk.volume": pageSpeakers,
		"scr.quality": pageScreen, "scr.cursor": pageScreen, "scr.hide": pageScreen, "scr.sound": pageScreen,
		"mus.duck": pageMusic, "mus.quality": pageMusic,
		"key.mute": pageShortcuts, "key.deafen": pageShortcuts, "key.share": pageShortcuts, "key.admin": pageShortcuts,
		"host.port": pageHosting, "host.addr": pageHosting, "host.share": pageHosting, "host.music": pageHosting, "host.limit": pageHosting,
		"data.usage": pageData, "gen.update": pageGeneral, "gen.autoupdate": pageGeneral, "gen.tray": pageGeneral, "gen.sounds": pageGeneral,
	}
	for k, p := range old {
		if !onPage[p][k] {
			t.Errorf("the old setting %s is not on the %s page", k, settingsPageInfo[p].name)
		}
	}
	// The room rules left the Screen share and Music player pages.
	for _, k := range []string{"host.share", "host.music", "host.limit"} {
		if onPage[pageScreen][k] || onPage[pageMusic][k] {
			t.Errorf("%s is still on a page that is not Hosting", k)
		}
	}
	// A guest sees no room rules, and no push-to-talk key in voice activation.
	g := settingsApp(pageHome, func(s *engine.Snapshot) { *s = shareRoom(false) }, nil)
	gd := pageCtx{snap: g.be.Snapshot(), s: g.cfg.Get()}
	for _, it := range g.pageItems(pageHosting, gd) {
		for _, k := range it.keys {
			if strings.HasPrefix(k, "host.share") || k == "host.music" || k == "host.limit" {
				t.Errorf("a guest sees %s", k)
			}
		}
	}
	for _, it := range g.pageItems(pageMic, gd) {
		for _, k := range it.keys {
			if k == "mic.ptt" {
				t.Error("the push-to-talk key shows in voice activation mode")
			}
		}
	}
}

func TestSettingsOpensOnHomeAndNavigates(t *testing.T) {
	a := newShotApp(quiet0())
	f := &settingsFrames{t: t, a: a}
	st := &a.settings
	st.page = pageGeneral // left over from an earlier visit
	a.openSettings()
	f.frame() // registers the key filters
	if st.page != pageHome {
		t.Fatalf("opens on %v", settingsPageInfo[st.page].name)
	}
	// A row opens its page.
	st.homeBtn[pageSpeakers].Click()
	f.frame()
	if st.page != pageSpeakers {
		t.Fatalf("row click: %v", settingsPageInfo[st.page].name)
	}
	// Back returns to the list, not out of settings.
	st.back.Click()
	f.frame()
	if !st.open || st.page != pageHome {
		t.Fatalf("back: open=%v page=%v", st.open, st.page)
	}
	// So does Esc.
	st.homeBtn[pageHosting].Click()
	f.frame()
	f.press(key.NameEscape)
	if !st.open || st.page != pageHome {
		t.Fatalf("Esc on a page: open=%v page=%v", st.open, st.page)
	}
	// Back on the list closes settings.
	st.back.Click()
	f.frame()
	if st.open {
		t.Fatal("back on the home list did not close settings")
	}
	// Reopened it is the home list again, whatever page it was closed on.
	a.openSettingsAt(pageMusic)
	f.frame()
	if !st.open || st.page != pageMusic {
		t.Fatalf("openSettingsAt: %v", settingsPageInfo[st.page].name)
	}
	f.press(key.NameEscape)
	f.press(key.NameEscape)
	if st.open {
		t.Fatal("two Esc did not close settings")
	}
	a.openSettings()
	if st.page != pageHome {
		t.Fatal("reopened on a page")
	}
}

func TestSettingsEscClearsSearchFirst(t *testing.T) {
	a := newShotApp(quiet0())
	f := &settingsFrames{t: t, a: a}
	st := &a.settings
	a.openSettings()
	f.frame()
	st.search.SetText("noise")
	f.frame()
	f.press(key.NameEscape)
	if !st.open || st.search.Text() != "" || st.page != pageHome {
		t.Fatalf("first Esc: open=%v query=%q page=%v", st.open, st.search.Text(), st.page)
	}
	f.press(key.NameEscape)
	if st.open {
		t.Fatal("the second Esc did not close settings")
	}
	// The query does not survive closing settings.
	a.openSettings()
	st.search.SetText("fan")
	a.closeSettings()
	if st.search.Text() != "" {
		t.Fatalf("query %q kept after closing", st.search.Text())
	}
}

func TestSettingsSearchResultOpensAndHighlightsRow(t *testing.T) {
	a := newShotApp(quiet0())
	f := &settingsFrames{t: t, a: a}
	st := &a.settings
	a.openSettings()
	st.search.SetText("noise")
	f.frame()
	res := searchSettings("noise")
	if len(res) == 0 || res[0].key != "mic.noise" {
		t.Fatalf("results %v", res)
	}
	st.hit[0].Click()
	f.frame()
	if st.page != pageMic || st.hlKey != "mic.noise" {
		t.Fatalf("page=%v highlight=%q", settingsPageInfo[st.page].name, st.hlKey)
	}
	f.frame()
	if st.scrollKey != "" {
		t.Error("the scroll request was not consumed")
	}
	// The tint fades out: full at the start, gone after highlightFor.
	gtx := layout.Context{Ops: new(op.Ops), Now: st.hlStart, Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1}}
	keys := []string{"mic.noise"}
	if h := a.highlight(gtx, keys); h < 0.99 {
		t.Errorf("highlight at the start is %v", h)
	}
	gtx.Now = st.hlStart.Add(highlightFor / 2)
	if h := a.highlight(gtx, keys); h < 0.45 || h > 0.55 {
		t.Errorf("highlight halfway is %v", h)
	}
	gtx.Now = st.hlStart.Add(highlightFor + time.Millisecond)
	if h := a.highlight(gtx, keys); h != 0 {
		t.Errorf("highlight after the fade is %v", h)
	}
	if h := a.highlight(gtx, []string{"mic.agc"}); h != 0 {
		t.Errorf("another row is tinted: %v", h)
	}
	// Going back clears it.
	st.back.Click()
	f.frame()
	if st.hlKey != "" || st.page != pageHome {
		t.Fatalf("after back: page=%v highlight=%q", st.page, st.hlKey)
	}
	// Enter in the field opens the first result.
	st.search.SetText("fan")
	f.frame()
	f.r.Queue(key.Event{Name: key.NameReturn, State: key.Press})
	f.frame()
}

func TestSettingsPageScrollsToTarget(t *testing.T) {
	a := settingsApp(pageHome, nil, nil)
	f := &frames{w: 420, h: 300}
	a.settings.search.SetText("quality")
	f.frame(a)
	var e settingEntry
	for _, r := range searchSettings("quality") {
		if r.key == "mic.quality" {
			e = r
		}
	}
	a.openResult(e)
	f.frame(a)
	if first := a.settings.lists[pageMic].Position.First; first == 0 {
		t.Fatal("the Microphone page did not scroll to Voice quality")
	}
}

func TestMicTestStopsLeavingMicrophone(t *testing.T) {
	fb := quiet0()
	fb.snap.MicTest = true
	a := newShotApp(fb)
	a.settings.open = true
	a.setPage(pageMic)
	a.setPage(pageHome)
	deadline := time.Now().Add(2 * time.Second)
	for !fb.did("mictest false") && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !fb.did("mictest false") {
		t.Fatal("the microphone test kept running after leaving the page")
	}
}

func TestSettingsEscIgnoredWhileCapturing(t *testing.T) {
	a := newShotApp(quiet0())
	f := &settingsFrames{t: t, a: a}
	st := &a.settings
	a.openSettingsAt(pageShortcuts)
	f.frame()
	a.mu.Lock()
	st.capturing = 1
	a.mu.Unlock()
	f.press(key.NameEscape)
	if !st.open || st.page != pageShortcuts {
		t.Fatalf("Esc acted during capture: open=%v page=%v", st.open, st.page)
	}
}

func TestSettingsPagesLayOutAtEveryWidth(t *testing.T) {
	a := settingsApp(pageHome, func(s *engine.Snapshot) { *s = shareRoom(true) }, nil)
	withUpdate(a, readyStatus())
	for _, w := range []int{300, 340, 420, 600} {
		for p := settingsPage(0); p < numSettingsPages; p++ {
			a.settings.page = p
			var ops op.Ops
			for i := 0; i < 2; i++ {
				ops.Reset()
				gtx := layout.Context{Ops: &ops, Now: time.Now(), Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1}, Constraints: layout.Exact(image.Pt(w, 640))}
				if d := a.Layout(gtx); d.Size.X != w {
					t.Fatalf("%s at %d: width %d", settingsPageInfo[p].name, w, d.Size.X)
				}
			}
		}
	}
}

func TestHomeSummaries(t *testing.T) {
	a := newShotApp(quiet0())
	devs := []audio.DeviceInfo{{ID: "a", Name: "Realtek Mic"}, {ID: "b", Name: "Headset"}}
	s := a.cfg.Get()
	s.InputDevice, s.NoiseMode, s.GateMode = "b", config.NoiseAI, config.GateVoice
	sn := engine.Snapshot{}
	if got := a.pageSummary(pageMic, sn, s, devs, devs); got != "Headset · AI noise · Voice activation" {
		t.Errorf("microphone: %q", got)
	}
	s.InputDevice, s.NoiseMode, s.GateMode = "", config.NoiseStandard, config.GatePTT
	if got := a.pageSummary(pageMic, sn, s, devs, devs); got != "System default · Standard noise · Push to talk" {
		t.Errorf("microphone: %q", got)
	}
	s.OutputDevice, s.MasterVolume = "a", 1
	if got := a.pageSummary(pageSpeakers, sn, s, devs, devs); got != "Realtek Mic · 100%" {
		t.Errorf("speakers: %q", got)
	}
	s.MusicQuality, s.MusicDucking = config.MusicNormal, true
	if got := a.pageSummary(pageMusic, sn, s, devs, devs); got != "128 kbit/s · lower while talking on" {
		t.Errorf("music: %q", got)
	}
	s.MusicQuality, s.MusicDucking = config.MusicHigh, false
	if got := a.pageSummary(pageMusic, sn, s, devs, devs); got != "320 kbit/s · lower while talking off" {
		t.Errorf("music: %q", got)
	}
	s.ShareQuality, s.ShareCursor, s.ShareAudio = config.ShareHigh, false, true
	sn.ShareCaps.AudioSupported = true
	if got := a.pageSummary(pageScreen, sn, s, devs, devs); got != "High quality · cursor off · sound on" {
		t.Errorf("screen share: %q", got)
	}
	sn.ShareCaps.AudioSupported, sn.ShareCaps.AudioReason = false, "Needs Windows 10 version 2004 or newer."
	if got := a.pageSummary(pageScreen, sn, s, devs, devs); !strings.Contains(got, "needs Windows 10 version 2004") {
		t.Errorf("screen share without sound: %q", got)
	}
	if got := a.pageSummary(pageShortcuts, sn, s, devs, devs); got != "Mute · Deafen · Push-to-talk" {
		t.Errorf("shortcuts: %q", got)
	}
	s.Hotkeys.Mute, s.Hotkeys.Deafen, s.Hotkeys.Share, s.Hotkeys.PTT = config.Settings{}.Hotkeys.Mute, config.Settings{}.Hotkeys.Deafen, config.Settings{}.Hotkeys.Share, config.Settings{}.Hotkeys.PTT
	if got := a.pageSummary(pageShortcuts, sn, s, devs, devs); got != "None set" {
		t.Errorf("no shortcuts: %q", got)
	}
	s.Port = 7788
	if got := a.pageSummary(pageHosting, sn, s, devs, devs); got != "Port 7788" {
		t.Errorf("hosting: %q", got)
	}
	sn.Host = &engine.HostView{SharePolicy: config.PolicyHost}
	if got := a.pageSummary(pageHosting, sn, s, devs, devs); got != "Port 7788 · who can share: only me" {
		t.Errorf("hosting as host: %q", got)
	}
	if got := a.pageSummary(pageData, sn, s, devs, devs); got != "Not in a room" {
		t.Errorf("data usage outside a room: %q", got)
	}
	sn.Phase = engine.PhaseConnected
	sn.Data.UpBytes, sn.Data.DownBytes = 6_100_000, 6_200_000
	if got := a.pageSummary(pageData, sn, s, devs, devs); got != "12.3 MB this session" {
		t.Errorf("data usage: %q", got)
	}
	if got := a.pageSummary(pageGeneral, sn, s, devs, devs); got != "Tray · sounds · updates" {
		t.Errorf("general: %q", got)
	}
	// A device list that has not loaded yet does not call the device missing.
	s.InputDevice = "x"
	if got := deviceName("x", nil); got != "Selected device" {
		t.Errorf("loading: %q", got)
	}
	if got := deviceName("x", devs); got != "Unavailable device" {
		t.Errorf("gone: %q", got)
	}
}

func TestSettingsFooter(t *testing.T) {
	a := newShotApp(quiet0())
	a.version = "1.3.0"
	if got := a.footerText(); got != "SquadVoice 1.3.0 · dev build" {
		t.Errorf("no updater: %q", got)
	}
	for _, c := range []struct {
		st   update.Status
		want string
	}{
		{update.Status{State: update.StateIdle}, "up to date"},
		{update.Status{State: update.StateChecking}, "checking"},
		{readyStatus(), "update ready"},
		{update.Status{State: update.StateDisabled}, "updates off"},
	} {
		withUpdate(a, c.st)
		if got := a.footerText(); got != "SquadVoice 1.3.0 · "+c.want {
			t.Errorf("%v: %q", c.st.State, got)
		}
	}
}

func TestHostPanelOpensHostingSettings(t *testing.T) {
	a := newShotApp(quiet0())
	f := &frames{w: 420, h: 900}
	a.room.hostOpen = true
	f.frame(a)
	a.room.roomSet.Click()
	f.frame(a)
	if !a.settings.open || a.settings.page != pageHosting {
		t.Fatalf("Room settings: open=%v page=%v", a.settings.open, settingsPageInfo[a.settings.page].name)
	}
	// Back returns to the list; closing it returns to the host panel.
	a.settings.back.Click()
	f.frame(a)
	a.settings.back.Click()
	f.frame(a)
	if a.settings.open || !a.room.hostOpen {
		t.Fatalf("after closing: settings open=%v, host panel open=%v", a.settings.open, a.room.hostOpen)
	}
}
