package ui

import (
	"encoding/hex"
	"slices"
	"strings"
	"sync"

	"gioui.org/layout"
	"gioui.org/widget"

	"squadvoice/internal/config"
	"squadvoice/internal/e2e"
	"squadvoice/internal/engine"
	"squadvoice/internal/proto"
)

// The rooms of the owner's relays (docs/14, 14.6): their rows in "Where should
// the room live?" and the page of one room. A room is always named by its relay
// and its ID together.

// roomData is what the UI keeps of the engine's rooms: reading it touches the
// disk, so it is read when the engine changes and not for every frame. The
// fields are guarded by App.mu.
type roomData struct {
	load    sync.Mutex // one reading at a time, so that an older one never wins
	rooms   map[string][]engine.RoomView
	labels  map[string]string // of the relays
	reqs    []engine.JoinRequest
	damaged bool // the list of relays was set aside
}

// refreshData reads the rooms and requests again. It must not run on the UI
// goroutine while a window is open.
func (a *App) refreshData() {
	d := &a.data
	d.load.Lock()
	defer d.load.Unlock()
	rooms, labels := map[string][]engine.RoomView{}, map[string]string{}
	for _, r := range a.be.Relays() {
		labels[r.ID] = r.Label
		if v, err := a.be.RelayRooms(r.ID); err == nil {
			rooms[r.ID] = v
		}
	}
	reqs, damaged := a.be.Requests(), a.be.RelaysDamaged()
	a.mu.Lock()
	d.rooms, d.labels, d.reqs, d.damaged = rooms, labels, reqs, damaged
	a.mu.Unlock()
}

func (a *App) roomsOf(relay string) []engine.RoomView {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.data.rooms[relay]
}

func (a *App) requests() []engine.JoinRequest {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.data.reqs
}

func (a *App) findRoom(relay string, room e2e.RoomID) (engine.RoomView, bool) {
	for _, v := range a.roomsOf(relay) {
		if v.Room == room {
			return v, true
		}
	}
	return engine.RoomView{}, false
}

// hereRoom is the relay room the owner is in.
func (a *App) hereRoom() (engine.RoomView, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, list := range a.data.rooms {
		for _, v := range list {
			if v.Here {
				return v, true
			}
		}
	}
	return engine.RoomView{}, false
}

// severalRooms reports whether some relay has more than one room.
func (a *App) severalRooms() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, list := range a.data.rooms {
		if len(list) > 1 {
			return true
		}
	}
	return false
}

// roomLabel is the name a room is listed by.
func roomLabel(v engine.RoomView) string {
	if v.Name == "" {
		return "Room " + hex.EncodeToString(v.Room[:2])
	}
	return ltr(v.Name)
}

// displayName tells a room apart from others of the same name: by the relay, or
// as the first room of its relay.
func (a *App) displayName(relay string, room e2e.RoomID, name string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	same, elsewhere, first := false, false, false
	key := proto.NameKey(name)
	for id, list := range a.data.rooms {
		for _, v := range list {
			switch {
			case id == relay && v.Room == room:
				first = v.First
			case v.Name == "" || proto.NameKey(v.Name) != key:
			case id == relay:
				same = true
			default:
				elsewhere = true
			}
		}
	}
	out := ltr(name)
	if same && first {
		out += " (first room)"
	}
	if elsewhere {
		out += " (" + ltr(a.data.labels[relay]) + ")"
	}
	return out
}

// nameOf is the name of a room as questions and messages say it.
func (a *App) nameOf(v engine.RoomView) string {
	if v.Name == "" {
		return roomLabel(v)
	}
	return a.displayName(v.Relay, v.Room, v.Name)
}

// nameTaken reports whether another room of the relay goes by name. A creation
// that did not finish does not count: the same name finishes it.
func (a *App) nameTaken(relay string, self e2e.RoomID, name string) bool {
	key := proto.NameKey(proto.SanitizeText(name, proto.MaxNameBytes))
	return slices.ContainsFunc(a.roomsOf(relay), func(v engine.RoomView) bool {
		return v.Room != self && v.Name != "" && v.Sync != engine.RoomUnfinished && proto.NameKey(v.Name) == key
	})
}

const errNameTaken = "You already have a room with that name on this relay. Choose another name."

