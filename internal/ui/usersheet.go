package ui

import (
	"image"
	"math"
	"time"

	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/unit"
	"gioui.org/widget"

	"squadvoice/internal/engine"
)

// The sheet of one person, opened from their row: what you can do for yourself
// (volume, watch, mute for me) and, for the host, what the host can do to them.

// userAct names an action of the sheet; it indexes userRow.acts.
type userAct int

const (
	actWatch userAct = iota
	actMuteMe
	actMuteAll
	actStopShare
	actStopMusic
	actKick
	numUserActs
)

// userAction is one row of the sheet.
type userAction struct {
	act    userAct
	label  string
	icon   iconID
	danger bool
}

// userSheetUI is the state of the sheet itself (the widgets of a person are in
// userRow).
type userSheetUI struct {
	id                            int // the person shown, -1: closed
	scrim, body, handle, closeBtn widget.Clickable
	list                          layout.List
}

// openUserSheet shows the sheet of a person.
func (a *App) openUserSheet(id uint8) {
	r := &a.room
	r.sheet.id = int(id)
	r.userRowOf(id).confirm = false
}

// closeUserSheet hides the sheet.
func (a *App) closeUserSheet() {
	r := &a.room
	if r.sheet.id >= 0 {
		if row := r.users[uint8(r.sheet.id)]; row != nil {
			row.confirm = false
		}
	}
	r.sheet.id = -1
}

// userSheetOpen reports whether the sheet is on screen.
func (a *App) userSheetOpen() bool { return a.room.sheet.id >= 0 }

// userSheetInput keeps the sheet consistent with the snapshot: it closes when
// the person left, when the room ended, or when another sheet takes over. It
// returns the person to show.
func (a *App) userSheetInput(snap engine.Snapshot) (engine.UserView, bool) {
	r := &a.room
	if r.sheet.id < 0 {
		return engine.UserView{}, false
	}
	if roomEnded(snap.Phase) || a.settings.open || a.share.sheet != sheetNone || a.inviteUI.open {
		a.closeUserSheet()
		return engine.UserView{}, false
	}
	for _, u := range snap.Users {
		if int(u.ID) == r.sheet.id && !u.Self {
			return u, true
		}
	}
	a.closeUserSheet()
	return engine.UserView{}, false
}

// userActions lists the rows of the sheet: the ones for you, and the ones of
// the host (none for a guest). confirm says that the removal waits for a second
// click.
func userActions(snap engine.Snapshot, u engine.UserView, confirm bool) (forYou, asHost []userAction) {
	if u.Sharing {
		if u.Viewing {
			forYou = append(forYou, userAction{act: actWatch, label: "Stop watching", icon: icEye})
		} else {
			forYou = append(forYou, userAction{act: actWatch, label: "Watch screen", icon: icEye})
		}
	}
	if u.LocalMuted {
		forYou = append(forYou, userAction{act: actMuteMe, label: "Unmute for me", icon: icVolumeUp})
	} else {
		forYou = append(forYou, userAction{act: actMuteMe, label: "Mute for me", icon: icVolumeOff})
	}
	if !snap.Hosting {
		return forYou, nil
	}
	if u.ServerMuted {
		asHost = append(asHost, userAction{act: actMuteAll, label: "Unmute for everyone", icon: icMic})
	} else {
		asHost = append(asHost, userAction{act: actMuteAll, label: "Mute for everyone", icon: icMicOff})
	}
	if u.Sharing {
		asHost = append(asHost, userAction{act: actStopShare, label: "Stop their screen share", icon: icScreen})
	}
	if snap.Music.Active && !snap.Music.Self && snap.Music.PlayerID == u.ID {
		asHost = append(asHost, userAction{act: actStopMusic, label: "Stop their music", icon: icMusic})
	}
	kick := "Remove from room"
	if confirm {
		kick = "Click again to remove " + ltr(u.Name)
	}
	asHost = append(asHost, userAction{act: actKick, label: kick, icon: icBlock, danger: true})
	return forYou, asHost
}

