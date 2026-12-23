package ui

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"

	"squadvoice/internal/config"
	"squadvoice/internal/engine"
	"squadvoice/internal/media"
)

// testCover is a made-up album cover as the room receives it: a 96 x 96 JPEG.
func testCover() []byte {
	img := image.NewRGBA(image.Rect(0, 0, 96, 96))
	for y := 0; y < 96; y++ {
		for x := 0; x < 96; x++ {
			c := color.RGBA{R: uint8(40 + x), G: uint8(30 + y/2), B: uint8(150 - x/2), A: 255}
			dx, dy := x-48, y-48
			if dx*dx+dy*dy < 22*22 {
				c = color.RGBA{R: 245, G: 230, B: 190, A: 255}
			}
			if dx*dx+dy*dy < 6*6 {
				c = color.RGBA{R: 30, G: 24, B: 60, A: 255}
			}
			img.SetRGBA(x, y, c)
		}
	}
	var b bytes.Buffer
	_ = jpeg.Encode(&b, img, &jpeg.Options{Quality: 70})
	return b.Bytes()
}

// musicSnap is a room where music can be played; mod edits the music view.
func musicSnap(host bool, mod func(*engine.MusicView)) engine.Snapshot {
	sn := shareRoom(host)
	sn.Music = engine.MusicView{Supported: true, MayPlay: true, CaptureOK: true, Percent: 100}
	if mod != nil {
		mod(&sn.Music)
	}
	return sn
}

// listening is the view of someone else's music.
func listening(m *engine.MusicView) {
	m.Active, m.PlayerID, m.PlayerName, m.App, m.Quality = true, 2, "Sara", "Spotify", "normal"
	m.Title, m.Artist, m.Art, m.ArtVersion, m.Playing = "Blue Monday", "New Order", testCover(), 1, true
	m.MayPlay, m.Reason = false, "Sara is already playing music."
}

// playing is the view of your own music.
func playing(m *engine.MusicView) {
	listening(m)
	m.Self, m.PlayerID, m.PlayerName, m.CanControl, m.Kbps = true, 1, "Alex", true, 97
	m.MayPlay, m.Reason = true, ""
}

func fakeApps() []engine.MusicApp {
	return []engine.MusicApp{
		{PID: 4242, Exe: "Spotify.exe", Name: "Spotify", Active: true},
		{PID: 5150, Exe: "chrome.exe", Name: "Google Chrome", Active: true},
		{PID: 6001, Exe: "vlc.exe", Name: "VLC media player"},
		{PID: 6002, Exe: "Telegram.exe", Name: "علی رضایی - Telegram"},
	}
}

func fakeAppIcons() map[uint32]*image.RGBA {
	return map[uint32]*image.RGBA{
		4242: synthIcon(color.RGBA{R: 0x1d, G: 0xb9, B: 0x54, A: 255}),
		5150: synthIcon(color.RGBA{R: 0xe8, G: 0x4a, B: 0x3a, A: 255}),
		6001: synthIcon(color.RGBA{R: 0xf2, G: 0x8c, B: 0x1c, A: 255}),
	}
}

func musicApp(sn engine.Snapshot) (*App, *fakeBackend) {
	fb := &fakeBackend{snap: sn}
	fb.music.apps, fb.music.icons = fakeApps(), fakeAppIcons()
	return newShotApp(fb), fb
}

func openedPicker(sn engine.Snapshot, sel uint32, errTxt string) *App {
	a, _ := musicApp(sn)
	a.share.sheet = sheetMusic
	a.music.apps, a.music.loaded, a.music.sel, a.music.startErr = fakeApps(), true, sel, errTxt
	a.music.icons = fakeAppIcons()
	return a
}

