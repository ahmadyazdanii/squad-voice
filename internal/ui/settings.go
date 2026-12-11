package ui

import (
	"context"
	"fmt"
	"math"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/widget"

	"squadvoice/internal/audio"
	"squadvoice/internal/codec"
	"squadvoice/internal/config"
	"squadvoice/internal/engine"
	"squadvoice/internal/hotkey"
)

type devSelect struct {
	head widget.Clickable
	open bool
	opts []widget.Clickable
}

type settingsState struct {
	open bool
	list layout.List
	back widget.Clickable

	in, out            devSelect
	inVol, master      widget.Float
	thr                widget.Float
	modeVoice          widget.Clickable
	modePTT            widget.Clickable
	qLow, qMed, qHigh  widget.Clickable
	auto               widget.Bool
	nsOff, nsStd, nsAI widget.Clickable
	agc, sound         widget.Bool
	tray               widget.Bool
	micTest            widget.Clickable
	port, pubAddr      widget.Editor

	rebind    [hotkey.NumActions]widget.Clickable
	capturing int       // hotkey.Action+1, 0 when idle
	capBlock  time.Time // ignore Change clicks until then, guarded by a.mu
	cancelCap context.CancelFunc
	togglesIn bool

	// Screen share section.
	shareOpen   bool
	shareHead   widget.Clickable
	shareQual   [len(shareQualities)]widget.Clickable
	shareCursor widget.Bool
	sharePolicy [len(sharePolicies)]widget.Clickable
	shareLimit  [8]widget.Clickable // one per config.ShareUploadLimits entry
}

func (a *App) openSettings() {
	a.settings.open = true
	go func() {
		in, err1 := a.devices(audio.FlowCapture)
		out, err2 := a.devices(audio.FlowRender)
		a.mu.Lock()
		a.devCap, a.devRen = in, out
		a.devErr = ""
		if err1 != nil {
			a.devErr = "Could not list microphones: " + err1.Error()
		} else if err2 != nil {
			a.devErr = "Could not list speakers: " + err2.Error()
		}
		a.mu.Unlock()
		a.invalidate()
	}()
}

func (a *App) closeSettings() {
	st := &a.settings
	st.open = false
	a.mu.Lock()
	if st.cancelCap != nil {
		st.cancelCap()
		st.cancelCap = nil
	}
	st.capturing = 0
	a.mu.Unlock()
	a.setMicTest(false)
	go func() { _ = a.cfg.Flush() }()
}

// startCapture begins listening for the next key press. Keyboard focus is
// dropped from the Change button first, so that a bound Space or Enter is not
// also delivered to the button as a click that would restart the capture.
func (a *App) startCapture(gtx C, act hotkey.Action) {
	st := &a.settings
	gtx.Execute(key.FocusCmd{Tag: nil})
	a.mu.Lock()
	if time.Now().Before(st.capBlock) {
		a.mu.Unlock()
		return
	}
	if st.cancelCap != nil {
		st.cancelCap()
	}
	ctx, cancel := context.WithCancel(context.Background())
	st.cancelCap, st.capturing = cancel, int(act)+1
	a.mu.Unlock()
	go func() {
		b, ok := hotkey.Capture(ctx, nil, 0)
		if ok {
			a.cfg.Update(func(s *config.Settings) {
				switch act {
				case hotkey.ActionPTT:
					s.Hotkeys.PTT = b
				case hotkey.ActionMute:
					s.Hotkeys.Mute = b
				case hotkey.ActionDeafen:
					s.Hotkeys.Deafen = b
				case hotkey.ActionShare:
					s.Hotkeys.Share = b
				}
			})
			a.applyCfg()
		}
		if ctx.Err() == nil {
			a.mu.Lock()
			if a.settings.capturing == int(act)+1 {
				a.settings.capturing = 0
				a.settings.capBlock = time.Now().Add(500 * time.Millisecond)
			}
			a.mu.Unlock()
		}
		a.invalidate()
	}()
}

