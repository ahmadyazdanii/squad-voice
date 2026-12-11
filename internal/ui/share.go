package ui

import (
	"image"
	"image/color"
	"sync/atomic"

	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"
	"gioui.org/widget"

	"squadvoice/internal/config"
	"squadvoice/internal/engine"
)

// Screen share UI of the main window: the bottom bar button, the source
// picker, the status sheet, and the end banner. The viewer windows are in
// viewer.go.

type sheetKind int

const (
	sheetNone sheetKind = iota
	sheetPicker
	sheetStatus
)

// shareQualities are the picker's quality choices, in button order.
var shareQualities = [...]struct {
	label string
	value config.ShareQuality
}{{"Auto", config.ShareAuto}, {"Low", config.ShareLow}, {"Medium", config.ShareMedium}, {"High", config.ShareHigh}}

type shareUI struct {
	picker pickerTracker
	want   atomic.Bool // the hotkey asked for the picker; Layout consumes it

	// Used on the UI goroutine only.
	sheet                sheetKind
	btn, scrim, body     widget.Clickable
	closeBtn, refresh    widget.Clickable
	tabs                 [2]widget.Clickable
	tab                  int
	start                widget.Clickable
	pause, stop, dismiss widget.Clickable
	list                 layout.List
	rows                 []widget.Clickable
	qual                 [len(shareQualities)]widget.Clickable
	cursor               widget.Bool
	cursorInit           bool

	// Written by background goroutines, guarded by App.mu.
	sources  []engine.ShareSource
	loaded   bool
	loading  bool
	srcErr   string
	sel      string
	starting bool
	startErr string
}

// shareHub runs on every engine change, whether or not a window exists. It
// turns a share hotkey request into "open the picker": the window is brought
// forward (or created), and the next frame opens the sheet.
func (a *App) shareHub(snap engine.Snapshot) {
	inRoom := !roomEnded(snap.Phase)
	if a.share.picker.observe(inRoom, snap.SharePickerRequests) {
		a.share.want.Store(true)
		if a.shown.Load() {
			go a.Raise()
		} else if a.onOpenReq != nil {
			go a.onOpenReq()
		}
		a.invalidate()
	}
	if !inRoom {
		a.viewers.closeAll()
	}
}

// shareInput handles the share sheet's input and keeps its state consistent
// with the snapshot. It runs at the start of every frame of the main window.
func (a *App) shareInput(gtx C, snap engine.Snapshot) {
	sh := &a.share
	inRoom := !roomEnded(snap.Phase)
	if !inRoom {
		sh.sheet = sheetNone
		sh.want.Store(false)
		return
	}
	if sh.want.Swap(false) && !snap.MyShare.Active {
		if snap.ShareCaps.Supported && snap.ShareCaps.MayShare {
			if a.settings.open {
				a.closeSettings()
			}
			a.openPicker()
		} else {
			a.showToast(shareReason(snap))
		}
	}
	// A share that began (hotkey) or ended meanwhile changes what to show.
	if sh.sheet == sheetPicker && snap.MyShare.Active {
		sh.sheet = sheetNone
	}
	if sh.sheet == sheetStatus && !snap.MyShare.Active {
		sh.sheet = sheetNone
	}
	if sh.sheet == sheetNone {
		return
	}
	if sh.scrim.Clicked(gtx) || sh.closeBtn.Clicked(gtx) {
		sh.sheet = sheetNone
	}
	for {
		ev, ok := gtx.Event(key.Filter{Name: key.NameEscape})
		if !ok {
			break
		}
		if e, ok := ev.(key.Event); ok && e.State == key.Press {
			sh.sheet = sheetNone
		}
	}
}

func shareReason(snap engine.Snapshot) string {
	if r := snap.ShareCaps.Reason; r != "" {
		return r
	}
	if !snap.ShareCaps.Supported {
		return "The host needs a newer SquadVoice for screen sharing."
	}
	return "You cannot share your screen in this room right now."
}

func (a *App) openPicker() {
	sh := &a.share
	sh.sheet, sh.tab = sheetPicker, 0
	a.mu.Lock()
	sh.startErr, sh.starting = "", false
	a.mu.Unlock()
	a.refreshSources()
}