func musicScenarios() []scenario {
	var out []scenario
	add := func(name string, w, h, crop int, a *App) {
		out = append(out, scenario{name: name, w: w, h: h, app: a, crop: crop})
	}
	hdr := func(name string, w, h int, sn engine.Snapshot, pre func(*App)) {
		a, _ := musicApp(sn)
		if pre != nil {
			pre(a)
		}
		crop := 150
		if w < 400 {
			crop = 235
		}
		add(name, w, h, crop, a)
	}
	// The header action: idle, dimmed, lit, beside the share pill, narrowest.
	hdr("70-header-music-idle", 420, 640, musicSnap(false, nil), nil)
	hdr("70b-header-music-idle-host", 420, 640, musicSnap(true, nil), nil)
	hdr("70c-header-music-busy", 420, 640, musicSnap(false, listening), nil)
	old := musicSnap(false, func(m *engine.MusicView) {
		m.Supported, m.MayPlay, m.Reason = false, false, "The host needs SquadVoice 1.3 for the Music player."
	})
	hdr("70d-header-music-old-host", 420, 640, old, nil)
	hdr("70e-header-music-playing", 420, 640, musicSnap(false, playing), nil)
	hdr("71-header-narrow-host", 340, 560, musicSnap(true, nil), nil)
	hdr("71b-header-narrow-guest", 340, 560, musicSnap(false, nil), nil)
	live := musicSnap(true, playing)
	live.MyShare = sharingSnap(true, false).MyShare
	live.Users[0].Sharing = true
	hdr("71c-header-narrow-host-sharing-and-music", 340, 560, live, func(a *App) {
		a.share.ctl = morph{init: true, cur: 1, from: 1, to: 1}
	})
	hdr("71d-header-wide-host-sharing-and-music", 420, 640, live, func(a *App) {
		a.share.ctl = morph{init: true, cur: 1, from: 1, to: 1}
	})

	// The picker.
	add("72-picker", 420, 700, 0, openedPicker(musicSnap(false, nil), 4242, ""))
	add("72b-picker-second-selected-high", 420, 700, 0, func() *App {
		a := openedPicker(musicSnap(false, nil), 6001, "")
		a.cfg.Update(func(s *config.Settings) { s.MusicQuality = config.MusicHigh })
		return a
	}())
	add("72c-picker-small-window", 420, 520, 0, openedPicker(musicSnap(false, nil), 5150, ""))
	add("72d-picker-narrow", 340, 600, 0, openedPicker(musicSnap(false, nil), 4242, ""))
	add("72e-picker-error", 420, 700, 0, openedPicker(musicSnap(false, nil), 4242, "That app is not playing sound any more. Start it, then refresh the list."))
	empty, _ := musicApp(musicSnap(false, nil))
	empty.share.sheet = sheetMusic
	empty.music.loaded = true
	add("72f-picker-empty", 420, 700, 0, empty)
	loading, _ := musicApp(musicSnap(false, nil))
	loading.share.sheet = sheetMusic
	add("72g-picker-loading", 420, 700, 0, loading)
	noIcons := openedPicker(musicSnap(false, nil), 0, "")
	noIcons.music.icons = nil
	add("72h-picker-nothing-selected-no-icons", 420, 700, 0, noIcons)

	// The music strip above the voice bar, in every state.
	card := func(name string, host bool, mod func(*engine.MusicView), w, h int, pre func(*App)) {
		a, _ := musicApp(musicSnap(host, mod))
		if pre != nil {
			pre(a)
		}
		add(name, w, h, 0, a)
	}
	open := func(a *App) { a.music.strip.expanded = true }
	card("73-music-playing-art", false, listening, 420, 640, nil)
	card("73-music-playing-art-expanded", false, listening, 420, 640, open)
	card("73b-music-playing-no-art", false, func(m *engine.MusicView) { listening(m); m.Art, m.ArtVersion = nil, 2 }, 420, 640, nil)
	card("73c-music-silent", false, func(m *engine.MusicView) { listening(m); m.Playing = false }, 420, 640, nil)
	card("73d-music-self-controls", false, playing, 420, 640, nil)
	card("73e-music-self-paused", false, func(m *engine.MusicView) { playing(m); m.Playing, m.Paused = false, true }, 420, 640, nil)
	card("73f-music-self-no-media-session", false, func(m *engine.MusicView) {
		playing(m)
		m.CanControl, m.Title, m.Artist, m.Art = false, "", "", nil
	}, 420, 640, nil)
	card("73g-music-host-stop", true, listening, 420, 640, open)
	card("73h-music-muted-and-quiet", false, func(m *engine.MusicView) { listening(m); m.Muted, m.Percent = true, 60 }, 420, 640, open)
	card("73i-music-volume-150", false, func(m *engine.MusicView) { listening(m); m.Percent = 150 }, 420, 640, open)
	card("73j-music-long-title", false, func(m *engine.MusicView) {
		listening(m)
		m.Title = "Sandstorm (Radio Edit) [Remastered 2009] - Extended Original Mix"
		m.Artist = "Darude featuring several other artists"
		m.PlayerName = "A person with a very long display name"
	}, 420, 640, nil)
	card("73k-music-persian", false, func(m *engine.MusicView) {
		listening(m)
		m.Title, m.Artist, m.PlayerName = "ای ایران", "گروه ماهور", "علی رضایی"
	}, 420, 640, nil)
	card("73l-music-app-name-only", false, func(m *engine.MusicView) { listening(m); m.Title, m.Artist, m.Art = "", "", nil }, 420, 640, nil)
	card("73m-music-narrow", false, listening, 340, 560, nil)
	card("73m-music-narrow-expanded", false, listening, 340, 560, open)
	card("73n-music-narrow-self", false, playing, 340, 560, nil)
	card("73o-music-narrow-host", true, listening, 340, 560, open)
	busy, _ := musicApp(musicSnap(false, listening))
	busy.showToast("Sara is already playing music.")
	busy.toastEnd = time.Now().Add(time.Hour) // still there when the picture is taken
	add("74-music-busy-for-others-with-hint", 420, 640, 0, busy)
	ended, _ := musicApp(musicSnap(false, func(m *engine.MusicView) { m.EndReason = "The host stopped your music." }))
	add("74b-music-ended-banner", 420, 640, 0, ended)

	// Data usage with the Music row, and the settings entries.
	data := func(name string, host bool, d func(*engine.DataView), tab settingsPage, w, h int) {
		out = append(out, scenario{name: name, w: w, h: h, app: settingsApp(tab, func(s *engine.Snapshot) {
			if host {
				*s = shareRoom(true)
				s.Host.MusicPolicy = config.PolicyHost
			}
			s.Music = engine.MusicView{Supported: true, MayPlay: true, CaptureOK: true, Percent: 100}
			s.Data = dataFor(host, true)
			d(&s.Data)
		}, nil)})
	}
	withMusic := func(d *engine.DataView) {
		d.MusicUpKbps, d.MusicDownKbps, d.MusicUpBytes, d.MusicDownBytes = 97, 96, 11_800_000, 11_500_000
		d.UpKbps += d.MusicUpKbps
		d.DownKbps += d.MusicDownKbps
		d.UpBytes += d.MusicUpBytes
		d.DownBytes += d.MusicDownBytes
		d.VoiceUpKbps, d.VoiceDownKbps = 51.2, 102.4
	}
	data("75-data-usage-music-guest", false, withMusic, pageData, 420, 760)
	data("75b-data-usage-music-host", true, withMusic, pageData, 420, 860)
	data("75c-data-usage-no-music", false, func(*engine.DataView) {}, pageData, 420, 760)
	data("76-settings-music-guest", false, func(*engine.DataView) {}, pageMusic, 420, 760)
	data("76b-settings-hosting-music-policy", true, func(*engine.DataView) {}, pageHosting, 420, 900)
	data("76c-settings-hosting-music-policy-narrow", true, func(*engine.DataView) {}, pageHosting, 340, 1000)
	data("76d-settings-home-without-music", false, func(*engine.DataView) {}, pageHome, 420, 640)
	return out
}

