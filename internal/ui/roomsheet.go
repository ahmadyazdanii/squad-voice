package ui

import (
	"strings"
	"time"

	"gioui.org/layout"
	"gioui.org/widget"

	"squadvoice/internal/e2e"
	"squadvoice/internal/engine"
	"squadvoice/internal/proto"
)

// The sheets of the home screen: one for a room of a relay and one for a relay.

// confirmGuard is how long a question before something destructive takes no
// click, so that the second click of a double click never answers it.
const confirmGuard = 500 * time.Millisecond

// homeSheet is made anew each time, so that no click, typed name or question
// carries over to another room or relay. It acts only on what it was opened for.
type homeSheet struct {
	relay  string
	room   e2e.RoomID
	isRoom bool

	scrim, body, handle, closeBtn widget.Clickable
	list                          layout.List

	// A room.
	enter, invite        widget.Clickable
	rename, save, cancel widget.Clickable
	del, confirm, keep   widget.Clickable
	edit                 widget.Editor
	renaming, confirming bool
	// askedAt is when the question now shown appeared.
	askedAt time.Time

	// A relay: Rename and Remove work as in Settings (relayRowInput).
	row     relayRowUI
	newRoom widget.Clickable
}

// ask shows the question before deleting.
func (p *homeSheet) ask() { p.confirming, p.askedAt = true, time.Now() }

func (a *App) openRoomSheet(relay string, room e2e.RoomID) {
	p := &homeSheet{relay: relay, room: room, isRoom: true}
	p.edit.SingleLine, p.edit.Submit, p.edit.MaxLen = true, true, proto.MaxNameBytes
	a.setErr("")
	a.home.sheet = p
}

func (a *App) openRelaySheet(relay string) {
	p := &homeSheet{relay: relay}
	p.row.edit.SingleLine, p.row.edit.Submit, p.row.edit.MaxLen = true, true, maxRelayName
	a.setErr("")
	a.home.sheet = p
}

func (a *App) closeHomeSheet() {
	a.home.sheet = nil
	a.setErr("")
}

// roomSheetOf reports whether the sheet of the room of t is open.
func (a *App) roomSheetOf(t inviteTarget) bool {
	p := a.home.sheet
	return p != nil && p.isRoom && p.relay == t.relay && p.room == t.room
}

// homeSheetCheck closes the sheet when its room or relay is gone.
func (a *App) homeSheetCheck() {
	p := a.home.sheet
	if p == nil {
		return
	}
	ok := false
	if p.isRoom {
		_, ok = a.findRoom(p.relay, p.room)
	} else {
		_, ok = a.findRelay(p.relay)
	}
	if !ok {
		a.home.sheet = nil
	}
}

// homeSheetInput handles the sheet's input. Escape gives up a rename or a
// question first, then closes the sheet.
func (a *App) homeSheetInput(gtx C) {
	p := a.home.sheet
	esc := a.escapePressed(gtx)
	asking := p.renaming || p.confirming || p.row.mode != relayRowNormal
	if p.scrim.Clicked(gtx) || p.handle.Clicked(gtx) || p.closeBtn.Clicked(gtx) || esc && !asking {
		a.closeHomeSheet()
		return
	}
	if esc {
		p.renaming, p.confirming, p.row.mode = false, false, relayRowNormal
		a.setErr("")
	}
	if p.isRoom {
		if v, ok := a.findRoom(p.relay, p.room); ok {
			a.roomSheetInput(gtx, p, v)
		}
		return
	}
	r, ok := a.findRelay(p.relay)
	if !ok {
		return
	}
	// The answer of the question before removing is held back for a moment.
	if p.row.mode == relayRowConfirming && time.Since(p.askedAt) < confirmGuard {
		for p.row.confirm.Clicked(gtx) {
		}
	}
	was := p.row.mode
	a.relayRowInput(gtx, r, &p.row)
	if p.row.mode == relayRowConfirming && was != relayRowConfirming {
		p.askedAt = time.Now()
	}
	if p.newRoom.Clicked(gtx) && !needsUpdate(a.roomsOf(r.ID)) {
		a.home.sheet = nil
		a.openNewRoom(r.ID)
	}
}

