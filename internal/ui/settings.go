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

// The settings screen opens on a home list of pages (settings_home.go). A page
// is a few groups of rows (settings_pages.go); the search field of the home
// list finds a single setting (settings_search.go).

type settingsState struct {
	open  bool
	lists [numSettingsPages]layout.List
	back  widget.Clickable

	// page is the page shown. Settings always opens on the home list.
	page    settingsPage
	homeBtn [numSettingsPages]widget.Clickable

	// The search field of the home list, the button that clears it and one
	// button per possible result.
	search      widget.Editor
	clearSearch widget.Clickable
	hit         []widget.Clickable

	// hlKey is the row a search result opened, tinted since hlStart;
	// scrollKey asks the page to scroll that row into view.
	hlKey, scrollKey string
	hlStart          time.Time

	in, out             devSelect
	inVol, master       widget.Float
	thr                 widget.Float
	modeVoice           widget.Clickable
	modePTT             widget.Clickable
	qLow, qMed, qHigh   widget.Clickable
	auto                widget.Bool
	nsOff, nsStd, nsAI  widget.Clickable
	ecAuto, ecOn, ecOff widget.Clickable
	agc, sound          widget.Bool
	tray                widget.Bool
	updAuto             widget.Bool
	micTest             widget.Clickable
	port, pubAddr       widget.Editor

	rebind    [hotkey.NumActions]widget.Clickable
	capturing int       // hotkey.Action+1, 0 when idle
	capBlock  time.Time // ignore Change clicks until then, guarded by a.mu
	cancelCap context.CancelFunc
	togglesIn bool

	// Screen share page.
	shareQual   [len(shareQualities)]widget.Clickable
	shareCursor widget.Bool
	shareHide   widget.Bool
	shareSound  widget.Bool

	// Music player page.
	musicDuck widget.Bool
	musicQual [len(musicQualities)]widget.Clickable

	// Hosting page: the room rules.
	sharePolicy [len(sharePolicies)]widget.Clickable
	shareLimit  [8]widget.Clickable // one per config.ShareUploadLimits entry
	musicPolicy [len(sharePolicies)]widget.Clickable
}

// openSettings opens the home list.
func (a *App) openSettings() { a.openSettingsAt(pageHome) }

