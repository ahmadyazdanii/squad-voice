package ui

import (
	"squadvoice/internal/audio"
	"squadvoice/internal/config"
	"squadvoice/internal/engine"
)

// dataFor is a data view of a session: voice about 51/102 kbit/s, and, with
// video, a share that uploads (guest sharer) or is relayed (host).
func dataFor(host, video bool) engine.DataView {
	d := engine.DataView{
		UpKbps: 51.2, DownKbps: 102.4, UpBytes: 6_100_000, DownBytes: 6_200_000,
		VoiceUpKbps: 51.2, VoiceDownKbps: 102.4, VoiceUpBytes: 6_100_000, VoiceDownBytes: 6_200_000,
	}
	if !video {
		return d
	}
	if host {
		// The host relays: 2.4 Mbit/s in from the sharer, 4.8 out to two viewers.
		d.VideoUpKbps, d.VideoDownKbps = 4800, 2400
		d.VideoUpBytes, d.VideoDownBytes = 96_400_000, 48_200_000
	} else {
		d.VideoUpKbps, d.VideoUpBytes = 2400, 48_300_000
		d.VideoDownKbps, d.VideoDownBytes = 0, 12_100_000
	}
	d.UpKbps += d.VideoUpKbps
	d.DownKbps += d.VideoDownKbps
	d.UpBytes += d.VideoUpBytes
	d.DownBytes += d.VideoDownBytes
	return d
}

// settingsApp is the settings screen on a page, in a room (guest or host) or
// outside one.
func settingsApp(tab settingsPage, mod func(*engine.Snapshot), pre func(*App)) *App {
	sn := shareRoom(false)
	if mod != nil {
		mod(&sn)
	}
	a := newShotApp(&fakeBackend{snap: sn})
	a.devCap = []audio.DeviceInfo{{ID: "a", Name: "Microphone (Realtek Audio)", IsDefault: true}, {ID: "b", Name: "Headset Mic (USB)"}}
	a.devRen = a.devCap
	a.settings.open, a.settings.page = true, tab
	if pre != nil {
		pre(a)
	}
	return a
}