// userDetail is the line under the name of the sheet, for example
// "34 ms · 2% loss · sharing screen".
func userDetail(u engine.UserView) string {
	var parts []string
	if u.PingMs > 0 {
		parts = append(parts, strconvI(u.PingMs)+" ms")
	}
	if u.PingMs > 0 || u.LossPct > 0 {
		parts = append(parts, strconvI(u.LossPct)+"% loss")
	}
	switch {
	case u.Sharing && u.SharePaused:
		parts = append(parts, "screen share paused")
	case u.Sharing:
		parts = append(parts, "sharing screen")
	}
	if len(parts) == 0 {
		return "Connected"
	}
	out := parts[0]
	for _, p := range parts[1:] {
		out += " · " + p
	}
	return out
}

// userSheetKeys closes the sheet with Escape.
func (a *App) userSheetKeys(gtx C) {
	for {
		ev, ok := gtx.Event(key.Filter{Name: key.NameEscape})
		if !ok {
			return
		}
		if e, ok := ev.(key.Event); ok && e.State == key.Press {
			a.closeUserSheet()
		}
	}
}

// userInput handles the input of the sheet of u before it is drawn.
func (a *App) userInput(gtx C, snap engine.Snapshot, u engine.UserView, row *userRow) {
	if row.vol.Update(gtx) {
		pct := int(math.Round(float64(row.vol.Value) * 200))
		if pct >= 96 && pct <= 104 {
			pct = 100
		}
		a.be.SetUserVolume(u.ID, pct)
		row.vol.Value = float32(pct) / 200
	} else if !row.vol.Dragging() {
		row.vol.Value = float32(u.VolumePct) / 200
	}
	forYou, asHost := userActions(snap, u, row.confirm)
	for _, act := range append(forYou, asHost...) {
		if row.acts[act.act].Clicked(gtx) {
			a.runUserAct(snap, u, row, act.act)
		}
	}
	if row.confirm && time.Now().After(row.confirmUntil) {
		row.confirm = false
	}
}

// runUserAct does what a row of the sheet says.
func (a *App) runUserAct(snap engine.Snapshot, u engine.UserView, row *userRow, act userAct) {
	switch act {
	case actWatch:
		a.toggleWatch(u.ID, u.Name, u.Viewing)
		if !u.Viewing {
			a.closeUserSheet() // the viewer window takes over
		}
	case actMuteMe:
		a.be.SetUserMuted(u.ID, !u.LocalMuted)
	}
	if !snap.Hosting {
		return
	}
	switch act {
	case actMuteAll:
		a.report(a.be.SetServerMuted(u.ID, !u.ServerMuted))
	case actStopShare:
		a.report(a.be.StopUserShare(u.ID))
	case actStopMusic:
		a.report(a.be.StopUserMusic(u.ID))
	case actKick:
		if row.confirm && time.Now().Before(row.confirmUntil) {
			row.confirm = false
			a.report(a.be.Kick(u.ID))
			a.closeUserSheet()
		} else {
			row.confirm = true
			row.confirmUntil = time.Now().Add(4 * time.Second)
			time.AfterFunc(4100*time.Millisecond, a.invalidate)
		}
	}
}

// layoutUserSheet draws the sheet over the room.
func (a *App) layoutUserSheet(gtx C, snap engine.Snapshot, u engine.UserView) D {
	r := &a.room
	sh := &r.sheet
	row := r.userRowOf(u.ID)
	a.userSheetKeys(gtx)
	a.userInput(gtx, snap, u, row)
	if sh.scrim.Clicked(gtx) || sh.handle.Clicked(gtx) || sh.closeBtn.Clicked(gtx) {
		a.closeUserSheet()
	}
	forYou, asHost := userActions(snap, u, row.confirm)
	return a.bottomSheet(gtx, &sh.scrim, &sh.body, &sh.handle, &sh.list, func(gtx C) D {
		return a.userSheetBody(gtx, snap, u, row, forYou, asHost)
	})
}