// ---- the remembered room ------------------------------------------------------

// roomSetting is how the settings keep a room of a relay: the first room as
// nothing, as before there were several.
func roomSetting(v engine.RoomView) string {
	if v.First {
		return ""
	}
	return hex.EncodeToString(v.Room[:])
}

// lastRoom is the remembered room of the relay. ok is false when it is gone:
// then no other room is entered in its place.
func (a *App) lastRoom(s config.Settings, relay string) (v engine.RoomView, ok bool) {
	for _, v := range a.roomsOf(relay) {
		if roomSetting(v) == s.HostRoom {
			return v, v.Sync == engine.RoomInSync
		}
	}
	return engine.RoomView{}, s.HostRoom == ""
}

// enterRoom hosts a room of a relay and remembers it.
func (a *App) enterRoom(v engine.RoomView) {
	a.startHost(v.Relay, roomSetting(v), v.Room)
}

// ---- states -------------------------------------------------------------------

// roomState is the one sentence about a room, and its colour.
func roomStateText(v engine.RoomView) (string, colorNRGBA) {
	switch {
	case v.Sync == engine.RoomNotHere:
		return "The relay has this room, but this PC does not. You can only delete it.", colWarn
	case v.Sync == engine.RoomGoneOnRelay:
		return "The relay no longer has this room. Delete it to remove it from this PC.", colWarn
	case v.Sync == engine.RoomUnfinished:
		return "This room is not finished. Press Finish.", colWarn
	case v.State == engine.RoomDamaged && v.First:
		return "The room's files on this PC cannot be used. Enter it to see which file.", colBad
	case v.State == engine.RoomDamaged:
		return "The room's files on this PC cannot be used. Delete it and make a new room.", colBad
	case v.State == engine.RoomNeedsUpdate:
		return "The relay needs an update to manage rooms, or it no longer knows this PC as its owner. Update the relay.", colWarn
	case v.State == engine.RoomUnreachable:
		return "The relay does not answer. Check your connection and the server.", colWarn
	case v.UndoPending:
		return "A failed approval is not undone on the relay yet. Stay online and it is retried.", colWarn
	case v.State == engine.RoomConnecting:
		return "Connecting…", colSub
	case v.State == engine.RoomHere:
		return "You are in it", colSub
	case v.Waiting > 0:
		return strconvI(v.Waiting) + " waiting to join", colWarn
	}
	return "Ready", colSub
}

// canEnter reports whether the room can be entered.
func canEnter(v engine.RoomView) bool {
	return v.Sync == engine.RoomInSync && (v.First || v.State != engine.RoomDamaged)
}

// ---- the rows of a relay in the host choice ------------------------------------

type roomKey struct {
	relay string
	room  e2e.RoomID
}

type roomRowUI struct{ act, open widget.Clickable }

type relayBlockUI struct {
	enter, options, newRoom, create, cancel widget.Clickable
	name                                    widget.Editor
	adding                                  bool
}

func (a *App) relayBlock(id string) *relayBlockUI {
	b := a.rl.flow.here[id]
	if b == nil {
		b = &relayBlockUI{}
		b.name.SingleLine, b.name.Submit, b.name.MaxLen = true, true, proto.MaxNameBytes
		a.rl.flow.here[id] = b
	}
	return b
}

func (a *App) roomRow(v engine.RoomView) *roomRowUI {
	k := roomKey{v.Relay, v.Room}
	r := a.rl.flow.rooms[k]
	if r == nil {
		r = &roomRowUI{}
		a.rl.flow.rooms[k] = r
	}
	return r
}

// actRoom is the button of a room's row.
func (a *App) actRoom(v engine.RoomView) {
	switch {
	case v.Sync == engine.RoomNotHere || v.Sync == engine.RoomGoneOnRelay:
		a.openRoomPage(v.Relay, v.Room)
		a.rl.flow.room.confirming = true
	case v.Sync == engine.RoomUnfinished:
		a.createRoom(v.Relay, v.Name)
	default:
		a.enterRoom(v)
	}
}

// createRoom makes (or finishes) a room, then opens its page.
func (a *App) createRoom(relay, name string) {
	a.startWork("Creating the room…", func() error {
		room, err := a.be.CreateRoom(relay, name)
		a.refreshData()
		if err == nil {
			a.mu.Lock()
			a.rl.flow.created = &roomKey{relay, room}
			a.mu.Unlock()
		}
		return err
	})
}