// refreshSources lists the sources off the UI goroutine (it may take a few
// milliseconds, or longer with many windows).
func (a *App) refreshSources() {
	a.mu.Lock()
	if a.share.loading {
		a.mu.Unlock()
		return
	}
	a.share.loading = true
	a.mu.Unlock()
	go func() {
		list, err := a.be.ShareSources()
		a.mu.Lock()
		sh := &a.share
		sh.loading, sh.loaded = false, true
		sh.sources, sh.srcErr = list, ""
		if err != nil {
			sh.srcErr = err.Error()
		}
		found := false
		for _, s := range list {
			if s.ID == sh.sel {
				found = true
			}
		}
		if !found {
			sh.sel = ""
		}
		a.mu.Unlock()
		a.invalidate()
	}()
}

// startShare starts sharing the chosen source off the UI goroutine.
func (a *App) startShare(id string, q config.ShareQuality, cursor bool) {
	a.mu.Lock()
	if a.share.starting {
		a.mu.Unlock()
		return
	}
	a.share.starting, a.share.startErr = true, ""
	a.mu.Unlock()
	go func() {
		err := a.be.StartShare(id, string(q), cursor)
		a.mu.Lock()
		a.share.starting = false
		if err != nil {
			a.share.startErr = err.Error()
		}
		a.mu.Unlock()
		a.invalidate()
	}()
}

// shareButtonClicked is the bottom bar button.
func (a *App) shareButtonClicked(snap engine.Snapshot) {
	sh := &a.share
	switch {
	case snap.MyShare.Active:
		if sh.sheet == sheetStatus {
			sh.sheet = sheetNone
		} else {
			sh.sheet = sheetStatus
		}
	case !snap.ShareCaps.Supported || !snap.ShareCaps.MayShare:
		a.showToast(shareReason(snap))
	default:
		a.openPicker()
	}
}

// shareButton is the small round screen share button of the bottom bar.
func (a *App) shareButton(gtx C, snap engine.Snapshot) D {
	sh := &a.share
	if sh.btn.Clicked(gtx) {
		a.shareButtonClicked(snap)
	}
	my := snap.MyShare
	enabled := my.Active || (snap.ShareCaps.Supported && snap.ShareCaps.MayShare)
	bg, fg := colPanel2, colSub
	switch {
	case my.Active && my.Paused:
		bg, fg = colWarn, rgb(0x1a1204)
	case my.Active:
		bg, fg = colBad, rgb(0xffffff)
	case !enabled:
		bg, fg = withAlpha(colPanel2, 0x80), colDim
	}
	size := gtx.Dp(36)
	if sh.btn.Hovered() && enabled && !my.Active {
		bg, fg = lighten(bg, 0.1), colText
	}
	return sh.btn.Layout(gtx, func(gtx C) D {
		pointer.CursorPointer.Add(gtx.Ops)
		circle(gtx, size, bg)
		in := size * 11 / 20
		off := (size - in) / 2
		st := op.Offset(image.Pt(off, off)).Push(gtx.Ops)
		a.icon(gtx, icScreen, unit.Dp(float32(in)/gtx.Metric.PxPerDp), fg)
		st.Pop()
		if my.Active && !my.Paused {
			// The LIVE dot: a small white dot with a ring in the bar's colour.
			d := gtx.Dp(9)
			ring := gtx.Dp(2)
			x := size - d - ring
			st := op.Offset(image.Pt(x-ring, -ring+gtx.Dp(1))).Push(gtx.Ops)
			circle(gtx, d+2*ring, colPanel)
			st.Pop()
			st = op.Offset(image.Pt(x, gtx.Dp(1))).Push(gtx.Ops)
			circle(gtx, d, colBad)
			st.Pop()
		}
		return D{Size: image.Pt(size, size)}
	})
}

// shareEndBanner is the dismissable note about why a share ended.
func (a *App) shareEndBanner(snap engine.Snapshot) W {
	return func(gtx C) D {
		if a.share.dismiss.Clicked(gtx) {
			a.be.DismissShareEnd()
		}
		col := colWarn
		return layout.Inset{Bottom: 8}.Layout(gtx, func(gtx C) D {
			return outlined(gtx, mix(colPanel, col, 0.14), mix(colPanel, col, 0.5), 10, 10, func(gtx C) D {
				return layout.Flex{Alignment: layout.Start}.Layout(gtx,
					layout.Rigid(func(gtx C) D { return a.icon(gtx, icScreen, 20, col) }),
					layout.Rigid(spx(10).Layout),
					layout.Flexed(1, func(gtx C) D { return a.label(gtx, snap.MyShare.EndReason, 13, colText) }),
					layout.Rigid(spx(6).Layout),
					layout.Rigid(func(gtx C) D { return a.iconButton(gtx, &a.share.dismiss, icClose, colSub, 28) }),
				)
			})
		})
	}
}

