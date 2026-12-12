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
func settingsApp(tab settingsTab, mod func(*engine.Snapshot), pre func(*App)) *App {
	sn := shareRoom(false)
	if mod != nil {
		mod(&sn)
	}
	a := newShotApp(&fakeBackend{snap: sn})
	a.devCap = []audio.DeviceInfo{{ID: "a", Name: "Microphone (Realtek Audio)", IsDefault: true}, {ID: "b", Name: "Headset Mic (USB)"}}
	a.devRen = a.devCap
	a.settings.open, a.settings.tab = true, tab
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
	add("50-settings-general-guest", 420, 640, settingsApp(tabGeneral, guest(false), nil))
	add("50b-settings-general-guest-sharing", 420, 640, settingsApp(tabGeneral, guest(true), nil))
	add("51-settings-general-host", 420, 640, settingsApp(tabGeneral, host(true), nil))
	add("51b-settings-general-host-voice-only", 420, 640, settingsApp(tabGeneral, host(false), nil))
	add("52-settings-general-no-room", 420, 640, settingsApp(tabGeneral, func(s *engine.Snapshot) { *s = engine.Snapshot{} }, nil))
	add("53-settings-audio", 420, 900, settingsApp(tabAudio, guest(false), func(a *App) { a.settings.in.open = true }))
	add("54-settings-voice", 420, 760, settingsApp(tabVoice, guest(false), nil))
	add("55-settings-screen-guest", 420, 640, settingsApp(tabScreen, guest(false), func(a *App) {
		a.cfg.Update(func(s *config.Settings) { s.ShareQuality = config.ShareHigh })
	}))
	add("56-settings-screen-host", 420, 780, settingsApp(tabScreen, host(false), nil))
	add("57-settings-shortcuts", 420, 640, settingsApp(tabShortcuts, guest(false), nil))
	add("57b-settings-shortcuts-ptt", 420, 640, settingsApp(tabShortcuts, guest(false), func(a *App) {
		a.cfg.Update(func(s *config.Settings) { s.GateMode = config.GatePTT })
	}))
	add("58-settings-hosting", 420, 560, settingsApp(tabHosting, guest(false), nil))
	add("59-settings-general-narrow", 340, 560, settingsApp(tabGeneral, host(true), nil))
	add("59b-settings-shortcuts-narrow", 340, 560, settingsApp(tabShortcuts, host(true), func(a *App) {
		a.cfg.Update(func(s *config.Settings) { s.GateMode = config.GatePTT })
	}))
	add("59c-settings-voice-narrow", 340, 760, settingsApp(tabVoice, guest(false), nil))
	return out
}