// bottomSheet draws a sheet over the screen: a scrim, and at the bottom a tile
// with a grip and the body, which scrolls when the window is too low for it. The
// tile swallows clicks, so only the scrim around it and the grip close a sheet.
func (a *App) bottomSheet(gtx C, scrim, tile, handle *widget.Clickable, list *layout.List, body W) D {
	size := gtx.Constraints.Max
	fill(gtx, colScrim)
	scrim.Layout(gtx, func(gtx C) D {
		pointer.CursorDefault.Add(gtx.Ops)
		gtx.Constraints.Min = size
		return D{Size: size}
	})
	layout.S.Layout(gtx, func(gtx C) D {
		return layout.Inset{Left: 10, Right: 10, Top: 10, Bottom: 10}.Layout(gtx, func(gtx C) D {
			limit := gtx.Constraints.Max.Y - gtx.Dp(22) - 2 // the handle and the border
			return tile.Layout(gtx, func(gtx C) D {
				return outlined(gtx, colPanel, colLine, 16, 0, func(gtx C) D {
					return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
						layout.Rigid(func(gtx C) D { return a.sheetHandle(gtx, handle) }),
						layout.Rigid(func(gtx C) D {
							list.Axis = layout.Vertical
							gtx.Constraints.Max.Y = max(limit, 0)
							return layout.Inset{Left: 16, Right: 16, Bottom: 16}.Layout(gtx, func(gtx C) D {
								return list.Layout(gtx, 1, func(gtx C, _ int) D { return body(gtx) })
							})
						}),
					)
				})
			})
		})
	})
	return D{Size: size}
}

// sheetHandle is the grip at the top of a sheet; a click on its area closes it.
func (a *App) sheetHandle(gtx C, click *widget.Clickable) D {
	h := gtx.Dp(22)
	gtx.Constraints.Min.X = gtx.Constraints.Max.X
	return click.Layout(gtx, func(gtx C) D {
		pointer.CursorPointer.Add(gtx.Ops)
		w := gtx.Constraints.Max.X
		bw, bh := gtx.Dp(36), gtx.Dp(4)
		col := colLine
		if click.Hovered() {
			col = colDim
		}
		rrect2(gtx, image.Rect((w-bw)/2, (h-bh)/2+gtx.Dp(1), (w+bw)/2, (h+bh)/2+gtx.Dp(1)), bh/2, col)
		return D{Size: image.Pt(w, h)}
	})
}

// userSheetBody is the content of the sheet: who, what you can do, and for the
// host what the host can do.
func (a *App) userSheetBody(gtx C, snap engine.Snapshot, u engine.UserView, row *userRow, forYou, asHost []userAction) D {
	sh := &a.room.sheet
	rows := []W{func(gtx C) D { return a.volumeRow(gtx, row) }}
	for _, act := range forYou {
		act := act
		rows = append(rows, func(gtx C) D { return a.sheetAction(gtx, &row.acts[act.act], act) })
	}
	kids := []layout.FlexChild{
		layout.Rigid(func(gtx C) D {
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
				layout.Rigid(func(gtx C) D { return a.avatar(gtx, u.Name, 46, u.Speaking && !u.LocalMuted) }),
				layout.Rigid(spx(12).Layout),
				layout.Flexed(1, func(gtx C) D {
					return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
						layout.Rigid(func(gtx C) D {
							name := func(gtx C) D { return a.label(gtx, ltr(u.Name), 17, colText, bold, oneLine) }
							if !u.Host {
								return name(gtx)
							}
							return textThen(gtx, name, func(gtx C) D {
								return layout.Inset{Left: 6}.Layout(gtx, func(gtx C) D { return a.icon(gtx, icStar, 16, colWarn) })
							}, gtx.Dp(24))
						}),
						layout.Rigid(func(gtx C) D { return a.label(gtx, userDetail(u), 12.5, colSub, oneLine) }),
					)
				}),
				layout.Rigid(func(gtx C) D { return a.iconButton(gtx, &sh.closeBtn, icClose, colSub, 36) }),
			)
		}),
		layout.Rigid(sp(14).Layout),
		layout.Rigid(func(gtx C) D { return a.sheetGroup(gtx, "FOR YOU", rows) }),
	}
	if len(asHost) > 0 {
		var hostRows []W
		for _, act := range asHost {
			act := act
			hostRows = append(hostRows, func(gtx C) D { return a.sheetAction(gtx, &row.acts[act.act], act) })
		}
		kids = append(kids,
			layout.Rigid(sp(14).Layout),
			layout.Rigid(func(gtx C) D { return a.sheetGroup(gtx, "AS HOST", hostRows) }),
		)
	}
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx, kids...)
}

