package ui

import (
	"image/color"
	"strings"

	"gioui.org/layout"

	"squadvoice/internal/audio"
	"squadvoice/internal/config"
	"squadvoice/internal/engine"
	"squadvoice/internal/hotkey"
	"squadvoice/internal/proto"
	"squadvoice/internal/update"
)

// settingsPage is one page of the settings screen: the home list or a page it
// opens.
type settingsPage int

// The pages. pageHome is the list that Settings opens on.
const (
	pageHome settingsPage = iota
	pageProfile
	pageMic
	pageSpeakers
	pageScreen
	pageMusic
	pageShortcuts
	pageHosting
	pageData
	pageGeneral
	numSettingsPages
)

var (
	tintGreen   = colGood
	tintBlue    = colAccent
	tintPurple  = rgb(0x9b7bf0)
	tintOrange  = rgb(0xf0974b)
	tintNeutral = colSub
)

var settingsPageInfo = [numSettingsPages]struct {
	name string
	icon iconID
	tint color.NRGBA
}{
	pageHome:      {"Settings", icSettings, tintNeutral},
	pageProfile:   {"Profile", icPerson, tintBlue},
	pageMic:       {"Microphone", icMic, tintGreen},
	pageSpeakers:  {"Speakers", icVolumeUp, tintBlue},
	pageScreen:    {"Screen share", icScreen, tintPurple},
	pageMusic:     {"Music player", icMusic, tintOrange},
	pageShortcuts: {"Shortcuts", icKeyboard, tintNeutral},
	pageHosting:   {"Hosting", icRouter, tintNeutral},
	pageData:      {"Data usage", icChart, tintNeutral},
	pageGeneral:   {"General", icTune, tintNeutral},
}

// homeGroups are the groups of the home list, in order.
var homeGroups = []struct {
	caption string
	pages   []settingsPage
}{
	{"", []settingsPage{pageProfile}},
	{"Voice", []settingsPage{pageMic, pageSpeakers}},
	{"Sharing", []settingsPage{pageScreen, pageMusic}},
	{"App", []settingsPage{pageShortcuts, pageHosting, pageData, pageGeneral}},
}

// meterPage reports whether the page shows live numbers that the engine has to
// produce in detail: the level meter (Microphone) and the data table (Data usage).
func (p settingsPage) meterPage() bool { return p == pageMic || p == pageData }

// deviceName is how a device is named in a row: its friendly name, "System
// default" when none is chosen, and "Unavailable device" when the chosen one is
// not in the list (a list that is still loading gives no verdict).
func deviceName(cur string, devs []audio.DeviceInfo) string {
	if cur == "" {
		return "System default"
	}
	for _, v := range devs {
		if v.ID == cur {
			return v.Name
		}
	}
	if len(devs) == 0 {
		return "Selected device"
	}
	return "Unavailable device"
}

func onOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

// noiseWord names the noise setting inside a summary.
func noiseWord(m config.NoiseMode) string {
	switch m {
	case config.NoiseOff:
		return "Noise off"
	case config.NoiseStandard:
		return "Standard noise"
	}
	return "AI noise"
}

func musicKbps(q config.MusicQuality) int {
	switch q {
	case config.MusicLow:
		return 96
	case config.MusicHigh:
		return 320
	}
	return 128
}

// shownName is the name others see for a stored one.
func shownName(name string) string {
	if name == "" {
		return proto.DefaultName
	}
	return name
}

// pageSummary is the live line under a page's title on the home list.
func (a *App) pageSummary(p settingsPage, snap engine.Snapshot, s config.Settings, devIn, devOut []audio.DeviceInfo) string {
	switch p {
	case pageProfile:
		return ltr(shownName(s.Name))
	case pageMic:
		mode := "Voice activation"
		if s.GateMode == config.GatePTT {
			mode = "Push to talk"
		}
		return deviceName(s.InputDevice, devIn) + " · " + noiseWord(s.NoiseMode) + " · " + mode
	case pageSpeakers:
		return deviceName(s.OutputDevice, devOut) + " · " + percent(float32(s.MasterVolume))
	case pageScreen:
		q := "Auto"
		for _, o := range shareQualities {
			if o.value == s.ShareQuality {
				q = o.label
			}
		}
		sound := "sound off"
		switch {
		case !snap.ShareCaps.AudioSupported:
			sound = "sound unavailable"
			if r := snap.ShareCaps.AudioReason; r != "" {
				sound = strings.ToLower(r[:1]) + strings.TrimSuffix(r[1:], ".")
			}
		case s.ShareAudio:
			sound = "sound on"
		}
		return q + " quality · cursor " + onOff(s.ShareCursor) + " · " + sound
	case pageMusic:
		if !snap.Music.CaptureOK && snap.Music.CaptureReason != "" {
			return snap.Music.CaptureReason
		}
		return strconvI(musicKbps(s.MusicQuality)) + " kbit/s · lower while talking " + onOff(s.MusicDucking)
	case pageShortcuts:
		var names []string
		for _, b := range a.shortcutActions(s) {
			if !b.bind.IsZero() {
				names = append(names, b.act.String())
			}
		}
		if len(names) == 0 {
			return "None set"
		}
		return strings.Join(names, " · ")
	case pageHosting:
		line := "Port " + s.PortString()
		if h := snap.Host; h != nil {
			line += " · who can share: " + strings.ToLower(policyLabel(h.SharePolicy))
		}
		return line
	case pageData:
		if roomEnded(snap.Phase) {
			return "Not in a room"
		}
		return formatBytes(snap.Data.UpBytes+snap.Data.DownBytes) + " this session"
	}
	return "Tray · sounds · updates"
}