// segButton is a compact choice button of a segmented row.
func (a *App) segButton(gtx C, click *widget.Clickable, txt string, selected bool, h unit.Dp) D {
	kind := btnSecondary
	if selected {
		kind = btnPrimary
	}
	bg, fg := kind.colors(click.Hovered())
	return click.Layout(gtx, func(gtx C) D {
		pointer.CursorPointer.Add(gtx.Ops)
		m := op.Record(gtx.Ops)
		dims := layout.Inset{Left: 4, Right: 4}.Layout(gtx, func(gtx C) D {
			gtx.Constraints.Min.Y = gtx.Dp(h)
			return layout.Center.Layout(gtx, func(gtx C) D {
				return a.label(gtx, txt, 13.5, fg, bold, oneLine, center)
			})
		})
		call := m.Stop()
		rrect(gtx, dims.Size, gtx.Dp(10), bg)
		call.Add(gtx.Ops)
		return dims
	})
}

// segmented lays out equal-width segment buttons.
func (a *App) segmented(gtx C, btns []*widget.Clickable, labels []string, sel int, h unit.Dp) D {
	var kids []layout.FlexChild
	for i := range btns {
		i := i
		if i > 0 {
			kids = append(kids, layout.Rigid(spx(6).Layout))
		}
		kids = append(kids, layout.Flexed(1, func(gtx C) D {
			gtx.Constraints.Min.X = gtx.Constraints.Max.X
			return a.segButton(gtx, btns[i], labels[i], i == sel, h)
		}))
	}
	return layout.Flex{}.Layout(gtx, kids...)
}

// layoutShareSheet draws the picker or status sheet over the room.
func (a *App) layoutShareSheet(gtx C, snap engine.Snapshot, s config.Settings) D {
	sh := &a.share
	size := gtx.Constraints.Max
	fill(gtx, colScrim)
	sh.scrim.Layout(gtx, func(gtx C) D {
		gtx.Constraints.Min = size
		return D{Size: size}
	})
	max := gtx.Constraints.Max
	layout.S.Layout(gtx, func(gtx C) D {
		return layout.Inset{Left: 10, Right: 10, Bottom: 10, Top: 10}.Layout(gtx, func(gtx C) D {
			// The body swallows clicks, so only the scrim around it closes the sheet.
			return sh.body.Layout(gtx, func(gtx C) D {
				return outlined(gtx, colPanel, colLine, 16, 16, func(gtx C) D {
					if sh.sheet == sheetStatus {
						return a.statusSheet(gtx, snap)
					}
					return a.pickerSheet(gtx, snap, s, max.Y)
				})
			})
		})
	})
	return D{Size: size}
}

func (a *App) sheetHeader(gtx C, title string, right ...layout.FlexChild) D {
	kids := []layout.FlexChild{layout.Flexed(1, func(gtx C) D { return a.label(gtx, title, 17, colText, bold, oneLine) })}
	kids = append(kids, right...)
	kids = append(kids, layout.Rigid(func(gtx C) D { return a.iconButton(gtx, &a.share.closeBtn, icClose, colSub, 36) }))
	return layout.Flex{Alignment: layout.Middle}.Layout(gtx, kids...)
}