func (a *App) layoutSettings(gtx C, snap engine.Snapshot, s config.Settings) D {
	st := &a.settings
	if st.back.Clicked(gtx) {
		a.closeSettings()
	}
	a.syncSettingsWidgets(gtx, snap, s)

	a.mu.Lock()
	devIn, devOut, devErr := a.devCap, a.devRen, a.devErr
	capturing := st.capturing
	a.mu.Unlock()

	var items []W
	items = append(items, func(gtx C) D {
		return layout.Inset{Top: 12, Bottom: 8}.Layout(gtx, func(gtx C) D {
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
				layout.Rigid(func(gtx C) D { return a.iconButton(gtx, &st.back, icBack, colText, 42) }),
				layout.Rigid(spx(6).Layout),
				layout.Rigid(func(gtx C) D { return a.h1(gtx, "Settings") }),
			)
		})
	})
	if snap.AudioError != "" {
		items = append(items, func(gtx C) D {
			return layout.Inset{Bottom: 10}.Layout(gtx, func(gtx C) D { return a.banner(gtx, icWarning, colBad, snap.AudioError) })
		})
	}
	if e := a.cfg.SaveError(); e != "" {
		items = append(items, func(gtx C) D {
			return layout.Inset{Bottom: 10}.Layout(gtx, func(gtx C) D { return a.banner(gtx, icError, colBad, "Settings could not be saved. "+e) })
		})
	}
	if devErr != "" {
		items = append(items, func(gtx C) D {
			return layout.Inset{Bottom: 10}.Layout(gtx, func(gtx C) D { return a.banner(gtx, icWarning, colWarn, devErr) })
		})
	}
	items = append(items,
		a.section("Audio devices", func(gtx C) D {
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				layout.Rigid(func(gtx C) D { return a.sub(gtx, "Microphone") }),
				layout.Rigid(sp(4).Layout),
				layout.Rigid(func(gtx C) D {
					return a.deviceSelect(gtx, &st.in, s.InputDevice, devIn, func(id string) {
						a.cfg.Update(func(c *config.Settings) { c.InputDevice = id })
						a.applyCfg()
					})
				}),
				layout.Rigid(sp(12).Layout),
				layout.Rigid(func(gtx C) D { return a.sub(gtx, "Speakers or headphones") }),
				layout.Rigid(sp(4).Layout),
				layout.Rigid(func(gtx C) D {
					return a.deviceSelect(gtx, &st.out, s.OutputDevice, devOut, func(id string) {
						a.cfg.Update(func(c *config.Settings) { c.OutputDevice = id })
						a.applyCfg()
					})
				}),
			)
		}),
		a.section("Volume", func(gtx C) D {
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				layout.Rigid(func(gtx C) D { return a.sliderRow(gtx, "Microphone", &st.inVol, percent(st.inVol.Value*2)) }),
				layout.Rigid(sp(8).Layout),
				layout.Rigid(func(gtx C) D { return a.sliderRow(gtx, "Everyone", &st.master, percent(st.master.Value*2)) }),
			)
		}),
		a.section("Sending your voice", func(gtx C) D {
			return a.gateSection(gtx, snap, s, capturing)
		}),
		a.section("Voice quality", func(gtx C) D { return a.qualitySection(gtx, snap, s) }),
		a.section("Microphone test", func(gtx C) D {
			txt, kind := "Start mic test", btnSecondary
			if snap.MicTest {
				txt, kind = "Stop mic test", btnDanger
			}
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				layout.Rigid(func(gtx C) D {
					return a.sub(gtx, "You hear your own voice as others will hear it, at the selected quality. Nobody else hears the test. Use headphones to avoid feedback.")
				}),
				layout.Rigid(sp(10).Layout),
				layout.Rigid(func(gtx C) D {
					gtx.Constraints.Min.X = gtx.Constraints.Max.X
					return a.button(gtx, &st.micTest, txt, kind, 42)
				}),
				layout.Rigid(func(gtx C) D {
					if !snap.Deafened {
						return D{}
					}
					return layout.Inset{Top: 8}.Layout(gtx, func(gtx C) D { return a.sub(gtx, "You are deafened, so the test is silent. Undeafen to hear it.") })
				}),
			)
		}),
		a.section("Shortcuts", func(gtx C) D {
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				layout.Rigid(func(gtx C) D { return a.hotkeyRow(gtx, hotkey.ActionMute, s.Hotkeys.Mute, capturing) }),
				layout.Rigid(sp(8).Layout),
				layout.Rigid(func(gtx C) D { return a.hotkeyRow(gtx, hotkey.ActionDeafen, s.Hotkeys.Deafen, capturing) }),
				layout.Rigid(sp(8).Layout),
				layout.Rigid(func(gtx C) D {
					return a.sub(gtx, "Shortcuts work while a game is in front. If your game runs as administrator, run SquadVoice as administrator too.")
				}),
			)
		}),
		a.shareSettings(snap, s, capturing),
		a.section("Sound processing", func(gtx C) D {
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				layout.Rigid(func(gtx C) D { return a.noiseSection(gtx, s) }),
				layout.Rigid(sp(10).Layout),
				layout.Rigid(a.toggleRow("Automatic gain", "Evens out how loud you are.", &st.agc)),
				layout.Rigid(sp(10).Layout),
				layout.Rigid(a.toggleRow("Notification sounds", "Join, leave, mute and join-request sounds.", &st.sound)),
			)
		}),
		a.section("Window", func(gtx C) D {
			return a.toggleRow("Keep running in the tray when closed", "Closing the window keeps you in the room. Quit from the tray icon.", &st.tray)(gtx)
		}),
		a.section("Hosting", func(gtx C) D {
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				layout.Rigid(func(gtx C) D { return a.sub(gtx, "UDP port (default 7788)") }),
				layout.Rigid(sp(4).Layout),
				layout.Rigid(func(gtx C) D { return a.field(gtx, &st.port, "7788") }),
				layout.Rigid(sp(12).Layout),
				layout.Rigid(func(gtx C) D { return a.sub(gtx, "Public address, only if you forwarded a port yourself (ip:port)") }),
				layout.Rigid(sp(4).Layout),
				layout.Rigid(func(gtx C) D { return a.field(gtx, &st.pubAddr, "203.0.113.5:7788") }),
				layout.Rigid(func(gtx C) D {
					if v := strings.TrimSpace(st.pubAddr.Text()); v != "" && !validAddr(v) {
						return layout.Inset{Top: 6}.Layout(gtx, func(gtx C) D { return a.label(gtx, "Use the form 203.0.113.5:7788. Not saved yet.", 12.5, colBad) })
					}
					return D{}
				}),
				layout.Rigid(sp(8).Layout),
				layout.Rigid(func(gtx C) D { return a.sub(gtx, "Port and address apply the next time you host a room.") }),
			)
		}),
	)
	items = append(items, func(gtx C) D {
		return layout.Inset{Top: 4, Bottom: 20}.Layout(gtx, func(gtx C) D {
			return a.label(gtx, "SquadVoice "+a.version, 12, colDim, center)
		})
	})
	return a.scroll(gtx, &st.list, items)
}

