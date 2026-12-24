package ui

import (
	"fmt"
	"image"
	"strings"

	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/widget"

	"squadvoice/internal/audio"
	"squadvoice/internal/codec"
	"squadvoice/internal/config"
	"squadvoice/internal/engine"
	"squadvoice/internal/hotkey"
	"squadvoice/internal/update"
)

// pageCtx is what a sub page needs to build its items.
type pageCtx struct {
	snap      engine.Snapshot
	s         config.Settings
	devIn     []audio.DeviceInfo
	devOut    []audio.DeviceInfo
	capturing int
}

// pageItems are the entries of the scrolling list of page p. Building them does
// no layout, so tests can read the keys of every row.
func (a *App) pageItems(p settingsPage, d pageCtx) []pageItem {
	switch p {
	case pageProfile:
		return a.profilePage(d.snap)
	case pageMic:
		return a.micPage(d)
	case pageSpeakers:
		return a.speakersPage(d)
	case pageScreen:
		return a.screenPage(d.snap, d.s)
	case pageMusic:
		return a.musicPage(d.s)
	case pageShortcuts:
		return a.shortcutsPage(d.s, d.capturing)
	case pageHosting:
		return a.hostingPage(d.snap, d.s)
	case pageData:
		return a.dataPage(d.snap)
	}
	return a.generalPage(d.snap)
}

// profileAvatar is the size of the picture on the Profile page.
const profileAvatar = 72

// profilePage is Profile: what others see of you.
func (a *App) profilePage(snap engine.Snapshot) []pageItem {
	picture := func(gtx C) D {
		return layout.Inset{Bottom: 18}.Layout(gtx, func(gtx C) D {
			gtx.Constraints.Min.X = gtx.Constraints.Max.X
			return layout.N.Layout(gtx, func(gtx C) D {
				return a.avatar(gtx, shownName(a.cfg.Get().Name), profileAvatar, false)
			})
		})
	}
	return []pageItem{
		plain(picture),
		a.group("", setRow{keys: []string{"prof.name"}, w: a.stackedRow("Your name", func(gtx C) D {
			note := ""
			if snap.Phase != engine.PhaseIdle {
				// The name is sent when a room is entered.
				note = "Your new name shows the next time you enter a room."
			}
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				layout.Rigid(a.nameField),
				layout.Rigid(a.noteLine("Friends see this name in a room.")),
				layout.Rigid(a.noteLine(note)),
			)
		})}),
	}
}

// nameBadge is the user's avatar, as large as the icon of a settings row.
func (a *App) nameBadge(gtx C, name string) D {
	px, ring := gtx.Dp(26), gtx.Dp(3) // avatar keeps a ring of 3 dp around its disc
	defer op.Offset(image.Pt(-ring, -ring)).Push(gtx.Ops).Pop()
	a.avatar(gtx, name, 32, false)
	return D{Size: image.Pt(px, px)}
}

// dbText shows a level as "−52 dB", with a real minus sign.
func dbText(db float64) string {
	return strings.Replace(fmt.Sprintf("%.0f dB", db), "-", "−", 1)
}