// pickerSheet is the source picker. maxH is the window height in pixels; the
// list takes what is left.
func (a *App) pickerSheet(gtx C, snap engine.Snapshot, s config.Settings, maxH int) D {
	sh := &a.share
	if sh.refresh.Clicked(gtx) {
		a.refreshSources()
	}
	for i := range sh.tabs {
		if sh.tabs[i].Clicked(gtx) {
			sh.tab = i
		}
	}
	for i := range sh.qual {
		if sh.qual[i].Clicked(gtx) {
			q := shareQualities[i].value
			a.cfg.Update(func(c *config.Settings) { c.ShareQuality = q })
		}
	}
	if !sh.cursorInit {
		sh.cursorInit = true
		sh.cursor.Value = s.ShareCursor
	}
	if sh.cursor.Update(gtx) {
		v := sh.cursor.Value
		a.cfg.Update(func(c *config.Settings) { c.ShareCursor = v })
	} else {
		sh.cursor.Value = s.ShareCursor
	}

	a.mu.Lock()
	all, loaded, loading, srcErr, sel := sh.sources, sh.loaded, sh.loading, sh.srcErr, sh.sel
	starting, startErr := sh.starting, sh.startErr
	a.mu.Unlock()
	wins, scrs := splitSources(all)
	list := wins
	if sh.tab == 1 {
		list = scrs
	}
	if len(sh.rows) < len(list) {
		sh.rows = append(sh.rows, make([]widget.Clickable, len(list)-len(sh.rows))...)
	}
	for i := range list {
		if sh.rows[i].Clicked(gtx) {
			sel = list[i].ID
			a.mu.Lock()
			sh.sel, sh.startErr = sel, ""
			a.mu.Unlock()
			startErr = ""
		}
	}
	selected := false
	for _, v := range all {
		if v.ID == sel && sel != "" {
			selected = true
		}
	}
	if sh.start.Clicked(gtx) && selected && !starting {
		a.startShare(sel, s.ShareQuality, s.ShareCursor)
	}

	// The list takes the room that is left in the window, within limits.
	listH := min(max(maxH-gtx.Dp(372), gtx.Dp(96)), gtx.Dp(230))
	empty := ""
	switch {
	case srcErr != "":
		empty = "Could not list sources: " + srcErr
	case !loaded || (loading && len(list) == 0):
		empty = "Looking for windows and screens…"
	case len(list) == 0 && sh.tab == 0:
		empty = "No windows found."
	case len(list) == 0:
		empty = "No screens found."
	}
	qsel := 0
	for i, q := range shareQualities {
		if q.value == s.ShareQuality {
			qsel = i
		}
	}
	var qb [len(shareQualities)]*widget.Clickable
	var ql [len(shareQualities)]string
	for i := range qb {
		qb[i], ql[i] = &sh.qual[i], shareQualities[i].label
	}

	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(func(gtx C) D {
			return a.sheetHeader(gtx, "Share your screen",
				layout.Rigid(func(gtx C) D { return a.iconButton(gtx, &sh.refresh, icRefresh, colSub, 36) }))
		}),
		layout.Rigid(sp(8).Layout),
		layout.Rigid(func(gtx C) D {
			return a.segmented(gtx, []*widget.Clickable{&sh.tabs[0], &sh.tabs[1]}, []string{"Windows", "Screens"}, sh.tab, 36)
		}),
		layout.Rigid(sp(8).Layout),
		layout.Rigid(func(gtx C) D {
			gtx.Constraints.Min.Y, gtx.Constraints.Max.Y = listH, listH
			if empty != "" {
				return layout.Center.Layout(gtx, func(gtx C) D {
					return layout.Inset{Left: 12, Right: 12}.Layout(gtx, func(gtx C) D {
						return a.label(gtx, empty, 13, colSub, center)
					})
				})
			}
			sh.list.Axis = layout.Vertical
			return sh.list.Layout(gtx, len(list), func(gtx C, i int) D {
				return a.sourceRow(gtx, &sh.rows[i], list[i], list[i].ID == sel)
			})
		}),
		layout.Rigid(sp(10).Layout),
		layout.Rigid(func(gtx C) D { return a.sub(gtx, "Quality") }),
		layout.Rigid(sp(4).Layout),
		layout.Rigid(func(gtx C) D { return a.segmented(gtx, qb[:], ql[:], qsel, 34) }),
		layout.Rigid(sp(10).Layout),
		layout.Rigid(a.toggleRow("Show cursor", "Others see your mouse pointer.", &sh.cursor)),
		layout.Rigid(func(gtx C) D {
			if startErr == "" {
				return D{}
			}
			return layout.Inset{Top: 10}.Layout(gtx, func(gtx C) D { return a.label(gtx, startErr, 13, colBad) })
		}),
		layout.Rigid(sp(12).Layout),
		layout.Rigid(func(gtx C) D {
			gtx.Constraints.Min.X = gtx.Constraints.Max.X
			txt := "Start sharing"
			if starting {
				txt = "Starting…"
			}
			return a.buttonIcon(gtx, &sh.start, icScreen, txt, btnPrimary, 44, selected && !starting)
		}),
	)
}