func percent(v float32) string { return strconv.Itoa(int(math.Round(float64(v)*100))) + "%" }

func validAddr(v string) bool {
	_, err := netip.ParseAddrPort(v)
	return err == nil
}

// syncSettingsWidgets applies widget input to the config and refreshes the
// widgets from it.
func (a *App) syncSettingsWidgets(gtx C, snap engine.Snapshot, s config.Settings) {
	st := &a.settings
	apply := func(f func(*config.Settings)) {
		a.cfg.Update(f)
		a.applyCfg()
	}
	if !st.togglesIn {
		st.togglesIn = true
		st.agc.Value, st.sound.Value = s.AutoGain, s.Sounds
		st.tray.Value = s.KeepInTray
		st.shareCursor.Value = s.ShareCursor
	}
	if st.shareHead.Clicked(gtx) {
		st.shareOpen = !st.shareOpen
	}
	for i := range st.shareQual {
		if st.shareQual[i].Clicked(gtx) {
			q := shareQualities[i].value
			a.cfg.Update(func(c *config.Settings) { c.ShareQuality = q })
		}
	}
	if st.shareCursor.Update(gtx) {
		v := st.shareCursor.Value
		a.cfg.Update(func(c *config.Settings) { c.ShareCursor = v })
	} else {
		st.shareCursor.Value = s.ShareCursor
	}
	for i := range st.sharePolicy {
		if st.sharePolicy[i].Clicked(gtx) && snap.Host != nil {
			a.be.SetSharePolicy(sharePolicies[i].value)
		}
	}
	for i := range config.ShareUploadLimits {
		if st.shareLimit[i].Clicked(gtx) && snap.Host != nil {
			a.be.SetShareUploadLimit(config.ShareUploadLimits[i])
		}
	}
	if st.auto.Update(gtx) {
		apply(autoSensitivityChange(st.auto.Value, snap.ThresholdDB))
	} else {
		st.auto.Value = s.AutoSensitivity
	}
	for _, o := range noiseOptions {
		if a.noiseButton(o.mode).Clicked(gtx) {
			mode := o.mode
			apply(func(c *config.Settings) { c.NoiseMode = mode })
		}
	}
	if st.agc.Update(gtx) {
		apply(func(c *config.Settings) { c.AutoGain = st.agc.Value })
	}
	if st.sound.Update(gtx) {
		apply(func(c *config.Settings) { c.Sounds = st.sound.Value })
	}
	if st.tray.Update(gtx) {
		apply(func(c *config.Settings) { c.KeepInTray = st.tray.Value })
	}
	if st.inVol.Update(gtx) {
		v := snap01(float64(st.inVol.Value)*2, 1) // snap to 100%
		st.inVol.Value = float32(v / 2)
		apply(func(c *config.Settings) { c.InputVolume = v })
	}
	if st.master.Update(gtx) {
		v := snap01(float64(st.master.Value)*2, 1)
		st.master.Value = float32(v / 2)
		apply(func(c *config.Settings) { c.MasterVolume = v })
	}
	if st.thr.Update(gtx) {
		db := math.Round(-80 + 80*float64(st.thr.Value))
		db = math.Min(-10, db)
		st.thr.Value = float32((db + 80) / 80)
		// Dragging the marker takes over from the automatic threshold.
		apply(manualThreshold(db))
		st.auto.Value = false
	} else if !st.thr.Dragging() {
		v := s.GateThresholdDB
		if s.AutoSensitivity {
			v = snap.ThresholdDB // read-only: it follows the noise floor
		}
		st.thr.Value = float32((math.Min(-10, math.Max(-80, v)) + 80) / 80)
	}
	if !st.inVol.Dragging() {
		st.inVol.Value = float32(s.InputVolume / 2)
	}
	if !st.master.Dragging() {
		st.master.Value = float32(s.MasterVolume / 2)
	}
	if st.modeVoice.Clicked(gtx) {
		apply(func(c *config.Settings) { c.GateMode = config.GateVoice })
	}
	if st.modePTT.Clicked(gtx) {
		apply(func(c *config.Settings) { c.GateMode = config.GatePTT })
	}
	for _, q := range []struct {
		b *widget.Clickable
		v string
	}{{&st.qLow, config.QualityLow}, {&st.qMed, config.QualityMedium}, {&st.qHigh, config.QualityHigh}} {
		if q.b.Clicked(gtx) {
			apply(func(c *config.Settings) { c.VoiceQuality = q.v })
		}
	}
	if st.micTest.Clicked(gtx) {
		a.setMicTest(!a.be.Snapshot().MicTest)
	}
	for act := range st.rebind {
		if st.rebind[act].Clicked(gtx) {
			a.startCapture(gtx, hotkey.Action(act))
		}
	}
	for {
		ev, ok := st.port.Update(gtx)
		if !ok {
			break
		}
		if _, ch := ev.(widget.ChangeEvent); ch {
			if p, err := strconv.Atoi(st.port.Text()); err == nil && p >= 1024 && p <= 65535 {
				apply(func(c *config.Settings) { c.Port = p })
			}
		}
	}
	for {
		ev, ok := st.pubAddr.Update(gtx)
		if !ok {
			break
		}
		if _, ch := ev.(widget.ChangeEvent); ch {
			v := strings.TrimSpace(st.pubAddr.Text())
			if v == "" || validAddr(v) {
				apply(func(c *config.Settings) { c.PublicAddr = v })
			}
		}
	}
}

