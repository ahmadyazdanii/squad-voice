package ui

import (
	"encoding/hex"
	"slices"
	"sync"

	"gioui.org/layout"

	"squadvoice/internal/client"
	"squadvoice/internal/config"
	"squadvoice/internal/e2e"
	"squadvoice/internal/engine"
	"squadvoice/internal/proto"
)

// The rooms of the owner's relays (docs/14, 14.6): what the UI knows of them,
// their state in words and what their buttons do. A room is always named by its
// relay and its ID together. home.go draws their cards, roomsheet.go the sheet
// of one room.

// roomData is what the UI keeps of the engine's rooms: reading it touches the
// disk, so it is read when the engine changes and not for every frame. The
// fields are guarded by App.mu.
type roomData struct {
	load    sync.Mutex // one reading at a time, so that an older one never wins
	relays  []engine.RelayView
	saved   []client.Room // the rooms of friends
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
	relays, saved := a.be.Relays(), a.be.Rooms()
	for _, r := range relays {
		labels[r.ID] = r.Label
		if v, err := a.be.RelayRooms(r.ID); err == nil {
			rooms[r.ID] = v
		}
	}
	reqs, damaged := a.be.Requests(), a.be.RelaysDamaged()
	a.mu.Lock()
	d.relays, d.saved, d.rooms, d.labels, d.reqs, d.damaged = relays, saved, rooms, labels, reqs, damaged
	a.mu.Unlock()
}

// relayList and savedRooms are the lists as last read.
func (a *App) relayList() []engine.RelayView {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.data.relays
}

func (a *App) savedRooms() []client.Room {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.data.saved
}

func (a *App) findRelay(id string) (engine.RelayView, bool) {
	for _, r := range a.relayList() {
		if r.ID == id {
			return r, true
		}
	}
	return engine.RelayView{}, false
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

// shortState is what a room's row on the home screen says; the sheet has the
// full sentence (roomStateText). last marks the remembered room, which says so
// when there is nothing more important.
func shortState(v engine.RoomView, last bool) (string, colorNRGBA) {
	switch {
	case v.Sync == engine.RoomNotHere:
		return "Not on this PC", colWarn
	case v.Sync == engine.RoomGoneOnRelay:
		return "Gone from the relay", colWarn
	case v.Sync == engine.RoomUnfinished:
		return "Not finished", colWarn
	case v.State == engine.RoomDamaged:
		return "Files cannot be used", colBad
	case v.State == engine.RoomNeedsUpdate:
		return "Needs an update", colWarn
	case v.State == engine.RoomUnreachable:
		return "No answer", colWarn
	case v.UndoPending:
		return "Approval not undone yet", colWarn
	case v.State == engine.RoomConnecting:
		return "Connecting…", colSub
	case v.State == engine.RoomHere:
		return "You are in it", colSub
	case v.Waiting > 0:
		return strconvI(v.Waiting) + " waiting to join", colWarn
	case last:
		return "Last used", colAccent
	}
	return "", colSub // nothing to tell
}

// relayState is the connection to a relay in words, as far as the states of its
// rooms show it. It never says Connected without a room that shows it.
func relayState(views []engine.RoomView) (string, colorNRGBA) {
	has := func(states ...engine.RoomState) bool {
		return slices.ContainsFunc(views, func(v engine.RoomView) bool { return slices.Contains(states, v.State) })
	}
	switch {
	case has(engine.RoomNeedsUpdate):
		return "Needs an update", colWarn
	case has(engine.RoomConnected, engine.RoomHere):
		return "Connected", colGood
	case has(engine.RoomUnreachable):
		return "Does not answer", colWarn
	case has(engine.RoomConnecting):
		return "Connecting…", colSub
	}
	return "Saved", colDim
}

// needsUpdate reports whether the relay cannot manage rooms for this PC.
func needsUpdate(views []engine.RoomView) bool {
	return slices.ContainsFunc(views, func(v engine.RoomView) bool { return v.State == engine.RoomNeedsUpdate })
}

// canEnter reports whether the room can be entered.
func canEnter(v engine.RoomView) bool {
	return v.Sync == engine.RoomInSync && (v.First || v.State != engine.RoomDamaged)
}

// rowButton is the button of a room's row.
func rowButton(v engine.RoomView) (txt string, enabled bool) {
	switch v.Sync {
	case engine.RoomUnfinished:
		return "Finish", true
	case engine.RoomNotHere, engine.RoomGoneOnRelay:
		return "Delete", true
	}
	return "Enter", canEnter(v)
}

// ---- actions ------------------------------------------------------------------

type roomKey struct {
	relay string
	room  e2e.RoomID
}

// actRoom is the button of a room's row.
func (a *App) actRoom(v engine.RoomView) {
	switch {
	case v.Sync == engine.RoomNotHere || v.Sync == engine.RoomGoneOnRelay:
		a.openRoomSheet(v.Relay, v.Room)
		a.home.sheet.ask()
	case v.Sync == engine.RoomUnfinished:
		a.createRoom(v.Relay, v.Name)
	default:
		a.enterRoom(v)
	}
}

// createRoom makes (or finishes) a room; the next frame of the home screen then
// opens its sheet.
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

// deleteRoom deletes the room of the sheet.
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

// busyBanner says what is under way on the screens about where the room lives.
func (a *App) busyBanner(busy bool) []W {
	if !busy {
		return nil
	}
	text := a.rl.flow.busyText
	return []W{func(gtx C) D {
		return layout.Inset{Bottom: cardGap}.Layout(gtx, func(gtx C) D { return a.banner(gtx, icInfo, colAccent, text) })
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