// sourceRow is one window or screen in the picker.
func (a *App) sourceRow(gtx C, click *widget.Clickable, src engine.ShareSource, selected bool) D {
	return layout.Inset{Bottom: 4}.Layout(gtx, func(gtx C) D {
		return click.Layout(gtx, func(gtx C) D {
			pointer.CursorPointer.Add(gtx.Ops)
			gtx.Constraints.Min.X = gtx.Constraints.Max.X
			body := func(gtx C) D {
				return layout.Inset{Left: 12, Right: 12, Top: 8, Bottom: 8}.Layout(gtx, func(gtx C) D {
					gtx.Constraints.Min.X = gtx.Constraints.Max.X - 0
					return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
						layout.Rigid(func(gtx C) D { return a.label(gtx, ltr(sourceTitle(src)), 13.5, colText, bold, oneLine) }),
						layout.Rigid(func(gtx C) D {
							d := sourceDetail(src)
							if d == "" {
								return D{}
							}
							return a.label(gtx, ltr(d), 12, colSub, oneLine)
						}),
					)
				})
			}
			switch {
			case selected:
				return outlined(gtx, mix(colPanel, colAccent, 0.16), colAccent, 10, 0, body)
			case click.Hovered():
				return panel(gtx, colPanel2, 10, 0, body)
			}
			return panel(gtx, color.NRGBA{}, 10, 0, body)
		})
	})
}

// statusSheet is shown while sharing.
func (a *App) statusSheet(gtx C, snap engine.Snapshot) D {
	sh := &a.share
	my := snap.MyShare
	if sh.pause.Clicked(gtx) {
		a.be.SetSharePaused(!my.Paused)
	}
	if sh.stop.Clicked(gtx) {
		sh.sheet = sheetNone
		a.be.StopShare()
	}
	row := func(label, val string) layout.FlexChild {
		return layout.Rigid(func(gtx C) D {
			return layout.Inset{Top: 4}.Layout(gtx, func(gtx C) D {
				return layout.Flex{}.Layout(gtx,
					layout.Rigid(func(gtx C) D {
						gtx.Constraints.Min.X = gtx.Dp(72)
						return a.label(gtx, label, 13, colSub, oneLine)
					}),
					layout.Flexed(1, func(gtx C) D { return a.label(gtx, val, 13, colText) }),
				)
			})
		})
	}
	chipTxt, chipFg, chipBg := "LIVE", colBad, mix(colPanel, colBad, 0.22)
	if my.Paused {
		chipTxt, chipFg, chipBg = "PAUSED", colWarn, mix(colPanel, colWarn, 0.22)
	}
	viewers := strconvI(my.Viewers) + " watching"
	if my.Viewers == 0 {
		viewers = "Nobody yet"
	}
	pauseTxt, pauseIc := "Pause", icPause
	if my.Paused {
		pauseTxt, pauseIc = "Resume", icPlay
	}
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(func(gtx C) D {
			return a.sheetHeader(gtx, "Sharing your screen",
				layout.Rigid(func(gtx C) D { return a.chip(gtx, chipTxt, chipFg, chipBg) }),
				layout.Rigid(spx(4).Layout))
		}),
		layout.Rigid(sp(10).Layout),
		layout.Rigid(func(gtx C) D {
			return a.label(gtx, ltr(my.SourceName), 15, colText, bold, oneLine)
		}),
		layout.Rigid(sp(4).Layout),
		row("Picture", orDash(statLine(my.W, my.H, float64(my.FPS), my.Kbps))),
		row("Viewers", viewers),
		row("Encoder", orDash(my.Encoder)),
		layout.Rigid(sp(16).Layout),
		layout.Rigid(func(gtx C) D {
			return layout.Flex{}.Layout(gtx,
				layout.Flexed(1, func(gtx C) D {
					gtx.Constraints.Min.X = gtx.Constraints.Max.X
					return a.buttonIcon(gtx, &sh.pause, pauseIc, pauseTxt, btnSecondary, 44, true)
				}),
				layout.Rigid(spx(8).Layout),
				layout.Flexed(1, func(gtx C) D {
					gtx.Constraints.Min.X = gtx.Constraints.Max.X
					return a.button(gtx, &sh.stop, "Stop sharing", btnDanger, 44)
				}),
			)
		}),
	)
}

func orDash(s string) string {
	if s == "" {
		return "–"
	}
	return s
}

// shareChip is the LIVE or PAUSED chip of a roster row. For others it toggles
// watching; for yourself it is only a label.
func (a *App) shareChip(gtx C, u engine.UserView, click *widget.Clickable) D {
	txt, col := "LIVE", colBad
	if u.SharePaused {
		txt, col = "PAUSED", colWarn
	}
	fg, bg := col, mix(colPanel, col, 0.2)
	if u.Viewing {
		fg, bg = rgb(0x1a0a0e), col // filled: you are watching this one
	}
	chip := func(gtx C) D { return a.chip(gtx, txt, fg, bg) }
	if u.Self {
		return chip(gtx)
	}
	return click.Layout(gtx, func(gtx C) D {
		pointer.CursorPointer.Add(gtx.Ops)
		return chip(gtx)
	})
}