// snap01 snaps v to target when it is within 4%.
func snap01(v, target float64) float64 {
	if math.Abs(v-target) < 0.04 {
		return target
	}
	return math.Round(v*100) / 100
}

func (a *App) sliderRow(gtx C, label string, f *widget.Float, val string) D {
	return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
		layout.Rigid(func(gtx C) D {
			gtx.Constraints.Min.X = gtx.Dp(86)
			return a.label(gtx, label, 13.5, colText, oneLine)
		}),
		layout.Flexed(1, func(gtx C) D { return a.slider(gtx, f, colAccent) }),
		layout.Rigid(spx(10).Layout),
		layout.Rigid(func(gtx C) D {
			gtx.Constraints.Min.X = gtx.Dp(44)
			return a.label(gtx, val, 13, colSub, oneLine)
		}),
	)
}

func (a *App) toggleRow(title, desc string, b *widget.Bool) W {
	return func(gtx C) D {
		return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
			layout.Flexed(1, func(gtx C) D {
				return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
					layout.Rigid(func(gtx C) D { return a.label(gtx, title, 14, colText) }),
					layout.Rigid(func(gtx C) D { return a.sub(gtx, desc) }),
				)
			}),
			layout.Rigid(spx(10).Layout),
			layout.Rigid(func(gtx C) D { return a.toggle(gtx, b) }),
		)
	}
}