// startWork is run with the text of the banner that shows meanwhile.
func (a *App) startWork(text string, f func() error) {
	if a.isBusy() {
		return
	}
	a.rl.flow.busyText = text
	a.run(f, nil)
}

// submitNewRoom creates a room with the name typed for the relay.
func (a *App) submitNewRoom(relay string) {
	b := a.relayBlock(relay)
	name := strings.TrimSpace(b.name.Text())
	switch {
	case name == "" || a.isBusy():
		return
	case a.nameTaken(relay, e2e.RoomID{}, name):
		a.setErr(errNameTaken)
		return
	}
	b.adding = false
	b.name.SetText("")
	a.createRoom(relay, name)
}

// relayInput handles the clicks of the relays in the host choice.
func (a *App) relayInput(gtx C, relays []engine.RelayView) {
	for _, r := range relays {
		b := a.relayBlock(r.ID)
		views := a.roomsOf(r.ID)
		if b.enter.Clicked(gtx) {
			if len(views) == 1 {
				a.enterRoom(views[0])
			} else {
				a.startHost(r.ID, "", e2e.RoomID{})
			}
		}
		if b.options.Clicked(gtx) && len(views) == 1 {
			a.openRoomPage(r.ID, views[0].Room)
		}
		if b.newRoom.Clicked(gtx) {
			b.adding = true
			a.setErr("")
		}
		if b.cancel.Clicked(gtx) {
			b.adding = false
			b.name.SetText("")
			a.setErr("")
		}
		submit := false
		for {
			ev, ok := b.name.Update(gtx)
			if !ok {
				break
			}
			if _, sub := ev.(widget.SubmitEvent); sub {
				submit = true
			}
		}
		if b.create.Clicked(gtx) || submit {
			a.submitNewRoom(r.ID)
		}
		if len(views) < 2 {
			continue
		}
		for _, v := range views {
			row := a.roomRow(v)
			if row.act.Clicked(gtx) && !a.isBusy() {
				a.actRoom(v)
			}
			if row.open.Clicked(gtx) {
				a.openRoomPage(v.Relay, v.Room)
			}
		}
	}
}

// relayRooms is one relay in the host choice: as simple as one row while it has
// only the first room.
func (a *App) relayRooms(gtx C, r engine.RelayView, views []engine.RoomView, last string, s config.Settings, busy bool) D {
	b := a.relayBlock(r.ID)
	isLast := r.ID == last
	if len(views) < 2 {
		state, col := "Saved", colSub
		if r.Hosting {
			state = "Hosting now"
		}
		update := false
		if len(views) == 1 {
			v := views[0]
			if v.State >= engine.RoomConnecting && v.State != engine.RoomConnected || v.UndoPending || v.Waiting > 0 {
				state, col = roomStateText(v)
			}
			if v.Name != "" && v.Name != r.Label {
				state = "Room " + ltr(v.Name) + ". " + state
			}
			update = v.State == engine.RoomNeedsUpdate
		}
		kind := btnSecondary
		if isLast {
			kind = btnPrimary
		}
		return panel(gtx, colPanel2, 10, 10, func(gtx C) D {
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				layout.Rigid(func(gtx C) D {
					return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
						layout.Flexed(1, func(gtx C) D {
							return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
								layout.Rigid(func(gtx C) D { return a.label(gtx, ltr(r.Label), 14, colText, bold, oneLine) }),
								layout.Rigid(func(gtx C) D { return a.label(gtx, state, 12.5, col) }),
							)
						}),
						layout.Rigid(spx(8).Layout),
						layout.Rigid(func(gtx C) D { return a.buttonIcon(gtx, &b.enter, -1, "Host here", kind, 38, !busy) }),
					)
				}),
				layout.Rigid(func(gtx C) D {
					if len(views) == 0 {
						return D{}
					}
					return a.newRoomRow(gtx, b, busy, !update, true)
				}),
			)
		})
	}
	return panel(gtx, colPanel2, 10, 10, func(gtx C) D {
		kids := []layout.FlexChild{
			layout.Rigid(func(gtx C) D { return a.label(gtx, "Relay "+ltr(r.Label), 12.5, colSub, oneLine) }),
		}
		for _, v := range views {
			used := isLast && roomSetting(v) == s.HostRoom
			kids = append(kids,
				layout.Rigid(sp(8).Layout),
				layout.Rigid(func(gtx C) D { return hline(gtx, colLine) }),
				layout.Rigid(sp(8).Layout),
				layout.Rigid(func(gtx C) D { return a.roomRowView(gtx, v, used, busy) }),
			)
		}
		kids = append(kids, layout.Rigid(func(gtx C) D { return a.newRoomRow(gtx, b, busy, views[0].State != engine.RoomNeedsUpdate, false) }))
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx, kids...)
	})
}