func (a *App) roomSheetInput(gtx C, p *homeSheet, v engine.RoomView) {
	busy := a.isBusy()
	if p.enter.Clicked(gtx) && !busy && (canEnter(v) || v.Sync == engine.RoomUnfinished) {
		a.actRoom(v)
	}
	if p.invite.Clicked(gtx) && v.Sync == engine.RoomInSync {
		a.openInvite(inviteTarget{relay: v.Relay, room: v.Room, name: a.nameOf(v)}, true, true)
	}
	if p.rename.Clicked(gtx) && (v.Sync == engine.RoomInSync || v.Sync == engine.RoomGoneOnRelay) {
		p.renaming, p.confirming = true, false
		p.edit.SetText(v.Name)
		a.setErr("")
	}
	if p.cancel.Clicked(gtx) {
		p.renaming = false
		a.setErr("")
	}
	submit := false
	for {
		ev, ok := p.edit.Update(gtx)
		if !ok {
			break
		}
		if _, sub := ev.(widget.SubmitEvent); sub {
			submit = true
		}
	}
	if (p.save.Clicked(gtx) || submit) && p.renaming {
		name := strings.TrimSpace(p.edit.Text())
		switch {
		case name == "":
		case a.nameTaken(v.Relay, v.Room, name):
			a.setErr(errNameTaken)
		default:
			p.renaming = false
			relay, room := v.Relay, v.Room
			a.bg(func() error {
				err := a.be.RenameRoom(relay, room, name)
				a.refreshData()
				return err
			})
		}
	}
	if p.del.Clicked(gtx) && !v.First {
		p.ask()
		p.renaming = false
		a.setErr("")
	}
	if p.keep.Clicked(gtx) {
		p.confirming = false
	}
	if p.confirm.Clicked(gtx) && p.confirming && !v.First && !busy && time.Since(p.askedAt) >= confirmGuard {
		p.confirming = false
		a.deleteRoom(v)
	}
}

// layoutHomeSheet draws the sheet over the home screen.
func (a *App) layoutHomeSheet(gtx C) {
	p := a.home.sheet
	if p == nil {
		return
	}
	var body W
	if p.isRoom {
		v, ok := a.findRoom(p.relay, p.room)
		if !ok {
			return
		}
		body = func(gtx C) D { return a.roomSheetBody(gtx, p, v) }
	} else {
		r, ok := a.findRelay(p.relay)
		if !ok {
			return
		}
		body = func(gtx C) D { return a.relaySheetBody(gtx, p, r) }
	}
	a.bottomSheet(gtx, &p.scrim, &p.body, &p.handle, &p.list, body)
}

// sheetTop is the head of a sheet: a badge, the title, a line under it and the
// close button.
func (a *App) sheetTop(badge W, title, sub string, p *homeSheet) W {
	return func(gtx C) D {
		return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
			layout.Rigid(badge),
			layout.Rigid(spx(12).Layout),
			layout.Flexed(1, func(gtx C) D {
				return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
					layout.Rigid(func(gtx C) D { return a.label(gtx, title, 17, colText, bold) }),
					layout.Rigid(func(gtx C) D { return a.sub(gtx, sub) }),
				)
			}),
			layout.Rigid(spx(4).Layout),
			layout.Rigid(func(gtx C) D { return a.iconButton(gtx, &p.closeBtn, icClose, colSub, 36) }),
		)
	}
}

// column stacks the parts of a sheet with room between them.
func column(gtx C, parts []W) D {
	var kids []layout.FlexChild
	for i, w := range parts {
		w, top := w, float32(12)
		if i == 0 {
			top = 0
		}
		kids = append(kids, layout.Rigid(sp(top).Layout), layout.Rigid(func(gtx C) D {
			gtx.Constraints.Min.X = gtx.Constraints.Max.X
			return w(gtx)
		}))
	}
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx, kids...)
}

// messages are the error and the work under way, shown inside a sheet.
func (a *App) messages() []W {
	var out []W
	if e := a.getErr(); e != "" {
		out = append(out, func(gtx C) D { return a.banner(gtx, icError, colBad, e) })
	}
	if a.isBusy() {
		text := a.rl.flow.busyText
		out = append(out, func(gtx C) D { return a.banner(gtx, icInfo, colAccent, text) })
	}
	return out
}

// renameBox is the field of a rename in place.
func (a *App) renameBox(gtx C, ed *widget.Editor, save, cancel *widget.Clickable) D {
	return layout.UniformInset(12).Layout(gtx, func(gtx C) D {
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
			layout.Rigid(func(gtx C) D { return a.field(gtx, ed, "Name") }),
			layout.Rigid(sp(8).Layout),
			layout.Rigid(func(gtx C) D {
				return layout.Flex{}.Layout(gtx,
					layout.Rigid(func(gtx C) D { return a.button(gtx, save, "Save", btnPrimary, 36) }),
					layout.Rigid(spx(8).Layout),
					layout.Rigid(func(gtx C) D { return a.button(gtx, cancel, "Cancel", btnGhost, 36) }),
				)
			}),
		)
	})
}