func (a *App) gateSection(gtx C, snap engine.Snapshot, s config.Settings, capturing int) D {
	st := &a.settings
	voice := s.GateMode != config.GatePTT
	k1, k2 := btnSecondary, btnSecondary
	if voice {
		k1 = btnPrimary
	} else {
		k2 = btnPrimary
	}
	kids := []layout.FlexChild{
		layout.Rigid(func(gtx C) D {
			return layout.Flex{}.Layout(gtx,
				layout.Flexed(1, func(gtx C) D {
					gtx.Constraints.Min.X = gtx.Constraints.Max.X
					return a.button(gtx, &st.modeVoice, "Voice activation", k1, 40)
				}),
				layout.Rigid(spx(8).Layout),
				layout.Flexed(1, func(gtx C) D {
					gtx.Constraints.Min.X = gtx.Constraints.Max.X
					return a.button(gtx, &st.modePTT, "Push to talk", k2, 40)
				}),
			)
		}),
		layout.Rigid(sp(12).Layout),
	}
	if voice {
		thr := s.GateThresholdDB
		desc := "Sensitivity: you are heard above %.0f dB. Drag the marker to the right of your background noise."
		if s.AutoSensitivity {
			thr = snap.ThresholdDB
			desc = "Sensitivity is automatic: you are heard above %.0f dB, set from your background noise. Drag the marker to set it yourself."
		}
		kids = append(kids,
			layout.Rigid(a.toggleRow("Automatic sensitivity", "Follows your background noise, such as a fan, so only your voice is sent.", &st.auto)),
			layout.Rigid(sp(10).Layout),
			layout.Rigid(func(gtx C) D {
				return a.sub(gtx, fmt.Sprintf(desc, thr))
			}),
			layout.Rigid(sp(10).Layout),
			layout.Rigid(func(gtx C) D {
				return layout.Inset{Top: 4, Bottom: 4}.Layout(gtx, func(gtx C) D {
					return a.meter(gtx, snap.MicLevelDB, snap.MicPeakDB, &st.thr, 22, snap.AudioRunning)
				})
			}),
			layout.Rigid(func(gtx C) D {
				if snap.AudioRunning {
					return D{}
				}
				return layout.Inset{Top: 6}.Layout(gtx, func(gtx C) D {
					return a.sub(gtx, "The level bar is live in a room, or while the mic test runs.")
				})
			}),
		)
	} else {
		kids = append(kids, layout.Rigid(func(gtx C) D { return a.hotkeyRow(gtx, hotkey.ActionPTT, s.Hotkeys.PTT, capturing) }))
	}
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx, kids...)
}

func (a *App) hotkeyRow(gtx C, act hotkey.Action, b hotkey.Binding, capturing int) D {
	st := &a.settings
	txt := b.String()
	col := colText
	if capturing == int(act)+1 {
		txt, col = "Press a key… (Esc cancels)", colAccent
	}
	return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
		layout.Flexed(1, func(gtx C) D {
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				layout.Rigid(func(gtx C) D { return a.label(gtx, act.String(), 14, colText) }),
				layout.Rigid(func(gtx C) D { return a.label(gtx, txt, 13, col, bold, oneLine) }),
			)
		}),
		layout.Rigid(func(gtx C) D { return a.button(gtx, &st.rebind[act], "Change", btnSecondary, 36) }),
	)
}