func policyLabel(p config.SharePolicy) string {
	for _, o := range sharePolicies {
		if o.value == p {
			return o.label
		}
	}
	return sharePolicies[0].label
}

type shortcutAction struct {
	act  hotkey.Action
	bind hotkey.Binding
}

// shortcutActions are the actions the Shortcuts page lists, in order. Push to
// talk is there while it is the sending mode.
func (a *App) shortcutActions(s config.Settings) []shortcutAction {
	out := []shortcutAction{
		{hotkey.ActionMute, s.Hotkeys.Mute},
		{hotkey.ActionDeafen, s.Hotkeys.Deafen},
		{hotkey.ActionShare, s.Hotkeys.Share},
	}
	if s.GateMode == config.GatePTT {
		out = append(out, shortcutAction{hotkey.ActionPTT, s.Hotkeys.PTT})
	}
	return out
}

// updateWord is the update state in a few words, for the footer.
func (a *App) updateWord() string {
	if a.upd == nil {
		return "dev build"
	}
	st := a.upd.Status()
	switch st.State {
	case update.StateDisabled:
		return "updates off"
	case update.StateChecking, update.StateDownloading:
		return "checking"
	case update.StateReady:
		return "update ready"
	case update.StateManual:
		return "update available"
	case update.StateError:
		return "update check failed"
	}
	return "up to date"
}

// footerText is the line at the bottom of the home list.
func (a *App) footerText() string { return "SquadVoice " + a.version + " · " + a.updateWord() }

// homeItems are the three groups of the home list.
func (a *App) homeItems(snap engine.Snapshot, s config.Settings, devIn, devOut []audio.DeviceInfo) []pageItem {
	st := &a.settings
	var items []pageItem
	for _, g := range homeGroups {
		var rows []setRow
		for _, p := range g.pages {
			p := p
			info := settingsPageInfo[p]
			sum := a.pageSummary(p, snap, s, devIn, devOut)
			pill := ""
			if p == pageGeneral && a.upd != nil {
				if us := a.upd.Status(); us.State == update.StateReady {
					pill = us.Version + " ready"
				}
			}
			rows = append(rows, setRow{click: &st.homeBtn[p], bare: true, w: func(gtx C) D {
				return layout.Inset{Left: 12, Right: 10, Top: 10, Bottom: 10}.Layout(gtx, func(gtx C) D {
					return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
						layout.Rigid(func(gtx C) D {
							if p == pageProfile {
								return a.nameBadge(gtx, shownName(s.Name))
							}
							return a.iconTile(gtx, info.icon, info.tint)
						}),
						layout.Rigid(spx(12).Layout),
						layout.Flexed(1, func(gtx C) D {
							return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
								layout.Rigid(func(gtx C) D { return a.label(gtx, info.name, 14.5, colText, oneLine) }),
								layout.Rigid(func(gtx C) D { return a.label(gtx, sum, 12, colSub, oneLine) }),
							)
						}),
						layout.Rigid(func(gtx C) D {
							if pill == "" {
								return D{}
							}
							return layout.Inset{Left: 8, Right: 4}.Layout(gtx, func(gtx C) D {
								return a.chip(gtx, pill, rgb(0x07140e), colGood)
							})
						}),
						layout.Rigid(func(gtx C) D { return a.icon(gtx, icChevronRight, 20, colDim) }),
					)
				})
			}})
		}
		items = append(items, a.group(g.caption, rows...))
	}
	return items
}