func (a *App) roomRowView(gtx C, v engine.RoomView, last, busy bool) D {
	row := a.roomRow(v)
	state, col := roomStateText(v)
	if last {
		state = "Last used. " + state
	}
	txt, kind, enabled := "Enter", btnSecondary, canEnter(v)
	switch v.Sync {
	case engine.RoomUnfinished:
		txt, enabled = "Finish", true
	case engine.RoomNotHere, engine.RoomGoneOnRelay:
		txt, enabled = "Delete", true
	}
	if last && txt == "Enter" {
		kind = btnPrimary
	}
	return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
		layout.Flexed(1, func(gtx C) D {
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				// Never cut: two names may differ only at the end.
				layout.Rigid(func(gtx C) D { return a.label(gtx, roomLabel(v), 14, colText, bold) }),
				layout.Rigid(func(gtx C) D { return a.label(gtx, state, 12.5, col) }),
			)
		}),
		layout.Rigid(spx(8).Layout),
		layout.Rigid(func(gtx C) D { return a.buttonIcon(gtx, &row.act, -1, txt, kind, 36, enabled && !busy) }),
		layout.Rigid(func(gtx C) D {
			if v.Sync == engine.RoomNotHere {
				return D{}
			}
			return a.iconButton(gtx, &row.open, icChevronRight, colSub, 32)
		}),
	)
}

// newRoomRow is the New room button, or the field for the name.
func (a *App) newRoomRow(gtx C, b *relayBlockUI, busy, can, options bool) D {
	return layout.Inset{Top: 8}.Layout(gtx, func(gtx C) D {
		if !b.adding {
			return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
				layout.Rigid(func(gtx C) D { return a.buttonIcon(gtx, &b.newRoom, icAdd, "New room", btnGhost, 34, can && !busy) }),
				layout.Flexed(1, func(gtx C) D { return D{Size: gtx.Constraints.Min} }),
				layout.Rigid(func(gtx C) D {
					if !options {
						return D{}
					}
					return a.button(gtx, &b.options, "Room options", btnGhost, 34)
				}),
			)
		}
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
			layout.Rigid(func(gtx C) D { return a.field(gtx, &b.name, "Name of the new room") }),
			layout.Rigid(sp(4).Layout),
			layout.Rigid(func(gtx C) D { return a.sub(gtx, "The people in the room see this name. The relay does not.") }),
			layout.Rigid(sp(8).Layout),
			layout.Rigid(func(gtx C) D {
				return layout.Flex{}.Layout(gtx,
					layout.Rigid(func(gtx C) D {
						return a.buttonIcon(gtx, &b.create, -1, "Create", btnPrimary, 36, !busy && strings.TrimSpace(b.name.Text()) != "")
					}),
					layout.Rigid(spx(8).Layout),
					layout.Rigid(func(gtx C) D { return a.button(gtx, &b.cancel, "Cancel", btnGhost, 36) }),
				)
			}),
		)
	})
}

// ---- the page of one room ------------------------------------------------------

// roomPage is made anew for each room, so that no click or typed name carries
// over to another one.
type roomPage struct {
	relay                string
	room                 e2e.RoomID
	list                 layout.List
	back, enter, invite  widget.Clickable
	rename, save, cancel widget.Clickable
	del, confirm, keep   widget.Clickable
	edit                 widget.Editor
	renaming, confirming bool
}