func (a *App) deviceSelect(gtx C, d *devSelect, cur string, devs []audio.DeviceInfo, pick func(id string)) D {
	if len(d.opts) < len(devs)+1 {
		d.opts = append(d.opts, make([]widget.Clickable, len(devs)+1-len(d.opts))...)
	}
	if d.head.Clicked(gtx) {
		d.open = !d.open
	}
	curName := "System default"
	if cur != "" {
		curName = "Unavailable device"
		for _, v := range devs {
			if v.ID == cur {
				curName = v.Name
			}
		}
	}
	rows := []audio.DeviceInfo{{ID: "", Name: "System default"}}
	rows = append(rows, devs...)
	for i := range rows {
		if d.opts[i].Clicked(gtx) {
			pick(rows[i].ID)
			d.open = false
		}
	}
	kids := []layout.FlexChild{layout.Rigid(func(gtx C) D {
		return d.head.Layout(gtx, func(gtx C) D {
			return outlined(gtx, colPanel2, colLine, 10, 0, func(gtx C) D {
				return layout.Inset{Left: 12, Right: 8, Top: 8, Bottom: 8}.Layout(gtx, func(gtx C) D {
					return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
						layout.Flexed(1, func(gtx C) D { return a.label(gtx, curName, 14, colText, oneLine) }),
						layout.Rigid(func(gtx C) D {
							ic := icExpandMore
							if d.open {
								ic = icExpandLess
							}
							return a.icon(gtx, ic, 22, colSub)
						}),
					)
				})
			})
		})
	})}
	if d.open {
		for i, v := range rows {
			i, v := i, v
			kids = append(kids, layout.Rigid(func(gtx C) D {
				return d.opts[i].Layout(gtx, func(gtx C) D {
					gtx.Constraints.Min.X = gtx.Constraints.Max.X
					col := colText
					if v.ID == cur {
						col = colAccent
					}
					name := v.Name
					if v.IsDefault {
						name += " (default)"
					}
					return layout.Inset{Left: 12, Right: 8, Top: 9, Bottom: 9}.Layout(gtx, func(gtx C) D {
						return a.label(gtx, name, 13.5, col, oneLine)
					})
				})
			}))
		}
	}
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx, kids...)
}

// qualityOption is one of the voice quality choices.
type qualityOption struct {
	name, tag string
	value     string
	q         codec.Quality
}

var qualityOptions = [...]qualityOption{
	{"Low", "uses the least data", config.QualityLow, codec.QualityLow},
	{"Medium", "recommended", config.QualityMedium, codec.QualityMedium},
	{"High", "best sound", config.QualityHigh, codec.QualityHigh},
}

// qualityLine describes an option for the selected line, with the real wire
// rate of the stream.
func qualityLine(o qualityOption) string {
	return fmt.Sprintf("%s: %s, about %.0f kbit/s while you talk", o.name, o.tag, engine.VoiceWireKbps(o.q))
}

func (a *App) qualitySection(gtx C, snap engine.Snapshot, s config.Settings) D {
	st := &a.settings
	cur := codec.ParseQuality(s.VoiceQuality)
	btns := [...]*widget.Clickable{&st.qLow, &st.qMed, &st.qHigh}
	row := make([]layout.FlexChild, 0, 5)
	var sel qualityOption
	for i, o := range qualityOptions {
		i, o := i, o
		kind := btnSecondary
		if o.q == cur {
			kind, sel = btnPrimary, o
		}
		if i > 0 {
			row = append(row, layout.Rigid(spx(8).Layout))
		}
		row = append(row, layout.Flexed(1, func(gtx C) D {
			gtx.Constraints.Min.X = gtx.Constraints.Max.X
			return a.button(gtx, btns[i], o.name, kind, 40)
		}))
	}
	kids := []layout.FlexChild{
		layout.Rigid(func(gtx C) D { return layout.Flex{}.Layout(gtx, row...) }),
		layout.Rigid(sp(10).Layout),
		layout.Rigid(func(gtx C) D { return a.label(gtx, qualityLine(sel), 13.5, colText) }),
		layout.Rigid(sp(6).Layout),
		layout.Rigid(func(gtx C) D {
			return a.sub(gtx, "This sets what you send. What you receive depends on the others. If you host, you also send everyone's voice to everyone else.")
		}),
	}
	if snap.Phase == engine.PhaseConnected || snap.Phase == engine.PhaseReconnecting {
		kids = append(kids, layout.Rigid(sp(10).Layout), layout.Rigid(func(gtx C) D {
			return a.label(gtx, dataLine(snap.Data), 13, colSub)
		}))
		if l := shareDataLine(snap.Data); l != "" {
			kids = append(kids, layout.Rigid(sp(4).Layout), layout.Rigid(func(gtx C) D { return a.label(gtx, l, 13, colSub) }))
		}
	}
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx, kids...)
}