func settingsScenarios() []scenario {
	var out []scenario
	add := func(name string, w, h int, a *App) { out = append(out, scenario{name: name, w: w, h: h, app: a}) }
	guest := func(video bool) func(*engine.Snapshot) {
		return func(s *engine.Snapshot) { s.Data = dataFor(false, video) }
	}
	host := func(video bool) func(*engine.Snapshot) {
		return func(s *engine.Snapshot) {
			*s = shareRoom(true)
			s.Data = dataFor(true, video)
			s.Host.SharePolicy, s.Host.ShareUploadLimitKbps = config.PolicyHost, 6000
		}
	}
	noRoom := func(s *engine.Snapshot) { *s = engine.Snapshot{} }
	ptt := func(a *App) { a.cfg.Update(func(s *config.Settings) { s.GateMode = config.GatePTT }) }
	search := func(q string) func(*App) { return func(a *App) { a.settings.search.SetText(q) } }

	// The home list.
	add("50-settings-home-guest", 420, 760, settingsApp(pageHome, guest(false), nil))
	add("50b-settings-home-host", 420, 760, settingsApp(pageHome, host(true), nil))
	add("50c-settings-home-no-room", 420, 760, settingsApp(pageHome, noRoom, nil))
	ready := settingsApp(pageHome, guest(false), nil)
	withUpdate(ready, readyStatus())
	add("50d-settings-home-update-ready", 420, 760, ready)
	add("50e-settings-home-narrow", 340, 700, settingsApp(pageHome, host(true), func(a *App) {
		a.cfg.Update(func(s *config.Settings) { s.InputDevice = "b" })
	}))
	add("50f-settings-home-short", 420, 480, settingsApp(pageHome, guest(false), nil))

	// Profile.
	profile := func(name string) func(*App) {
		return func(a *App) {
			a.cfg.Update(func(s *config.Settings) { s.Name = name })
			a.setPage(pageProfile)
		}
	}
	add("50g-settings-home-persian-name", 340, 700, settingsApp(pageHome, noRoom, func(a *App) {
		a.cfg.Update(func(s *config.Settings) { s.Name = "علی رضایی" })
	}))
	add("50h-settings-profile", 420, 560, settingsApp(pageHome, noRoom, profile("Alex")))
	add("50i-settings-profile-narrow", 340, 560, settingsApp(pageHome, noRoom, profile("")))
	add("50j-settings-profile-in-room", 420, 560, settingsApp(pageHome, guest(false), profile("Alex")))
	add("50k-settings-profile-persian-narrow", 340, 560, settingsApp(pageHome, guest(false), profile("علی رضایی")))

	// Search.
	add("51-settings-search-results", 420, 760, settingsApp(pageHome, guest(false), search("noise")))
	add("51b-settings-search-keyword", 420, 760, settingsApp(pageHome, guest(false), search("vol")))
	add("51c-settings-search-none", 420, 560, settingsApp(pageHome, guest(false), search("zzz")))
	add("51d-settings-search-narrow", 340, 700, settingsApp(pageHome, guest(false), search("key")))

	// The pages.
	add("52-settings-mic", 420, 1100, settingsApp(pageMic, guest(false), nil))
	add("52b-settings-mic-ptt", 420, 1100, settingsApp(pageMic, guest(false), ptt))
	add("52c-settings-mic-narrow", 340, 1200, settingsApp(pageMic, guest(false), nil))
	add("52d-settings-mic-narrow-ptt", 340, 1200, settingsApp(pageMic, guest(false), ptt))
	add("52e-settings-mic-device-open", 420, 1200, settingsApp(pageMic, guest(false), func(a *App) { a.settings.in.open = true }))
	add("52f-settings-mic-test-running", 420, 760, settingsApp(pageMic, func(s *engine.Snapshot) {
		s.MicTest, s.AudioRunning, s.MicLevelDB, s.MicPeakDB = true, true, -34, -22
	}, nil))
	add("53-settings-speakers", 420, 480, settingsApp(pageSpeakers, guest(false), nil))
	add("53b-settings-speakers-narrow", 340, 480, settingsApp(pageSpeakers, guest(false), func(a *App) { a.settings.out.open = true }))
	add("54-settings-screen", 420, 640, settingsApp(pageScreen, guest(false), func(a *App) {
		a.cfg.Update(func(s *config.Settings) { s.ShareQuality = config.ShareHigh })
	}))
	add("54b-settings-screen-narrow", 340, 640, settingsApp(pageScreen, guest(false), nil))
	add("54c-settings-screen-no-sound", 420, 640, settingsApp(pageScreen, func(s *engine.Snapshot) {
		s.ShareCaps.AudioSupported, s.ShareCaps.AudioReason = false, "Needs Windows 10 version 2004 or newer."
	}, nil))
	add("55-settings-music", 420, 520, settingsApp(pageMusic, guest(false), nil))
	add("55b-settings-music-narrow", 340, 520, settingsApp(pageMusic, guest(false), nil))
	add("56-settings-shortcuts", 420, 520, settingsApp(pageShortcuts, guest(false), nil))
	add("56b-settings-shortcuts-ptt", 420, 580, settingsApp(pageShortcuts, guest(false), ptt))
	add("56c-settings-shortcuts-narrow", 340, 600, settingsApp(pageShortcuts, host(true), ptt))
	add("57-settings-hosting-not-hosting", 420, 640, settingsApp(pageHosting, guest(false), nil))
	add("57b-settings-hosting-host", 420, 900, settingsApp(pageHosting, host(false), nil))
	add("57c-settings-hosting-host-narrow", 340, 1000, settingsApp(pageHosting, host(false), nil))
	add("58-settings-data-guest", 420, 640, settingsApp(pageData, guest(true), nil))
	add("58b-settings-data-host", 420, 700, settingsApp(pageData, host(true), nil))
	add("58c-settings-data-no-room", 420, 480, settingsApp(pageData, noRoom, nil))
	add("58d-settings-data-narrow", 340, 700, settingsApp(pageData, host(true), nil))
	add("59-settings-general", 420, 560, settingsApp(pageGeneral, noRoom, nil))
	add("59b-settings-general-narrow", 340, 560, settingsApp(pageGeneral, noRoom, nil))
	return out
}