// Layout of all music scenarios must work without a GPU.

func TestMusicScenariosLayOut(t *testing.T) {
	if n := len(musicScenarios()); n < 30 {
		t.Fatalf("%d scenarios", n)
	}
}

// ---- behaviour ----

func roomFrames(a *App, w, h int) *frames { return &frames{w: w, h: h} }

// The header buttons are 40 dp wide; the gear is the last, and the crown (host
// only) and the music action are the ones before it. The glyph of a button
// sits 9 dp inside its box, and the header leaves 10 dp at the right.
func headerButtonPoint(w, fromRight int) image.Point {
	return image.Pt(w-10-40*fromRight+20, 12+20)
}

// headerMusicPoint is where the music action sits in a guest's header.
func headerMusicPoint(w int) image.Point { return headerButtonPoint(w, 2) }

func TestMusicHeaderActionOpensPickerAndListsApps(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, fb := musicApp(musicSnap(false, nil))
		f := &frames{w: 420, h: 640}
		f.frame(a)
		f.click(a, headerMusicPoint(f.w))
		if a.share.sheet != sheetMusic {
			t.Fatalf("sheet %v, want the music picker", a.share.sheet)
		}
		synctest.Wait() // the list is made in the background
		a.mu.Lock()
		n, sel := len(a.music.apps), a.music.sel
		a.mu.Unlock()
		if n != 4 || sel != 4242 {
			t.Fatalf("%d apps, selected %d: the app that plays now should be preselected", n, sel)
		}
		f.frame(a)
		// Start: the engine is asked for the selected app.
		for y := f.h - 70; y < f.h-20; y += 4 {
			f.click(a, image.Pt(f.w/2, y))
			fb.music.mu.Lock()
			n := len(fb.music.started)
			fb.music.mu.Unlock()
			if n > 0 {
				break
			}
		}
		settled(t, "start called", func() bool { fb.music.mu.Lock(); defer fb.music.mu.Unlock(); return len(fb.music.started) == 1 })
		if fb.music.started[0] != 4242 {
			t.Fatalf("started %v", fb.music.started)
		}
	})
}