// dataLine is the network use shown under the quality choice.
func dataLine(d engine.DataView) string {
	return fmt.Sprintf("Now: up %.0f kbit/s, down %.0f kbit/s. This session: %s.", d.UpKbps, d.DownKbps, formatBytes(d.UpBytes+d.DownBytes))
}

// shareDataLine is the screen share part of the data meter ("" when no video
// was sent or received).
func shareDataLine(d engine.DataView) string {
	if d.VideoUpBytes == 0 && d.VideoDownBytes == 0 {
		return ""
	}
	return fmt.Sprintf("Screen share this session: sent %s, received %s.", formatBytes(d.VideoUpBytes), formatBytes(d.VideoDownBytes))
}

// formatBytes shows a byte count in decimal megabytes, as network use is
// usually quoted.
func formatBytes(n uint64) string {
	switch {
	case n < 50_000:
		return "less than 0.1 MB"
	case n < 1_000_000_000:
		return fmt.Sprintf("%.1f MB", float64(n)/1e6)
	}
	return fmt.Sprintf("%.2f GB", float64(n)/1e9)
}

// autoSensitivityChange is the settings change for the "Automatic sensitivity"
// switch. Turning it off keeps the threshold that was in effect, so the sound
// does not jump.
func autoSensitivityChange(on bool, liveDB float64) func(*config.Settings) {
	return func(c *config.Settings) {
		c.AutoSensitivity = on
		if !on {
			c.GateThresholdDB = math.Min(-10, math.Max(-80, math.Round(liveDB)))
		}
	}
}

// manualThreshold is the settings change for dragging the marker: the dragged
// value becomes the manual threshold and the automatic mode ends.
func manualThreshold(db float64) func(*config.Settings) {
	return func(c *config.Settings) { c.GateThresholdDB, c.AutoSensitivity = db, false }
}

type noiseOption struct {
	mode config.NoiseMode
	name string
	line string
}

var noiseOptions = [...]noiseOption{
	{config.NoiseOff, "Off", "Your microphone as it is."},
	{config.NoiseStandard, "Standard", "Reduces steady noise such as a fan."},
	{config.NoiseAI, "AI", "Also removes keyboard and other sudden noise. Recommended."},
}

func (a *App) noiseButton(m config.NoiseMode) *widget.Clickable {
	switch m {
	case config.NoiseOff:
		return &a.settings.nsOff
	case config.NoiseStandard:
		return &a.settings.nsStd
	}
	return &a.settings.nsAI
}

// noiseSection is the Off / Standard / AI choice with a line for the selected one.
func (a *App) noiseSection(gtx C, s config.Settings) D {
	row := make([]layout.FlexChild, 0, 5)
	line := ""
	for i, o := range noiseOptions {
		o := o
		kind := btnSecondary
		if o.mode == s.NoiseMode {
			kind, line = btnPrimary, o.line
		}
		if i > 0 {
			row = append(row, layout.Rigid(spx(8).Layout))
		}
		row = append(row, layout.Flexed(1, func(gtx C) D {
			gtx.Constraints.Min.X = gtx.Constraints.Max.X
			return a.button(gtx, a.noiseButton(o.mode), o.name, kind, 40)
		}))
	}
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(func(gtx C) D { return a.label(gtx, "Noise suppression", 14, colText) }),
		layout.Rigid(sp(8).Layout),
		layout.Rigid(func(gtx C) D { return layout.Flex{}.Layout(gtx, row...) }),
		layout.Rigid(sp(8).Layout),
		layout.Rigid(func(gtx C) D { return a.sub(gtx, line) }),
	)
}