// micPage is Microphone: the live level, the device and its volume, the clean
// up and how your voice is sent.
func (a *App) micPage(d pageCtx) []pageItem {
	st := &a.settings
	s, snap := d.s, d.snap
	ptt := s.GateMode == config.GatePTT

	var nb [len(noiseOptions)]*widget.Clickable
	var nl [len(noiseOptions)]string
	nsel, nline := 0, ""
	for i, o := range noiseOptions {
		nb[i], nl[i] = a.noiseButton(o.mode), o.name
		if o.mode == s.NoiseMode {
			nsel, nline = i, o.line
		}
	}
	var eb [len(echoOptions)]*widget.Clickable
	var el [len(echoOptions)]string
	esel := 0
	for i, o := range echoOptions {
		eb[i], el[i] = a.echoButton(o.mode), o.name
		if o.mode == s.EchoMode {
			esel = i
		}
	}
	modeB := []*widget.Clickable{&st.modeVoice, &st.modePTT}
	modeL := []string{"Voice activation", "Push to talk"}
	msel := 0
	if ptt {
		msel = 1
	}
	cur := codec.ParseQuality(s.VoiceQuality)
	qb := []*widget.Clickable{&st.qLow, &st.qMed, &st.qHigh}
	ql := make([]string, len(qualityOptions))
	qsel, qline := 0, ""
	for i, o := range qualityOptions {
		ql[i] = o.name
		if o.q == cur {
			qsel, qline = i, qualityLine(o)
		}
	}

	sending := []setRow{
		{keys: []string{"mic.mode"}, w: a.segRow("Mode", "", modeB, modeL, msel)},
	}
	if ptt {
		sending = append(sending, setRow{keys: []string{"mic.ptt"}, w: func(gtx C) D {
			return a.hotkeyRow(gtx, hotkey.ActionPTT, s.Hotkeys.PTT, d.capturing)
		}})
	}
	sending = append(sending, setRow{keys: []string{"mic.quality"}, w: a.segRow("Voice quality", qline, qb, ql, qsel)})

	var items []pageItem
	items = append(items,
		a.group("Live level", setRow{keys: []string{"mic.level", "mic.test", "mic.auto"}, w: func(gtx C) D { return a.levelCard(gtx, snap, s) }}),
		a.group("Device",
			setRow{keys: []string{"mic.device"}, w: a.stackedRow("Input device", func(gtx C) D {
				return a.deviceSelect(gtx, &st.in, s.InputDevice, d.devIn, func(id string) {
					a.cfg.Update(func(c *config.Settings) { c.InputDevice = id })
					a.applyCfg()
				})
			})},
			setRow{keys: []string{"mic.volume"}, w: a.sliderRow("Microphone volume", &st.inVol, percent(st.inVol.Value*2))},
		),
		a.group("Clean up",
			setRow{keys: []string{"mic.noise"}, w: a.segRow("Noise removal", nline, nb[:], nl[:], nsel)},
			setRow{keys: []string{"mic.echo"}, w: a.segRow("Echo cancellation", echoNote(snap, s.EchoMode), eb[:], el[:], esel)},
			setRow{keys: []string{"mic.agc"}, w: a.toggleLine("Automatic gain", "Evens out how loud you are.", &st.agc, true)},
		),
		a.group("Sending", sending...),
	)
	return items
}

// levelCard is the one live meter: the level bar with the sensitivity marker,
// what it means, the test that plays your voice back and the automatic switch.
func (a *App) levelCard(gtx C, snap engine.Snapshot, s config.Settings) D {
	st := &a.settings
	voice := s.GateMode != config.GatePTT
	var thr = &st.thr
	if !voice {
		thr = nil // push to talk has no sensitivity
	}
	line := "Push to talk is on, so the marker is not used."
	if voice {
		v := s.GateThresholdDB
		line = "Heard above " + dbText(v)
		if s.AutoSensitivity {
			line = "Heard above " + dbText(snap.ThresholdDB) + " · auto"
		}
	}
	txt, kind := "Hear yourself", btnSecondary
	if snap.MicTest {
		txt, kind = "Stop", btnDanger
	}
	kids := []layout.FlexChild{
		layout.Rigid(func(gtx C) D {
			return layout.Inset{Top: 4, Bottom: 4}.Layout(gtx, func(gtx C) D {
				return a.meter(gtx, snap.MicLevelDB, snap.MicPeakDB, thr, 18, snap.AudioRunning)
			})
		}),
		layout.Rigid(sp(6).Layout),
		layout.Rigid(func(gtx C) D { return a.label(gtx, line, 13, colText) }),
	}
	if !snap.AudioRunning {
		kids = append(kids, layout.Rigid(func(gtx C) D {
			return a.sub(gtx, "The bar is live in a room, or while you hear yourself.")
		}))
	}
	kids = append(kids, layout.Rigid(sp(10).Layout), layout.Rigid(func(gtx C) D {
		return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
			layout.Rigid(func(gtx C) D { return a.buttonIcon(gtx, &st.micTest, -1, txt, kind, 32, true) }),
			layout.Flexed(1, func(gtx C) D { return D{Size: gtx.Constraints.Min} }),
			layout.Rigid(func(gtx C) D {
				if !voice {
					return D{}
				}
				return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
					layout.Rigid(func(gtx C) D { return a.label(gtx, "Automatic", 13.5, colText, oneLine) }),
					layout.Rigid(spx(8).Layout),
					layout.Rigid(func(gtx C) D { return a.toggle(gtx, &st.auto) }),
				)
			}),
		)
	}))
	kids = append(kids, layout.Rigid(func(gtx C) D {
		if snap.MicTest && snap.Deafened {
			return layout.Inset{Top: 8}.Layout(gtx, func(gtx C) D {
				return a.sub(gtx, "You are deafened, so the test is silent. Undeafen to hear it.")
			})
		}
		if snap.MicTest {
			return layout.Inset{Top: 8}.Layout(gtx, func(gtx C) D {
				return a.sub(gtx, "You hear yourself as others do. Use headphones to avoid feedback.")
			})
		}
		return D{}
	}))
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx, kids...)
}

