package ui

import (
	"strings"

	"gioui.org/layout"
)

// settingEntry is one searchable setting: its title, words that also find it,
// the page it lives on and the key of its row on that page (the page highlights
// and scrolls to the row).
type settingEntry struct {
	key      string
	title    string
	keywords []string
	page     settingsPage
}

// settingsIndex lists every setting of the screen, in page order. A row that
// has no entry here cannot be found by search, so TestSettingsIndexReachesEveryRow
// checks the two against each other.
var settingsIndex = []settingEntry{
	{"prof.name", "Your name", []string{"name", "nickname", "profile", "display name", "avatar", "rename", "user"}, pageProfile},

	{"mic.level", "Live level", []string{"meter", "sensitivity", "threshold", "marker", "gate", "volume bar"}, pageMic},
	{"mic.test", "Hear yourself", []string{"test", "microphone test", "mic test", "echo", "listen", "feedback"}, pageMic},
	{"mic.auto", "Automatic sensitivity", []string{"auto", "background noise", "voice activation", "gate", "threshold", "set by hand"}, pageMic},
	{"mic.device", "Input device", []string{"microphone", "mic", "headset", "select", "input"}, pageMic},
	{"mic.volume", "Microphone volume", []string{"input volume", "gain", "loudness", "level"}, pageMic},
	{"mic.noise", "Noise removal", []string{"noise", "keyboard", "fan", "suppression", "rnnoise", "ai", "standard", "clean up"}, pageMic},
	{"mic.echo", "Echo cancellation", []string{"echo", "speakers", "feedback", "loopback", "headphones", "others hear themselves", "acoustic"}, pageMic},
	{"mic.agc", "Automatic gain", []string{"agc", "evens out", "loud", "quiet", "level"}, pageMic},
	{"mic.mode", "Voice activation or push to talk", []string{"mode", "ptt", "vox", "gate", "sending", "open mic"}, pageMic},
	{"mic.ptt", "Push-to-talk key", []string{"ptt", "hotkey", "shortcut", "key", "button", "mouse"}, pageMic},
	{"mic.quality", "Voice quality", []string{"bitrate", "kbit", "low", "medium", "high", "data", "codec", "opus"}, pageMic},

	{"spk.device", "Output device", []string{"speakers", "headphones", "headset", "audio device", "select", "output"}, pageSpeakers},
	{"spk.volume", "Everyone volume", []string{"master", "speakers", "loudness", "output volume", "volume"}, pageSpeakers},

	{"scr.quality", "Screen share quality", []string{"resolution", "fps", "bitrate", "auto", "low", "medium", "high", "upload"}, pageScreen},
	{"scr.cursor", "Show cursor", []string{"mouse", "pointer", "screen share"}, pageScreen},
	{"scr.hide", hideAppTitle, []string{"privacy", "own windows", "hide", "screen share"}, pageScreen},
	{"scr.sound", shareSoundTitle, []string{"audio", "game sound", "computer sound", "screen share"}, pageScreen},

	{"mus.duck", "Lower music while people talk", []string{"ducking", "quieter", "music volume", "talking"}, pageMusic},
	{"mus.quality", "Music quality", []string{"bitrate", "kbit", "stereo", "low", "normal", "high", "320", "128", "96"}, pageMusic},

	{"key.mute", "Mute shortcut", []string{"hotkey", "key", "keyboard", "ctrl", "shift"}, pageShortcuts},
	{"key.deafen", "Deafen shortcut", []string{"hotkey", "key", "keyboard", "ctrl", "shift"}, pageShortcuts},
	{"key.share", "Share screen shortcut", []string{"hotkey", "key", "keyboard", "screen share"}, pageShortcuts},
	{"key.admin", "Run as administrator", []string{"admin", "elevated", "shortcut", "hotkey", "not working"}, pageShortcuts},

	{"host.relays", "Private relays", []string{"relay", "server", "claim", "add a relay", "remove", "rename", "forget", "address", "code", "reset-owner"}, pageHosting},
	{"host.move", "Move my room to a relay", []string{"relay", "announce", "friends", "members", "new place", "stop moving"}, pageHosting},
	{"host.map", "Open a port on the router", []string{"upnp", "pcp", "nat-pmp", "port mapping", "router", "forward", "permission", "nat", "cgnat", "network"}, pageHosting},
	{"host.random", "Use a random port", []string{"port", "random", "20000", "59999", "network", "firewall"}, pageHosting},
	{"host.port", "UDP port", []string{"network", "firewall", "7788", "listen", "host"}, pageHosting},
	{"host.addr", "Public address", []string{"ip", "port forward", "forwarded", "router", "nat", "network", "host"}, pageHosting},
	{"host.share", "Who can share screen", []string{"policy", "room rules", "host", "permission", "everyone", "only me", "nobody"}, pageHosting},
	{"host.music", "Who can play music", []string{"policy", "room rules", "host", "permission", "everyone", "only me", "nobody"}, pageHosting},
	{"host.limit", "Video upload limit", []string{"bandwidth", "mbit", "room rules", "host", "screen share", "upload"}, pageHosting},

	{"data.usage", "Data usage", []string{"bandwidth", "network", "traffic", "mb", "upload", "download", "session", "relay"}, pageData},

	{"gen.update", "Updates", []string{"version", "check now", "install", "restart", "new version", "release"}, pageGeneral},
	{"gen.autoupdate", "Check for updates automatically", []string{"updates", "auto update", "background"}, pageGeneral},
	{"gen.tray", "Keep running in the tray when closed", []string{"tray", "close", "minimize", "background", "notification area", "quit"}, pageGeneral},
	{"gen.sounds", "Notification sounds", []string{"join", "leave", "mute", "beep", "chime", "alert"}, pageGeneral},
}