func (a *App) roomSheetBody(gtx C, p *homeSheet, v engine.RoomView) D {
	a.mu.Lock()
	label := a.data.labels[p.relay]
	a.mu.Unlock()
	busy := a.isBusy()
	title := roomLabel(v)
	name := a.nameOf(v)
	if v.Sync == engine.RoomNotHere {
		title, name = "Room not on this PC", ""
	}
	parts := []W{a.sheetTop(func(gtx C) D { return a.tile(gtx, roomLabel(v), 44) }, title, "On the relay "+ltr(label), p)}
	parts = append(parts, func(gtx C) D {
		state, col := roomStateText(v)
		return a.label(gtx, state, 13, col)
	})
	parts = append(parts, a.messages()...)
	if canEnter(v) || v.Sync == engine.RoomUnfinished {
		txt, _ := rowButton(v)
		parts = append(parts, func(gtx C) D { return a.buttonIcon(gtx, &p.enter, -1, txt, btnPrimary, 44, !busy) })
	}
	if v.Sync == engine.RoomInSync {
		can := v.State == engine.RoomConnected || v.State == engine.RoomHere
		parts = append(parts, func(gtx C) D {
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				layout.Rigid(func(gtx C) D { return a.buttonIcon(gtx, &p.invite, icLink, "Create invite", btnSecondary, 44, can) }),
				layout.Rigid(sp(6).Layout),
				layout.Rigid(func(gtx C) D {
					txt := "The invite is copied to your clipboard and never shown here, because it contains the relay's IP address. Send it privately."
					if !can {
						txt = "You can invite when the relay is connected."
					}
					return a.sub(gtx, txt)
				}),
			)
		})
	}

	var rows []W
	switch {
	case p.renaming:
		rows = append(rows, func(gtx C) D { return a.renameBox(gtx, &p.edit, &p.save, &p.cancel) })
	case v.Sync == engine.RoomInSync || v.Sync == engine.RoomGoneOnRelay:
		rows = append(rows, func(gtx C) D {
			return a.sheetAction(gtx, &p.rename, userAction{label: "Rename", icon: icEdit})
		})
	}
	switch {
	case v.First:
	case p.confirming:
		rows = append(rows, func(gtx C) D { return a.deleteQuestion(gtx, p, v, name, busy) })
	default:
		rows = append(rows, func(gtx C) D {
			return a.sheetAction(gtx, &p.del, userAction{label: "Delete room", icon: icDelete, danger: true})
		})
	}
	if len(rows) > 0 {
		parts = append(parts, func(gtx C) D { return a.sheetGroup(gtx, "", rows) })
	}
	if v.First {
		parts = append(parts, func(gtx C) D {
			return a.sub(gtx, "The first room cannot be deleted. You can lock it or remove its members inside it.")
		})
	}
	if v.Sync == engine.RoomInSync {
		parts = append(parts, func(gtx C) D { return a.sub(gtx, "Members, invites and rules of this room are managed inside it.") })
	}
	return column(gtx, parts)
}

// deleteQuestion is the second step of deleting a room. Delete is at the right,
// away from the row that opened the question.
func (a *App) deleteQuestion(gtx C, p *homeSheet, v engine.RoomView, name string, busy bool) D {
	question := "Delete this room?"
	if name != "" {
		question = "Delete " + name + "?"
	}
	return layout.UniformInset(12).Layout(gtx, func(gtx C) D {
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
			layout.Rigid(func(gtx C) D { return a.label(gtx, question, 14, colText, bold) }),
			layout.Rigid(sp(4).Layout),
			layout.Rigid(func(gtx C) D { return a.sub(gtx, deleteText(v)) }),
			layout.Rigid(sp(10).Layout),
			layout.Rigid(func(gtx C) D {
				gtx.Constraints.Min.X = gtx.Constraints.Max.X
				return layout.Flex{Spacing: layout.SpaceBetween}.Layout(gtx,
					layout.Rigid(func(gtx C) D { return a.button(gtx, &p.keep, "Keep it", btnGhost, 36) }),
					layout.Rigid(func(gtx C) D { return a.buttonIcon(gtx, &p.confirm, -1, "Delete", btnDeny, 36, !busy) }),
				)
			}),
		)
	})
}

func (a *App) relaySheetBody(gtx C, p *homeSheet, r engine.RelayView) D {
	views := a.roomsOf(r.ID)
	state, _ := relayState(views)
	parts := []W{a.sheetTop(func(gtx C) D { return a.iconBadge(gtx, icRouter, 44) }, ltr(r.Label), state, p)}
	parts = append(parts, a.messages()...)
	if p.row.mode != relayRowNormal {
		// The rename field, or the question before removing, as in Settings.
		parts = append(parts, func(gtx C) D {
			return panel(gtx, colPanel2, 12, 12, func(gtx C) D { return a.relayRowView(gtx, r, &p.row) })
		})
		return column(gtx, parts)
	}
	old := needsUpdate(views)
	rows := []W{func(gtx C) D {
		return a.sheetAction(gtx, &p.row.rename, userAction{label: "Rename", icon: icEdit})
	}}
	if !old {
		rows = append(rows, func(gtx C) D {
			return a.sheetAction(gtx, &p.newRoom, userAction{label: "New room here", icon: icAdd})
		})
	}
	if !r.Hosting {
		rows = append(rows, func(gtx C) D {
			return a.sheetAction(gtx, &p.row.remove, userAction{label: "Remove", icon: icDelete, danger: true})
		})
	}
	parts = append(parts, func(gtx C) D { return a.sheetGroup(gtx, "", rows) })
	if old {
		parts = append(parts, func(gtx C) D { return a.sub(gtx, "Update the relay to make new rooms on it.") })
	}
	if r.Hosting {
		parts = append(parts, func(gtx C) D { return a.sub(gtx, "You cannot remove the relay while you host on it.") })
	}
	return column(gtx, parts)
}