// settled waits until what the last action started in the background is done
// (every goroutine of the bubble is blocked) and then checks f.
func settled(t *testing.T, what string, f func() bool) {
	t.Helper()
	synctest.Wait()
	if !f() {
		t.Fatalf("did not happen: %s", what)
	}
}

func TestMusicHeaderActionExplainsWhyNot(t *testing.T) {
	for name, c := range map[string]struct {
		sn   engine.Snapshot
		want string
	}{
		"busy":     {musicSnap(false, listening), "Sara is already playing music."},
		"old host": {musicSnap(false, func(m *engine.MusicView) { m.Supported, m.MayPlay, m.Reason = false, false, "" }), "The host needs SquadVoice 1.3 for the Music player."},
		"policy":   {musicSnap(false, func(m *engine.MusicView) { m.MayPlay, m.Reason = false, "The host does not allow music in this room." }), "The host does not allow music in this room."},
		"no capture": {musicSnap(false, func(m *engine.MusicView) {
			m.CaptureOK, m.CaptureReason = false, "Needs Windows 10 version 2004 or newer."
		}), "Needs Windows 10 version 2004 or newer."},
		"playing": {musicSnap(false, playing), "Your music is playing. Stop it with the stop button above the voice bar."},
	} {
		a, _ := musicApp(c.sn)
		f := &frames{w: 420, h: 640}
		f.frame(a)
		f.click(a, headerMusicPoint(f.w))
		if a.share.sheet == sheetMusic {
			t.Errorf("%s: the picker opened", name)
		}
		if got := a.currentToast(); got != c.want {
			t.Errorf("%s: toast %q, want %q", name, got, c.want)
		}
	}
}

func TestMusicPickerClosesWhenMusicStartsOrRoomEnds(t *testing.T) {
	a, fb := musicApp(musicSnap(false, nil))
	a.share.sheet = sheetMusic
	f := &frames{w: 420, h: 640}
	f.frame(a)
	if a.share.sheet != sheetMusic {
		t.Fatal("closed by itself")
	}
	fb.snap = musicSnap(false, playing)
	f.frame(a)
	if a.share.sheet != sheetNone {
		t.Fatal("the picker stays open while you play")
	}
	// The list is dropped when the sheet is not on screen.
	a.music.apps, a.music.icons, a.music.loaded = fakeApps(), fakeAppIcons(), true
	f.frame(a)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.music.apps != nil || a.music.icons != nil {
		t.Fatal("app list kept after the picker closed")
	}
}

func TestMusicPickerStartErrorAndQuality(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := openedPicker(musicSnap(false, nil), 4242, "")
		fb := a.be.(*fakeBackend)
		fb.music.startFn = func(uint32) error {
			return errString("That app is not playing sound any more. Start it, then refresh the list.")
		}
		a.startMusic(4242)
		settled(t, "error shown", func() bool { a.mu.Lock(); defer a.mu.Unlock(); return a.music.startErr != "" && !a.music.starting })
		f := &frames{w: 420, h: 700}
		f.frame(a)
		// Quality buttons set the quality through the backend: Normal is the middle one.
		for y := 480; y < 640; y += 5 {
			f.click(a, image.Pt(f.w-60, y))
		}
		found := false
		for _, c := range fb.music.called() {
			if c == "quality high" {
				found = true
			}
		}
		if !found {
			t.Fatalf("calls %v", fb.music.called())
		}
	})
}

type errString string

func (e errString) Error() string { return string(e) }

// stripBand is the part of the window where the music strip is: above the voice
// bar, which is about 165 dp high.
func stripBand(h int) (from, to int) { return h - 340, h - 165 }