// speakersPage is Speakers: the output device and how loud everyone is.
func (a *App) speakersPage(d pageCtx) []pageItem {
	st := &a.settings
	return []pageItem{
		a.group("Device", setRow{keys: []string{"spk.device"}, w: a.stackedRow("Output device", func(gtx C) D {
			return a.deviceSelect(gtx, &st.out, d.s.OutputDevice, d.devOut, func(id string) {
				a.cfg.Update(func(c *config.Settings) { c.OutputDevice = id })
				a.applyCfg()
			})
		})}),
		a.group("Volume", setRow{keys: []string{"spk.volume"}, w: a.sliderRow("Everyone", &st.master, percent(st.master.Value*2))}),
	}
}

// screenPage is Screen share: how your own shares look. Who may share is a room
// rule, on the Hosting page.
func (a *App) screenPage(snap engine.Snapshot, s config.Settings) []pageItem {
	st := &a.settings
	var qb [len(shareQualities)]*widget.Clickable
	var ql [len(shareQualities)]string
	qsel := 0
	for i, q := range shareQualities {
		qb[i], ql[i] = &st.shareQual[i], q.label
		if q.value == s.ShareQuality {
			qsel = i
		}
	}
	return []pageItem{
		a.group("Quality", setRow{keys: []string{"scr.quality"}, w: a.segRow("Quality", "Auto follows your connection. Higher needs more upload.", qb[:], ql[:], qsel)}),
		a.group("In your share",
			setRow{keys: []string{"scr.cursor"}, w: a.toggleLine("Show cursor", "Others see your mouse pointer.", &st.shareCursor, true)},
			setRow{keys: []string{"scr.hide"}, w: a.toggleLine(hideAppTitle, hideAppDesc, &st.shareHide, true)},
			setRow{keys: []string{"scr.sound"}, w: a.toggleLine(shareSoundTitle, shareSoundDesc(snap, -1), &st.shareSound, snap.ShareCaps.AudioSupported)},
		),
	}
}

// musicPage is Music player: the settings of the music you play.
func (a *App) musicPage(s config.Settings) []pageItem {
	st := &a.settings
	var qb [len(musicQualities)]*widget.Clickable
	var ql [len(musicQualities)]string
	qsel := 1
	for i, q := range musicQualities {
		qb[i], ql[i] = &st.musicQual[i], q.label
		if q.value == s.MusicQuality {
			qsel = i
		}
	}
	return []pageItem{
		a.group("Playing",
			setRow{keys: []string{"mus.duck"}, w: a.toggleLine("Lower music while people talk", "It comes back when they stop.", &st.musicDuck, true)},
			setRow{keys: []string{"mus.quality"}, w: a.segRow("Music quality", musicQualityLine(s.MusicQuality), qb[:], ql[:], qsel)},
		),
	}
}

// shortcutsPage is Shortcuts: one row per action with its key and Change.
func (a *App) shortcutsPage(s config.Settings, capturing int) []pageItem {
	var rows []setRow
	keys := map[hotkey.Action]string{hotkey.ActionMute: "key.mute", hotkey.ActionDeafen: "key.deafen", hotkey.ActionShare: "key.share", hotkey.ActionPTT: "mic.ptt"}
	for _, sa := range a.shortcutActions(s) {
		sa := sa
		rows = append(rows, setRow{keys: []string{keys[sa.act]}, w: func(gtx C) D { return a.hotkeyRow(gtx, sa.act, sa.bind, capturing) }})
	}
	return []pageItem{
		a.groupNote("Keys", "If your game runs as administrator, run SquadVoice as administrator too.", []string{"key.admin"}, rows...),
	}
}