// openSettingsAt opens settings on page p (the host panel opens Hosting).
func (a *App) openSettingsAt(p settingsPage) {
	a.settings.open = true
	a.setPage(p)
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

// setPage shows page p from its top. Leaving Microphone ends the microphone
// test, and a shortcut being captured is given up.
func (a *App) setPage(p settingsPage) {
	st := &a.settings
	if st.page == pageMic && p != pageMic && a.be.Snapshot().MicTest {
		a.setMicTest(false)
	}
	a.cancelCapture()
	st.page = p
	st.hlKey, st.scrollKey = "", ""
	st.lists[p].ScrollTo(0)
	if p == pageProfile { // the field starts from the stored name
		a.home.name.SetText(a.cfg.Get().Name)
		a.home.name.SetCaret(a.home.name.Len(), a.home.name.Len())
	}
}

// cancelCapture stops listening for a shortcut.
func (a *App) cancelCapture() {
	st := &a.settings
	a.mu.Lock()
	if st.cancelCap != nil {
		st.cancelCap()
		st.cancelCap = nil
	}
	st.capturing = 0
	a.mu.Unlock()
}

func (a *App) closeSettings() {
	st := &a.settings
	st.open = false
	st.page = pageHome
	st.hlKey, st.scrollKey = "", ""
	st.search.SetText("")
	a.setErr("")
	a.cancelCapture()
	a.setMicTest(false)
	go func() { _ = a.cfg.Flush() }()
}

// settingsBack is the back arrow and Esc: a page returns to the home list, the
// home list closes settings.
func (a *App) settingsBack() {
	if a.settings.page != pageHome {
		a.setPage(pageHome)
		return
	}
	a.closeSettings()
}

// openResult opens the page of a search result and points at its row.
func (a *App) openResult(e settingEntry) {
	st := &a.settings
	a.setPage(e.page)
	st.hlKey, st.scrollKey, st.hlStart = e.key, e.key, time.Now()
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
		a.settingsBack()
	}
	for p := range st.homeBtn {
		if st.homeBtn[p].Clicked(gtx) {
			a.setPage(settingsPage(p))
		}
	}
	if st.clearSearch.Clicked(gtx) {
		st.search.SetText("")
	}
	if len(st.hit) < len(settingsIndex) {
		st.hit = make([]widget.Clickable, len(settingsIndex))
	}
	results := searchSettings(st.search.Text())
	for {
		ev, ok := st.search.Update(gtx)
		if !ok {
			break
		}
		if _, sub := ev.(widget.SubmitEvent); sub && len(results) > 0 {
			a.openResult(results[0])
			results = nil
		}
	}
	for i := range results {
		if st.hit[i].Clicked(gtx) {
			a.openResult(results[i])
			break
		}
	}
	a.settingsKeys(gtx)
	a.syncSettingsWidgets(gtx, snap, s)

	a.mu.Lock()
	d := pageCtx{snap: snap, s: s, devIn: a.devCap, devOut: a.devRen, capturing: st.capturing}
	devErr := a.devErr
	a.mu.Unlock()

	var items []pageItem
	banner := func(w W) {
		items = append(items, plain(func(gtx C) D { return layout.Inset{Bottom: 10}.Layout(gtx, w) }))
	}
	if snap.AudioError != "" {
		banner(func(gtx C) D { return a.banner(gtx, icWarning, colBad, snap.AudioError) })
	}
	if e := a.cfg.SaveError(); e != "" {
		banner(func(gtx C) D { return a.banner(gtx, icError, colBad, "Settings could not be saved. "+e) })
	}
	if e := a.getErr(); e != "" && st.page == pageHosting {
		banner(func(gtx C) D { return a.banner(gtx, icError, colBad, e) })
	}
	if devErr != "" && (st.page == pageMic || st.page == pageSpeakers) {
		banner(func(gtx C) D { return a.banner(gtx, icWarning, colWarn, devErr) })
	}
	home := st.page == pageHome
	switch {
	case home && strings.TrimSpace(st.search.Text()) != "":
		items = append(items, a.searchResults(results)...)
	case home:
		items = append(items, a.homeItems(snap, s, d.devIn, d.devOut)...)
	default:
		items = append(items, a.pageItems(st.page, d)...)
	}
	items = append(items, plain(func(gtx C) D { return layout.Spacer{Height: 12}.Layout(gtx) }))

	if !home {
		items = append([]pageItem{plain(sp(6).Layout)}, items...)
	}
	list := &st.lists[st.page]
	list.Axis = layout.Vertical
	if k := st.scrollKey; k != "" {
		st.scrollKey = ""
		for i, it := range items {
			for _, ik := range it.keys {
				if ik == k {
					list.ScrollTo(i)
				}
			}
		}
	}
	ws := make([]W, len(items))
	for i, it := range items {
		ws[i] = it.w
	}
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(func(gtx C) D {
			return layout.Inset{Left: pagePad, Right: pagePad, Top: 12, Bottom: 6}.Layout(gtx, func(gtx C) D {
				return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
					layout.Rigid(func(gtx C) D { return a.iconButton(gtx, &st.back, icBack, colText, 42) }),
					layout.Rigid(spx(6).Layout),
					layout.Rigid(func(gtx C) D { return a.h1(gtx, settingsPageInfo[st.page].name) }),
				)
			})
		}),
		layout.Rigid(func(gtx C) D {
			if !home {
				return D{}
			}
			return layout.Inset{Left: pagePad, Right: pagePad, Top: 4, Bottom: 14}.Layout(gtx, a.searchField)
		}),
		layout.Flexed(1, func(gtx C) D { return a.scroll(gtx, list, ws) }),
		layout.Rigid(func(gtx C) D {
			if !home {
				return D{}
			}
			return layout.Inset{Top: 6, Bottom: 12, Left: pagePad, Right: pagePad}.Layout(gtx, func(gtx C) D {
				gtx.Constraints.Min.X = gtx.Constraints.Max.X
				return a.label(gtx, a.footerText(), 12, colDim, center, oneLine)
			})
		}),
	)
}