// clickBand clicks along the vertical line x through the band until done. pre
// runs before every click (to put a state back that an earlier click changed).
func clickBand(f *frames, a layouter, x int, done func() bool, pre ...func()) bool {
	from, to := stripBand(f.h)
	for y := to; y >= from; y -= 3 {
		for _, p := range pre {
			p()
		}
		f.click(a, image.Pt(x, y))
		if done() {
			return true
		}
	}
	return false
}

func TestMusicStripListenerControls(t *testing.T) {
	a, fb := musicApp(musicSnap(false, listening))
	f := &frames{w: 420, h: 640}
	f.frame(a)
	st := &a.music.strip
	if st.expanded {
		t.Fatal("the volume row is open from the start")
	}
	// The speaker button expands the strip, a second click collapses it.
	if !clickBand(f, a, f.w-pagePad-19, func() bool { return st.expanded }) {
		t.Fatal("the speaker button did not expand the strip")
	}
	f.click(a, image.Pt(f.w-pagePad-19, 0)) // elsewhere: nothing
	if !st.expanded {
		t.Fatal("collapsed by a click elsewhere")
	}
	// The volume row has the mute button at the left and a slider.
	muted := func() bool { fb.music.mu.Lock(); defer fb.music.mu.Unlock(); return len(fb.music.muted) > 0 }
	if !clickBand(f, a, pagePad+18, muted) {
		t.Fatal("the mute button did not reach the backend")
	}
	if fb.music.muted[0] != true {
		t.Fatalf("muted %v", fb.music.muted)
	}
	// Dragging the slider sets the volume; the middle is 100%.
	a2, fb2 := musicApp(musicSnap(false, func(m *engine.MusicView) { listening(m); m.Percent = 50 }))
	a2.music.strip.expanded = true
	f2 := &frames{w: 420, h: 640}
	f2.frame(a2)
	vol := func() bool { fb2.music.mu.Lock(); defer fb2.music.mu.Unlock(); return len(fb2.music.vol) > 0 }
	if !clickBand(f2, a2, 220, vol) {
		t.Fatal("the slider did not reach the backend")
	}
	if v := fb2.music.vol[0]; v < 60 || v > 160 {
		t.Fatalf("volume %v", fb2.music.vol)
	}
	// Collapse again with the speaker button.
	if !clickBand(f, a, f.w-pagePad-19, func() bool { return !st.expanded }) {
		t.Fatal("the speaker button did not collapse the strip")
	}
	// A listener has no stop button, not even expanded.
	for _, c := range fb.music.called() {
		if c == "stop" || c == "stop user 2" {
			t.Fatalf("a listener stopped the music: %v", fb.music.called())
		}
	}
}

func TestMusicStripExpandedShowsTheVolume(t *testing.T) {
	// The expanded strip is taller, by the volume row that opens above it.
	height := func(expanded bool) int {
		a, _ := musicApp(musicSnap(false, listening))
		a.music.strip.expanded = expanded
		var ops op.Ops
		gtx := layout.Context{Ops: &ops, Now: time.Now(), Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1},
			Constraints: layout.Constraints{Max: image.Pt(420, 640)}}
		return a.musicStrip(gtx, a.be.Snapshot()).Size.Y
	}
	c, e := height(false), height(true)
	if c < 60 || e < c+36 {
		t.Fatalf("collapsed %d, expanded %d", c, e)
	}
	// No music, no strip, and the state is forgotten.
	a, _ := musicApp(musicSnap(false, nil))
	a.music.strip.expanded = true
	var ops op.Ops
	gtx := layout.Context{Ops: &ops, Now: time.Now(), Metric: unit.Metric{PxPerDp: 1, PxPerSp: 1},
		Constraints: layout.Constraints{Max: image.Pt(420, 640)}}
	if d := a.musicStrip(gtx, a.be.Snapshot()); d.Size.Y != 0 || a.music.strip.expanded {
		t.Fatalf("strip without music: %v expanded=%v", d.Size, a.music.strip.expanded)
	}
}