const sheetRowH = 46 // dp

// sheetGroup is a captioned list of rows on a rounded tile.
func (a *App) sheetGroup(gtx C, title string, rows []W) D {
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(func(gtx C) D {
			if title == "" {
				return D{}
			}
			return layout.Inset{Left: 4, Bottom: 6}.Layout(gtx, func(gtx C) D {
				return a.label(gtx, title, 11.5, colDim, bold, oneLine)
			})
		}),
		layout.Rigid(func(gtx C) D {
			gtx.Constraints.Min.X = gtx.Constraints.Max.X
			m := op.Record(gtx.Ops)
			var kids []layout.FlexChild
			for i, w := range rows {
				if i > 0 {
					kids = append(kids, layout.Rigid(func(gtx C) D {
						w := gtx.Constraints.Max.X
						rrect2(gtx, image.Rect(gtx.Dp(14), 0, w, 1), 0, colLine)
						return D{Size: image.Pt(w, 1)}
					}))
				}
				kids = append(kids, layout.Rigid(w))
			}
			dims := layout.Flex{Axis: layout.Vertical}.Layout(gtx, kids...)
			call := m.Stop()
			// The tile clips its rows, so a hovered row follows the rounded corners.
			defer clip.UniformRRect(image.Rectangle{Max: dims.Size}, gtx.Dp(12)).Push(gtx.Ops).Pop()
			rrect(gtx, dims.Size, 0, colPanel2)
			call.Add(gtx.Ops)
			return dims
		}),
	)
}

// sheetAction is one row of a sheet group: an icon and what it does.
func (a *App) sheetAction(gtx C, click *widget.Clickable, act userAction) D {
	return click.Layout(gtx, func(gtx C) D {
		pointer.CursorPointer.Add(gtx.Ops)
		gtx.Constraints.Min.X = gtx.Constraints.Max.X
		fg := colText
		if act.danger {
			fg = colBad
		}
		m := op.Record(gtx.Ops)
		dims := layout.Inset{Left: 14, Right: 14, Top: (sheetRowH - 20) / 2, Bottom: (sheetRowH - 20) / 2}.Layout(gtx, func(gtx C) D {
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
				layout.Rigid(func(gtx C) D { return a.icon(gtx, act.icon, 20, fg) }),
				layout.Rigid(spx(12).Layout),
				layout.Flexed(1, func(gtx C) D { return a.label(gtx, act.label, 14.5, fg, oneLine) }),
			)
		})
		call := m.Stop()
		if click.Hovered() {
			rrect(gtx, dims.Size, 0, lighten(colPanel2, 0.05))
		}
		call.Add(gtx.Ops)
		return dims
	})
}

// volumeRow is the person's volume: 0 to 200 %, as the slider of the old row.
func (a *App) volumeRow(gtx C, row *userRow) D {
	return layout.Inset{Left: 14, Right: 14, Top: (sheetRowH - 26) / 2, Bottom: (sheetRowH - 26) / 2}.Layout(gtx, func(gtx C) D {
		return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
			layout.Rigid(func(gtx C) D { return a.icon(gtx, icVolumeUp, 20, colSub) }),
			layout.Rigid(spx(12).Layout),
			layout.Flexed(1, func(gtx C) D { return a.slider(gtx, &row.vol, colAccent) }),
			layout.Rigid(spx(10).Layout),
			layout.Rigid(func(gtx C) D {
				gtx.Constraints.Min.X = gtx.Dp(unit.Dp(42))
				return a.label(gtx, strconvI(int(math.Round(float64(row.vol.Value)*200)))+"%", 13.5, colText, oneLine, endAlign)
			}),
		)
	})
}