func (a *App) openRoomPage(relay string, room e2e.RoomID) {
	p := &roomPage{relay: relay, room: room}
	p.list.Axis = layout.Vertical
	p.edit.SingleLine, p.edit.Submit, p.edit.MaxLen = true, true, proto.MaxNameBytes
	a.setErr("")
	a.rl.flow.room, a.rl.flow.page = p, flowRoom
}

// deleteRoom deletes the room of the page and goes back.
func (a *App) deleteRoom(v engine.RoomView) {
	name := a.nameOf(v)
	a.startWork("Deleting the room…", func() error {
		err := a.be.DeleteRoom(v.Relay, v.Room)
		a.refreshData()
		if err == nil {
			a.mu.Lock()
			a.rl.flow.deleted = name
			a.mu.Unlock()
		}
		return err
	})
}

// deleteText is what the question before deleting says.
func deleteText(v engine.RoomView) string {
	who := "Nobody is remembered in it. Anyone let in once loses access."
	switch {
	case v.Sync == engine.RoomGoneOnRelay:
		return "The relay no longer has it. This removes what this PC keeps about it."
	case v.Members == 1:
		who = "1 person loses access, and so does anyone let in once."
	case v.Members > 1:
		who = strconvI(v.Members) + " people lose access, and so does anyone let in once."
	}
	return who + " This cannot be undone."
}