func TestMusicStripStop(t *testing.T) {
	// The player: the stop button is the last of the transport row.
	a, fb := musicApp(musicSnap(false, playing))
	f := &frames{w: 420, h: 640}
	f.frame(a)
	if !clickBand(f, a, f.w-pagePad-16, func() bool { return len(fb.music.called()) > 0 }) {
		t.Fatal("no click reached the backend")
	}
	if got := fb.music.called(); got[0] != "stop" {
		t.Fatalf("calls %v", got)
	}
	// The host who is not the player: the stop button is in the expanded row.
	a, fb = musicApp(musicSnap(true, listening))
	f = &frames{w: 420, h: 640}
	f.frame(a)
	a.music.strip.expanded = true
	f.frame(a)
	hit := func() bool {
		for _, c := range fb.music.called() {
			if c == "stop user 2" {
				return true
			}
		}
		return false
	}
	if !clickBand(f, a, f.w-pagePad-16, hit, func() { a.music.strip.expanded = true }) {
		t.Fatalf("the host could not stop the music: %v", fb.music.called())
	}
}

func TestMusicStripPlayerTransport(t *testing.T) {
	a, fb := musicApp(musicSnap(false, playing))
	f := &frames{w: 420, h: 640}
	f.frame(a)
	got := map[string]bool{}
	from, to := stripBand(f.h)
	for x := f.w - pagePad - 150; x < f.w-pagePad-45; x += 5 {
		for y := from; y < to; y += 5 {
			f.click(a, image.Pt(x, y))
		}
	}
	for _, c := range fb.music.called() {
		got[c] = true
	}
	for _, want := range []string{"previous", "playpause", "next"} {
		if !got[want] {
			t.Errorf("no %q in %v", want, fb.music.called())
		}
	}
	if got["stop"] {
		t.Errorf("the transport row stopped the music: %v", fb.music.called())
	}
	_ = media.Next
	// A player cannot expand the strip: there is no speaker button.
	if a.music.strip.expanded {
		t.Fatal("the player's strip expanded")
	}
}

func TestMusicStripOnlyWhileMusicPlays(t *testing.T) {
	if musicStripShown(musicSnap(false, nil)) {
		t.Fatal("a strip without music")
	}
	if !musicStripShown(musicSnap(false, listening)) {
		t.Fatal("no strip with music")
	}
}

func TestMusicTextLines(t *testing.T) {
	m := engine.MusicView{App: "Spotify", PlayerName: "Sara"}
	if got := musicOwner(m); got != "Sara's Spotify" {
		t.Errorf("%q", got)
	}
	m.Self = true
	if got := musicOwner(m); got != "your Spotify" {
		t.Errorf("%q", got)
	}
	if got := musicOwner(engine.MusicView{}); got != "someone's an app" {
		t.Errorf("%q", got)
	}
	for _, c := range []struct {
		m          engine.MusicView
		title, sub string
	}{
		{engine.MusicView{Title: "Blue Monday", Artist: "New Order", App: "Spotify", PlayerName: "Sara"}, "Blue Monday", "New Order · Sara's Spotify"},
		{engine.MusicView{Title: "T", App: "Spotify", Self: true}, "T", "your Spotify"},
		{engine.MusicView{Artist: "A", App: "Spotify", PlayerName: "Sara"}, "A", "Sara's Spotify"},
		{engine.MusicView{App: "Spotify", PlayerName: "Sara"}, musicName, "Sara's Spotify"},
	} {
		if title, sub := musicLines(c.m); title != c.title || sub != c.sub {
			t.Errorf("musicLines %+v = %q, %q", c.m, title, sub)
		}
	}
}

// The equalizer moves only while the music plays, and the window asks for
// frames only then.
func TestEqualizerMovesOnlyWhilePlaying(t *testing.T) {
	t0 := time.Unix(1_000_000, 0)
	rest := eqHeights(t0, false)
	for i := 1; i < 20; i++ {
		if eqHeights(t0.Add(time.Duration(i)*37*time.Millisecond), false) != rest {
			t.Fatal("the resting bars move")
		}
	}
	moved := false
	for i := 1; i < 20; i++ {
		h := eqHeights(t0.Add(time.Duration(i)*37*time.Millisecond), true)
		if h != eqHeights(t0, true) {
			moved = true
		}
		for _, v := range h {
			if v < 0.15 || v > 1.001 {
				t.Fatalf("bar %v out of range", v)
			}
		}
	}
	if !moved {
		t.Fatal("the bars do not move while playing")
	}
}