// settingsKeys handles Esc: it clears the search field first, then goes back
// (a page to the home list, the home list closes settings). It is ignored while
// a shortcut is being captured, and for a moment after, so that the key that
// ended the capture does nothing else.
func (a *App) settingsKeys(gtx C) {
	st := &a.settings
	for {
		ev, ok := gtx.Event(key.Filter{Name: key.NameEscape})
		if !ok {
			return
		}
		e, ok := ev.(key.Event)
		if !ok || e.State != key.Press {
			continue
		}
		a.mu.Lock()
		busy := st.capturing != 0 || time.Now().Before(st.capBlock)
		a.mu.Unlock()
		if busy {
			continue
		}
		if st.page == pageHome && st.search.Len() > 0 {
			st.search.SetText("")
			continue
		}
		a.settingsBack()
		if !st.open {
			return
		}
	}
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
	if st.page == pageProfile && a.nameInput(gtx) {
		gtx.Execute(key.FocusCmd{}) // Enter leaves the field
	}
	apply := func(f func(*config.Settings)) {
		a.cfg.Update(f)
		a.applyCfg()
	}
	if !st.togglesIn {
		st.togglesIn = true
		st.agc.Value, st.sound.Value = s.AutoGain, s.Sounds
		st.tray.Value = s.KeepInTray
		st.updAuto.Value = s.AutoUpdate
		st.shareCursor.Value = s.ShareCursor
		st.shareHide.Value = s.ShareHideApp
		st.shareSound.Value = s.ShareAudio
		st.musicDuck.Value = s.MusicDucking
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
	if st.shareHide.Update(gtx) {
		v := st.shareHide.Value
		a.cfg.Update(func(c *config.Settings) { c.ShareHideApp = v })
		a.syncCapture(snap.MyShare.Active, snap.MyShare.Kind) // applies live during a share
	} else {
		st.shareHide.Value = s.ShareHideApp
	}
	if snap.ShareCaps.AudioSupported && st.shareSound.Update(gtx) {
		v := st.shareSound.Value
		a.cfg.Update(func(c *config.Settings) { c.ShareAudio = v })
	} else {
		st.shareSound.Value = s.ShareAudio && snap.ShareCaps.AudioSupported
	}
	for i := range st.sharePolicy {
		if st.sharePolicy[i].Clicked(gtx) && snap.Host != nil {
			a.be.SetSharePolicy(sharePolicies[i].value)
		}
	}
	if st.musicDuck.Update(gtx) {
		a.be.SetMusicDucking(st.musicDuck.Value)
	} else {
		st.musicDuck.Value = s.MusicDucking
	}
	for i := range st.musicQual {
		if st.musicQual[i].Clicked(gtx) {
			a.be.SetMusicQuality(musicQualities[i].value)
		}
	}
	for i := range st.musicPolicy {
		if st.musicPolicy[i].Clicked(gtx) && snap.Host != nil {
			a.be.SetMusicPolicy(sharePolicies[i].value)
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
	for _, o := range echoOptions {
		if a.echoButton(o.mode).Clicked(gtx) {
			mode := o.mode
			apply(func(c *config.Settings) { c.EchoMode = mode })
		}
	}
	if st.agc.Update(gtx) {
		apply(func(c *config.Settings) { c.AutoGain = st.agc.Value })
	}
	if st.sound.Update(gtx) {
		apply(func(c *config.Settings) { c.Sounds = st.sound.Value })
	}
	if st.updAuto.Update(gtx) {
		on := st.updAuto.Value
		a.cfg.Update(func(c *config.Settings) { c.AutoUpdate = on })
		if a.upd != nil {
			a.upd.SetAuto(on)
		}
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
	if st.page == pageHosting {
		a.syncRelaySettings(gtx, s, a.be.Relays())
	}
}

// snap01 snaps v to target when it is within 4%.
func snap01(v, target float64) float64 {
	if math.Abs(v-target) < 0.04 {
		return target
	}
	return math.Round(v*100) / 100
}

// sliderRow is a label with its value at the right and a slider under it.
func (a *App) sliderRow(label string, f *widget.Float, val string) W {
	return func(gtx C) D {
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
			layout.Rigid(func(gtx C) D {
				return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
					layout.Flexed(1, func(gtx C) D { return a.label(gtx, label, 14, colText, oneLine) }),
					layout.Rigid(func(gtx C) D { return a.label(gtx, val, 13, colSub, oneLine) }),
				)
			}),
			layout.Rigid(sp(2).Layout),
			layout.Rigid(func(gtx C) D { return a.slider(gtx, f, colAccent) }),
		)
	}
}

func (a *App) toggleRow(title, desc string, b *widget.Bool) W {
	return a.toggleRowIf(title, desc, b, true)
}

// toggleRowIf is toggleRow that can be switched off: a disabled row is dimmed,
// shows desc (the reason) and ignores clicks.
func (a *App) toggleRowIf(title, desc string, b *widget.Bool, enabled bool) W {
	return func(gtx C) D {
		if !enabled {
			gtx = gtx.Disabled()
		}
		col := colText
		if !enabled {
			col = colDim
		}
		return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
			layout.Flexed(1, func(gtx C) D {
				return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
					layout.Rigid(func(gtx C) D { return a.label(gtx, title, 14, col) }),
					layout.Rigid(func(gtx C) D { return a.sub(gtx, desc) }),
				)
			}),
			layout.Rigid(spx(10).Layout),
			layout.Rigid(func(gtx C) D { return a.toggleState(gtx, b, enabled) }),
		)
	}
}