// hostingPage is Hosting: the network settings and, while you host, the rules
// of the room.
func (a *App) hostingPage(snap engine.Snapshot, s config.Settings) []pageItem {
	st := &a.settings
	relays := a.be.Relays()
	network := a.groupNote("Network", "Port and address apply the next time you host a room.", nil,
		setRow{keys: []string{"host.port"}, w: a.valueRow("UDP port", func(gtx C) D {
			if s.RandomPort {
				return a.label(gtx, strconvI(s.Port)+" (random)", 14, colSub, oneLine)
			}
			gtx.Constraints.Max.X = gtx.Dp(96)
			gtx.Constraints.Min.X = gtx.Constraints.Max.X
			return a.field(gtx, &st.port, "7788")
		})},
		setRow{keys: []string{"host.addr"}, w: func(gtx C) D {
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				layout.Rigid(func(gtx C) D { return a.titleLine(gtx, "Public address") }),
				layout.Rigid(func(gtx C) D { return a.sub(gtx, "Only if you forwarded a port yourself (ip:port).") }),
				layout.Rigid(sp(8).Layout),
				layout.Rigid(func(gtx C) D { return a.field(gtx, &st.pubAddr, "203.0.113.5:7788") }),
				layout.Rigid(func(gtx C) D {
					if v := strings.TrimSpace(st.pubAddr.Text()); v != "" && !validAddr(v) {
						return layout.Inset{Top: 6}.Layout(gtx, func(gtx C) D { return a.label(gtx, "Use the form 203.0.113.5:7788. Not saved yet.", 12.5, colBad) })
					}
					return D{}
				}),
			)
		}},
	)
	// The room rules come first while you host (the host panel's "Room
	// settings" opens this page for them); the places to host are below.
	tail := []pageItem{a.portGroup(snap, s), network, a.relaysGroup(relays), a.moveGroup(relays)}

	if msg := a.relaysDamagedText(); msg != "" {
		tail = append([]pageItem{plain(func(gtx C) D {
			return layout.Inset{Bottom: 10}.Layout(gtx, func(gtx C) D { return a.banner(gtx, icWarning, colWarn, msg) })
		})}, tail...)
	}
	h := snap.Host
	if h == nil {
		none := "Room rules appear here while you host a room."
		if a.severalRooms() {
			none = "Each room has its own rules. Enter a room to change them here."
		}
		return append(tail, a.group("Room rules", setRow{keys: nil, w: func(gtx C) D { return a.sub(gtx, none) }}))
	}
	var pb, mb [len(sharePolicies)]*widget.Clickable
	var pl [len(sharePolicies)]string
	psel, msel := 0, 0
	for i, p := range sharePolicies {
		pb[i], mb[i], pl[i] = &st.sharePolicy[i], &st.musicPolicy[i], p.label
		if p.value == h.SharePolicy {
			psel = i
		}
		if p.value == h.MusicPolicy {
			msel = i
		}
	}
	lb := make([]*widget.Clickable, len(config.ShareUploadLimits))
	ll := make([]string, len(config.ShareUploadLimits))
	lsel := 0
	for i, k := range config.ShareUploadLimits {
		lb[i], ll[i] = &st.shareLimit[i], limitLabel(k)
		if k == h.ShareUploadLimitKbps {
			lsel = i
		}
	}
	return append([]pageItem{a.groupNote("Room rules", a.rulesNote(), nil,
		setRow{keys: []string{"host.share"}, w: a.segRow("Who can share screen", "", pb[:], pl[:], psel)},
		setRow{keys: []string{"host.music"}, w: a.segRow("Who can play music", "You can stop anyone's music from the music strip.", mb[:], pl[:], msel)},
		setRow{keys: []string{"host.limit"}, w: a.segRow("Video upload limit (Mbit/s)", "The most your PC uploads for screen sharing. Auto follows your connection.", lb, ll, lsel)},
	)}, tail...)
}

// rulesNote says which room the rules belong to, when there is more than one.
func (a *App) rulesNote() string {
	if !a.severalRooms() {
		return ""
	}
	if v, ok := a.hereRoom(); ok {
		return "These are the rules of " + a.nameOf(v) + "."
	}
	return "These are the rules of your first room. Your other rooms have their own."
}

// dataPage is Data usage: the table of the session.
func (a *App) dataPage(snap engine.Snapshot) []pageItem {
	return []pageItem{a.group("This session", setRow{keys: []string{"data.usage"}, w: func(gtx C) D { return a.dataUsage(gtx, snap) }})}
}

// generalPage is General: the updater first (so it never moves), then how the
// window and the sounds behave.
func (a *App) generalPage(snap engine.Snapshot) []pageItem {
	st := &a.settings
	var items []pageItem
	if a.upd != nil {
		items = append(items, a.updatesGroup(snap)...)
	}
	return append(items, a.group("Behaviour",
		setRow{keys: []string{"gen.tray"}, w: a.toggleLine("Keep running in the tray when closed", "Closing the window keeps you in the room. Quit from the tray icon.", &st.tray, true)},
		setRow{keys: []string{"gen.sounds"}, w: a.toggleLine("Notification sounds", "Join, leave, mute and join-request sounds.", &st.sound, true)},
	))
}

// updatesGroup is the Updates group of General.
func (a *App) updatesGroup(snap engine.Snapshot) []pageItem {
	st := &a.settings
	off := a.upd.Status().State == update.StateDisabled
	return []pageItem{
		a.groupNote("Updates", "Only github.com is contacted, with an ordinary web request. Every update is checked against a signature built into this app before it is used.", nil,
			setRow{keys: []string{"gen.update"}, w: a.updatesCard(snap)},
			setRow{keys: []string{"gen.autoupdate"}, w: a.toggleLine("Check for updates automatically", "A few times a day. Nothing is installed without your OK.", &st.updAuto, !off)},
		),
	}
}