func TestAnimationOnlyWhileMusicFlowsAndVisible(t *testing.T) {
	layout1 := func(a *App) {
		f := &frames{w: 420, h: 640}
		f.frame(a)
	}
	a, fb := musicApp(musicSnap(false, listening))
	layout1(a)
	if !a.eqAnim.Load() || !a.animating.Load() {
		t.Fatalf("not animating while music plays: eq=%v animating=%v", a.eqAnim.Load(), a.animating.Load())
	}
	fb.snap = musicSnap(false, func(m *engine.MusicView) { listening(m); m.Playing = false })
	layout1(a)
	if a.eqAnim.Load() {
		t.Fatal("the equalizer still asks for frames while the music is silent")
	}
	fb.snap = musicSnap(false, listening)
	a.minimized.Store(true)
	layout1(a)
	if a.eqAnim.Load() || a.animating.Load() {
		t.Fatal("animating while minimized")
	}
	a.minimized.Store(false)
	a.settings.open = true
	layout1(a)
	if a.eqAnim.Load() {
		t.Fatal("animating behind the settings screen")
	}
	fb.snap = musicSnap(false, nil)
	a.settings.open = false
	layout1(a)
	if a.eqAnim.Load() {
		t.Fatal("animating without music")
	}
}

func TestMusicSettingsReachTheBackend(t *testing.T) {
	musicSnapHost := func(s *engine.Snapshot) {
		*s = shareRoom(true)
		s.Music = engine.MusicView{Supported: true, MayPlay: true, CaptureOK: true, Percent: 100}
	}
	sweep := func(a *App, until func() bool) {
		f := &frames{w: 420, h: 1100}
		f.frame(a)
		for y := 60; y < 1000 && !until(); y += 3 {
			f.click(a, image.Pt(f.w-50, y))
			for x := 60; x < f.w-30; x += 35 {
				f.click(a, image.Pt(x, y))
			}
		}
	}
	called := func(a *App, want string) bool {
		for _, c := range a.be.(*fakeBackend).music.called() {
			if c == want {
				return true
			}
		}
		return false
	}
	// The Music player page has the ducking toggle and the quality buttons.
	a := settingsApp(pageMusic, musicSnapHost, nil)
	sweep(a, func() bool { return called(a, "duck off") && called(a, "quality low") })
	for _, w := range []string{"duck off", "quality low"} {
		if !called(a, w) {
			t.Errorf("%q never reached the backend: %v", w, a.be.(*fakeBackend).music.called())
		}
	}
	// The host's policy is a room rule, on the Hosting page.
	h := settingsApp(pageHosting, musicSnapHost, nil)
	sweep(h, func() bool { return called(h, "policy host") })
	if !called(h, "policy host") {
		t.Errorf("the music policy never reached the backend: %v", h.be.(*fakeBackend).music.called())
	}
	// A guest has no policy buttons.
	g := settingsApp(pageHosting, func(s *engine.Snapshot) {
		*s = shareRoom(false)
		s.Music = engine.MusicView{Supported: true, MayPlay: true, Percent: 100}
	}, nil)
	gf := &frames{w: 420, h: 1100}
	gf.frame(g)
	for y := 300; y < 1000; y += 6 {
		for x := 60; x < gf.w-30; x += 70 {
			gf.click(g, image.Pt(x, y))
		}
	}
	for _, c := range g.be.(*fakeBackend).music.called() {
		if strings.HasPrefix(c, "policy") {
			t.Fatalf("a guest changed the policy: %v", c)
		}
	}
}

func TestDataUsageMusicRowText(t *testing.T) {
	d := engine.DataView{MusicUpKbps: 97, MusicDownKbps: 0, MusicUpBytes: 1_000_000}
	r := dataRows(d)[2]
	if r.name != "Music" || r.dimmed || formatRate(r.upKbps) != "97 kbit/s" || formatBytesShort(r.upB) != "1.0 MB" {
		t.Fatalf("%+v", r)
	}
}

// The narrow host header keeps all four buttons: the music action is reachable
// at 340 dp, the crown and the gear sit to its right.
func TestMusicActionReachableInNarrowHostHeader(t *testing.T) {
	a, _ := musicApp(musicSnap(true, nil))
	f := &frames{w: 340, h: 560}
	f.frame(a)
	f.click(a, headerButtonPoint(f.w, 3))
	if a.share.sheet != sheetMusic {
		t.Fatal("the music action did not open the picker")
	}
	// The crown is the next one, then the gear.
	b, _ := musicApp(musicSnap(true, nil))
	g := &frames{w: 340, h: 560}
	g.frame(b)
	g.click(b, headerButtonPoint(g.w, 2))
	if !b.room.hostOpen {
		t.Fatal("the crown did not open the host panel")
	}
}