func (a *App) layoutRoomPage(gtx C, snap engine.Snapshot, s config.Settings) D {
	f := &a.rl.flow
	p := f.room
	a.mu.Lock()
	gone := f.deleted != ""
	a.mu.Unlock()
	if gone {
		return a.layoutHostChoice(gtx, snap, s)
	}
	v, ok := a.findRoom(p.relay, p.room)
	// The question before deleting closes first.
	esc := a.escapePressed(gtx)
	if p.back.Clicked(gtx) || esc && !p.confirming && !p.renaming || !ok {
		a.setErr("")
		f.page, f.room = flowChoose, nil
		return a.layoutHostChoice(gtx, snap, s)
	}
	if esc {
		p.confirming, p.renaming = false, false
	}
	busy := a.isBusy()
	if p.enter.Clicked(gtx) && !busy {
		a.actRoom(v)
	}
	if p.invite.Clicked(gtx) && v.Sync == engine.RoomInSync {
		a.openInvite(inviteTarget{relay: v.Relay, room: v.Room, name: a.nameOf(v)}, true, true)
	}
	if p.rename.Clicked(gtx) {
		p.renaming = true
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
		p.confirming = true
		a.setErr("")
	}
	if p.keep.Clicked(gtx) {
		p.confirming = false
	}
	if p.confirm.Clicked(gtx) && p.confirming && !v.First && !busy {
		p.confirming = false
		a.deleteRoom(v)
		busy = true
	}

	a.mu.Lock()
	label := a.data.labels[p.relay]
	a.mu.Unlock()
	name := a.nameOf(v)
	if v.Sync == engine.RoomNotHere {
		name = "Room not on this PC"
	}

	items := a.errBanner()
	items = append(items, a.busyBanner(busy)...)
	items = append(items, a.requestCards(gtx, snap)...)
	items = append(items, a.section("On the relay "+ltr(label), func(gtx C) D {
		state, col := roomStateText(v)
		kids := []layout.FlexChild{layout.Rigid(func(gtx C) D { return a.label(gtx, state, 13, col) })}
		if canEnter(v) || v.Sync == engine.RoomUnfinished {
			txt := "Enter"
			if v.Sync == engine.RoomUnfinished {
				txt = "Finish"
			}
			kids = append(kids, layout.Rigid(sp(10).Layout), layout.Rigid(func(gtx C) D {
				gtx.Constraints.Min.X = gtx.Constraints.Max.X
				return a.buttonIcon(gtx, &p.enter, -1, txt, btnPrimary, 44, !busy)
			}))
		}
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx, kids...)
	}))
	if v.Sync == engine.RoomInSync {
		can := v.State == engine.RoomConnected || v.State == engine.RoomHere
		items = append(items, a.section("Invite friends", func(gtx C) D {
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				layout.Rigid(func(gtx C) D {
					return a.sub(gtx, "The invite is copied to your clipboard and never shown here, because it contains the relay's IP address. Send it privately.")
				}),
				layout.Rigid(sp(10).Layout),
				layout.Rigid(func(gtx C) D { return a.label(gtx, "Invite to "+name, 13.5, colText, bold) }),
				layout.Rigid(sp(6).Layout),
				layout.Rigid(func(gtx C) D {
					gtx.Constraints.Min.X = gtx.Constraints.Max.X
					return a.buttonIcon(gtx, &p.invite, icLink, "Create invite", btnSecondary, 44, can)
				}),
				layout.Rigid(func(gtx C) D {
					if can {
						return D{}
					}
					return layout.Inset{Top: 6}.Layout(gtx, func(gtx C) D { return a.sub(gtx, "You can invite when the relay is connected.") })
				}),
			)
		}))
		items = append(items, func(gtx C) D {
			return layout.Inset{Bottom: 10}.Layout(gtx, func(gtx C) D {
				return a.sub(gtx, "Members, invites and rules of this room are managed inside it.")
			})
		})
	}
	if v.Sync == engine.RoomInSync || v.Sync == engine.RoomGoneOnRelay {
		items = append(items, a.section("Name", func(gtx C) D {
			if !p.renaming {
				return layout.Flex{Alignment: layout.Middle}.Layout(gtx,
					layout.Flexed(1, func(gtx C) D { return a.label(gtx, roomLabel(v), 14, colText) }),
					layout.Rigid(spx(8).Layout),
					layout.Rigid(func(gtx C) D { return a.button(gtx, &p.rename, "Rename", btnGhost, 34) }),
				)
			}
			return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
				layout.Rigid(func(gtx C) D { return a.field(gtx, &p.edit, "Name") }),
				layout.Rigid(sp(8).Layout),
				layout.Rigid(func(gtx C) D {
					return layout.Flex{}.Layout(gtx,
						layout.Rigid(func(gtx C) D { return a.button(gtx, &p.save, "Save", btnPrimary, 36) }),
						layout.Rigid(spx(8).Layout),
						layout.Rigid(func(gtx C) D { return a.button(gtx, &p.cancel, "Cancel", btnGhost, 36) }),
					)
				}),
			)
		}))
	}
	items = append(items, a.section("Delete", func(gtx C) D {
		if v.First {
			return a.sub(gtx, "The first room cannot be deleted. You can lock it or remove its members inside it.")
		}
		if !p.confirming {
			return a.buttonIcon(gtx, &p.del, icDelete, "Delete room", btnGhost, 36, !busy)
		}
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
			layout.Rigid(func(gtx C) D {
				question := "Delete " + name + "?"
				if v.Sync == engine.RoomNotHere {
					question = "Delete this room?"
				}
				return a.label(gtx, question, 14, colText, bold)
			}),
			layout.Rigid(sp(4).Layout),
			layout.Rigid(func(gtx C) D { return a.sub(gtx, deleteText(v)) }),
			layout.Rigid(sp(8).Layout),
			layout.Rigid(func(gtx C) D {
				return layout.Flex{}.Layout(gtx,
					layout.Rigid(func(gtx C) D { return a.buttonIcon(gtx, &p.confirm, -1, "Delete", btnDeny, 36, !busy) }),
					layout.Rigid(spx(8).Layout),
					layout.Rigid(func(gtx C) D { return a.button(gtx, &p.keep, "Keep it", btnGhost, 36) }),
				)
			}),
		)
	}))
	title := roomLabel(v)
	if v.Sync == engine.RoomNotHere {
		title = name
	}
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(func(gtx C) D { return a.pageTop(gtx, &p.back, title) }),
		layout.Flexed(1, func(gtx C) D { return a.scrollWith(gtx, &p.list, items) }),
	)
}

// busyBanner says what is under way on the pages about where the room lives.
func (a *App) busyBanner(busy bool) []W {
	if !busy {
		return nil
	}
	text := a.rl.flow.busyText
	return []W{func(gtx C) D {
		return layout.Inset{Bottom: 10}.Layout(gtx, func(gtx C) D { return a.banner(gtx, icInfo, colAccent, text) })
	}}
}

// relaysDamagedText says what happened to the list of relays, or "".
func (a *App) relaysDamagedText() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.data.damaged {
		return ""
	}
	return "Your list of relays was damaged, and a copy was kept as relays.json.bak. Add your relay again."
}