// hotkeyRow is an action with its key and the button that changes it.
func (a *App) hotkeyRow(gtx C, act hotkey.Action, b hotkey.Binding, capturing int) D {
	st := &a.settings
	txt := b.String()
	col := colSub
	if capturing == int(act)+1 {
		txt, col = "Press a key… (Esc cancels)", colAccent
	}
	return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
		layout.Flexed(1, func(gtx C) D {
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				layout.Rigid(func(gtx C) D { return a.label(gtx, act.String(), 14, colText, oneLine) }),
				layout.Rigid(func(gtx C) D { return a.label(gtx, txt, 12.5, col, bold, oneLine) }),
			)
		}),
		layout.Rigid(spx(10).Layout),
		layout.Rigid(func(gtx C) D { return a.button(gtx, &st.rebind[act], "Change", btnSecondary, 30) }),
	)
}

func (a *App) deviceSelect(gtx C, d *devSelect, cur string, devs []audio.DeviceInfo, pick func(id string)) D {
	if len(d.opts) < len(devs)+1 {
		d.opts = append(d.opts, make([]widget.Clickable, len(devs)+1-len(d.opts))...)
	}
	if d.head.Clicked(gtx) {
		d.open = !d.open
	}
	curName := deviceName(cur, devs)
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

type echoOption struct {
	mode config.EchoMode
	name string
}

// echoOptions are the choices of "Echo cancellation", in the order shown.
var echoOptions = [...]echoOption{
	{config.EchoAuto, "Auto"},
	{config.EchoOn, "On"},
	{config.EchoOff, "Off"},
}

func (a *App) echoButton(m config.EchoMode) *widget.Clickable {
	switch m {
	case config.EchoOn:
		return &a.settings.ecOn
	case config.EchoOff:
		return &a.settings.ecOff
	}
	return &a.settings.ecAuto
}

// echoNote is the line under "Echo cancellation": what it does right now. On
// and Off are answered from the setting itself, so the line follows a click at
// once; Auto shows what the engine found out about the output device.
func echoNote(snap engine.Snapshot, m config.EchoMode) string {
	switch m {
	case config.EchoOff:
		return engine.EchoStatusOff
	case config.EchoOn:
		return withEchoDiag(engine.EchoStatusActive, snap.EchoDiag)
	}
	if snap.EchoStatus == "" {
		return engine.EchoStatusOff
	}
	return withEchoDiag(snap.EchoStatus, snap.EchoDiag)
}

// withEchoDiag adds the canceller's figures under the status while it runs:
// "Echo reduced by 24 dB · delay 63 ms". Before the echo has been heard there
// is nothing to report beyond what the reference does.
func withEchoDiag(status string, d engine.EchoDiagView) string {
	if !d.Active || !strings.HasPrefix(status, "Active") {
		return status
	}
	var parts []string
	if d.ReductionDB >= 1 {
		parts = append(parts, fmt.Sprintf("Echo reduced by %.0f dB", d.ReductionDB))
	} else {
		parts = append(parts, "No echo heard yet")
	}
	if d.Locked {
		parts = append(parts, fmt.Sprintf("delay %.0f ms", d.DelayMs))
	} else {
		parts = append(parts, "delay not found")
	}
	if !d.RefReady || d.NoReference {
		parts = append(parts, "no reference")
	} else if d.RefDB > -70 {
		parts = append(parts, fmt.Sprintf("reference %.0f dB", d.RefDB))
	}
	if d.Underruns > 0 {
		parts = append(parts, fmt.Sprintf("%d reference gaps", d.Underruns))
	}
	return status + "\n" + strings.Join(parts, " · ")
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