// searchSettings returns the settings that match q: a case-insensitive
// substring of the title or of one of the keywords. Title matches come first;
// each group keeps the order of the index. An empty query matches nothing.
func searchSettings(q string) []settingEntry {
	q = strings.ToLower(strings.TrimSpace(q))
	if q == "" {
		return nil
	}
	var byTitle, byWord []settingEntry
	for _, e := range settingsIndex {
		if strings.Contains(strings.ToLower(e.title), q) {
			byTitle = append(byTitle, e)
			continue
		}
		for _, k := range e.keywords {
			if strings.Contains(strings.ToLower(k), q) {
				byWord = append(byWord, e)
				break
			}
		}
	}
	return append(byTitle, byWord...)
}

// searchField is the "Search settings" box: a magnifier, the text and, once
// something is typed, a button that clears it.
func (a *App) searchField(gtx C) D {
	st := &a.settings
	focused := gtx.Focused(&st.search)
	border := colLine
	if focused {
		border = colAccent
	}
	return outlined(gtx, colPanel, border, 12, 0, func(gtx C) D {
		return layout.Inset{Left: 12, Right: 4, Top: 2, Bottom: 2}.Layout(gtx, func(gtx C) D {
			gtx.Constraints.Min.Y = gtx.Dp(38)
			kids := []layout.FlexChild{
				layout.Rigid(func(gtx C) D { return a.icon(gtx, icSearch, 18, colDim) }),
				layout.Rigid(spx(8).Layout),
				layout.Flexed(1, func(gtx C) D {
					gtx.Constraints.Min.Y = 0 // the row is centred; the field must not fill it
					return a.editor(gtx, &st.search, "Search settings")
				}),
			}
			if st.search.Len() > 0 {
				kids = append(kids, layout.Rigid(func(gtx C) D { return a.iconButton(gtx, &st.clearSearch, icClose, colSub, 32) }))
			} else {
				kids = append(kids, layout.Rigid(spx(8).Layout))
			}
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx, kids...)
		})
	})
}

// searchResults is the flat list shown instead of the groups while the field
// has text: each result is the setting and, muted, the page it is on.
func (a *App) searchResults(res []settingEntry) []pageItem {
	if len(res) == 0 {
		return []pageItem{plain(func(gtx C) D {
			return layout.Inset{Top: 24, Bottom: 24}.Layout(gtx, func(gtx C) D {
				gtx.Constraints.Min.X = gtx.Constraints.Max.X
				return a.label(gtx, "No settings match", 14, colSub, center)
			})
		})}
	}
	st := &a.settings
	rows := make([]setRow, len(res))
	for i, e := range res {
		i, e := i, e
		info := settingsPageInfo[e.page]
		rows[i] = setRow{click: &st.hit[i], bare: true, w: func(gtx C) D {
			return layout.Inset{Left: 12, Right: 10, Top: 9, Bottom: 9}.Layout(gtx, func(gtx C) D {
				return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
					layout.Rigid(func(gtx C) D { return a.iconTile(gtx, info.icon, info.tint) }),
					layout.Rigid(spx(12).Layout),
					layout.Flexed(1, func(gtx C) D {
						return layout.Flex{Alignment: layout.Baseline}.Layout(gtx,
							layout.Rigid(func(gtx C) D { return a.label(gtx, e.title, 14, colText, oneLine) }),
							layout.Flexed(1, func(gtx C) D { return a.label(gtx, " — "+info.name, 13, colDim, oneLine) }),
						)
					}),
					layout.Rigid(spx(6).Layout),
					layout.Rigid(func(gtx C) D { return a.icon(gtx, icChevronRight, 20, colDim) }),
				)
			})
		}}
	}
	return []pageItem{a.group("", rows...)}
}