var sharePolicies = [...]struct {
	label string
	value config.SharePolicy
}{{"Everyone", config.PolicyEveryone}, {"Only me", config.PolicyHost}, {"Nobody", config.PolicyNobody}}

// limitLabel names an upload limit choice in Mbit/s.
func limitLabel(kbps int) string {
	if kbps == 0 {
		return "Auto"
	}
	return strconvI(kbps / 1000)
}

// shareSettings is the collapsed "Screen share" section.
func (a *App) shareSettings(snap engine.Snapshot, s config.Settings, capturing int) W {
	st := &a.settings
	return func(gtx C) D {
		return layout.Inset{Bottom: 10}.Layout(gtx, func(gtx C) D {
			return panel(gtx, colPanel, 12, 14, func(gtx C) D {
				head := func(gtx C) D {
					return st.shareHead.Layout(gtx, func(gtx C) D {
						pointer.CursorPointer.Add(gtx.Ops)
						ic := icExpandMore
						if st.shareOpen {
							ic = icExpandLess
						}
						return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
							layout.Flexed(1, func(gtx C) D { return a.label(gtx, "Screen share", 15, colText, bold) }),
							layout.Rigid(func(gtx C) D { return a.icon(gtx, ic, 22, colSub) }),
						)
					})
				}
				if !st.shareOpen {
					return head(gtx)
				}
				return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
					layout.Rigid(head),
					layout.Rigid(sp(10).Layout),
					layout.Rigid(func(gtx C) D { return a.shareSettingsBody(gtx, snap, s, capturing) }),
				)
			})
		})
	}
}

func (a *App) shareSettingsBody(gtx C, snap engine.Snapshot, s config.Settings, capturing int) D {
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
	kids := []layout.FlexChild{
		layout.Rigid(func(gtx C) D { return a.label(gtx, "Quality", 14, colText) }),
		layout.Rigid(sp(6).Layout),
		layout.Rigid(func(gtx C) D { return a.segmented(gtx, qb[:], ql[:], qsel, 38) }),
		layout.Rigid(sp(6).Layout),
		layout.Rigid(func(gtx C) D {
			return a.sub(gtx, "Auto follows your connection and the window size. Higher qualities need more upload.")
		}),
		layout.Rigid(sp(12).Layout),
		layout.Rigid(a.toggleRow("Show cursor", "Others see your mouse pointer in the share.", &st.shareCursor)),
		layout.Rigid(sp(12).Layout),
		layout.Rigid(func(gtx C) D { return a.hotkeyRow(gtx, hotkey.ActionShare, s.Hotkeys.Share, capturing) }),
	}
	if h := snap.Host; h != nil {
		var pb [len(sharePolicies)]*widget.Clickable
		var pl [len(sharePolicies)]string
		psel := 0
		for i, p := range sharePolicies {
			pb[i], pl[i] = &st.sharePolicy[i], p.label
			if p.value == h.SharePolicy {
				psel = i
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
		kids = append(kids,
			layout.Rigid(sp(16).Layout),
			layout.Rigid(func(gtx C) D { return a.label(gtx, "Who can share", 14, colText) }),
			layout.Rigid(sp(6).Layout),
			layout.Rigid(func(gtx C) D { return a.segmented(gtx, pb[:], pl[:], psel, 38) }),
			layout.Rigid(sp(12).Layout),
			layout.Rigid(func(gtx C) D { return a.label(gtx, "Upload limit for video (Mbit/s)", 14, colText) }),
			layout.Rigid(sp(6).Layout),
			layout.Rigid(func(gtx C) D { return a.segmented(gtx, lb, ll, lsel, 38) }),
			layout.Rigid(sp(6).Layout),
			layout.Rigid(func(gtx C) D {
				return a.sub(gtx, "What your PC sends to the room for screen sharing. Auto keeps room for voice.")
			}),
		)
	}
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx, kids...)
}
