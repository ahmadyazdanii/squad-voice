package ui

import (
	"squadvoice/internal/config"
	"squadvoice/internal/e2e"
	"squadvoice/internal/engine"
)

// The screens of several rooms on one relay. Every name is made up.

const longRoomName = "Saturday board games and more"

func eightRooms() []engine.RoomView {
	v := threeRooms()
	v[1].Waiting = 2
	v[2].Name, v[2].State = longRoomName, engine.RoomUnreachable
	more := []engine.RoomView{
		{Name: "اتاق دوستان", State: engine.RoomConnected},
		{Name: "Movie night", State: engine.RoomDamaged},
		{Name: "Study", State: engine.RoomConnected, UndoPending: true},
		{Name: "Chess", Sync: engine.RoomUnfinished},
		{Sync: engine.RoomNotHere, Members: 2},
		{Name: "Old room", State: engine.RoomConnected, Sync: engine.RoomGoneOnRelay},
	}
	for i := range more {
		more[i].Relay, more[i].Room = "r1", e2e.RoomID{byte(20 + i)}
	}
	return append(v, more...)[:9]
}

func roomScreens() []scenario {
	var out []scenario
	add := func(name string, w, h int, a *App) { out = append(out, scenario{name: name, w: w, h: h, app: a}) }
	eight := func(f *fakeBackend) { f.relayViews["r1"] = eightRooms() }
	waiting := func(f *fakeBackend) {
		r := ask(gamesID, "Games", 1, "Bob")
		r.DuplicateName = true
		f.reqs = []engine.JoinRequest{r, ask(workID, "Work", 2, "Sara")}
	}
	home := func(set func(*fakeBackend), last string) *App {
		return roomsApp(set, func(s *config.Settings) { s.HostOn, s.HostRoom = "r1", last })
	}
	add("rooms-0-home-three-rooms", 420, 720, home(func(f *fakeBackend) { f.relayViews["r1"][2].Waiting = 1 }, hexID(gamesID)))
	add("rooms-0b-home-eight-rooms-narrow", 340, 1150, home(eight, hexID(gamesID)))
	add("rooms-0f-home-wide", 900, 720, home(eight, hexID(gamesID)))
	add("rooms-0g-home-wide-request", 900, 800, roomsApp(waiting, func(s *config.Settings) { s.HostOn, s.HostRoom = "r1", hexID(gamesID) }))
	add("rooms-0h-first-start", 420, 640, newShotApp(&fakeBackend{}))
	add("rooms-0i-first-start-narrow", 340, 640, newShotApp(&fakeBackend{}))
	add("rooms-0c-home-one-room-each-narrow", 340, 640, home(func(f *fakeBackend) { delete(f.relayViews, "r1") }, ""))
	add("rooms-0d-home-old-and-unreachable", 340, 900, home(func(f *fakeBackend) {
		f.relayViews = map[string][]engine.RoomView{
			"r1": {{Relay: "r1", Room: lobbyID, Name: "Home relay", First: true, State: engine.RoomNeedsUpdate}},
			"r2": {{Relay: "r2", Room: workID, Name: longRelayName, First: true, State: engine.RoomUnreachable}},
		}
		f.damaged = true
	}, ""))
	nr := home(nil, "")
	nr.openNewRoom("r1")
	nr.rl.flow.newRoom.name.SetText("Games")
	nr.errMsg = errNameTaken
	add("rooms-0e-new-room-name-taken", 340, 720, nr)

	sheet := func(set func(*fakeBackend), room e2e.RoomID, mod func(*App)) *App {
		a := roomsApp(set, nil)
		a.openRoomSheet("r1", room)
		if mod != nil {
			mod(a)
		}
		return a
	}
	add("rooms-1-room-sheet", 420, 720, sheet(nil, gamesID, nil))
	add("rooms-1b-room-sheet-first-narrow", 340, 640, sheet(nil, lobbyID, nil))
	add("rooms-1c-room-sheet-delete", 340, 640, sheet(func(f *fakeBackend) { f.relayViews["r1"][1].Name = longRoomName }, gamesID,
		func(a *App) { a.home.sheet.confirming = true }))
	add("rooms-1d-room-sheet-not-here", 340, 640, sheet(eight, e2e.RoomID{24}, func(a *App) { a.home.sheet.confirming = true }))
	add("rooms-1e-room-sheet-unreachable-rename", 340, 720, sheet(eight, workID, func(a *App) {
		a.home.sheet.renaming = true
		a.home.sheet.edit.SetText(longRoomName)
	}))
	add("rooms-1f-invite-dialog", 340, 640, sheet(func(f *fakeBackend) { f.relayViews["r1"][1].Name = longRoomName }, gamesID,
		func(a *App) {
			a.openInvite(inviteTarget{relay: "r1", room: gamesID, name: "\u200e" + longRoomName}, true, true)
		}))
	relaySheet := func(relay string, mod func(*homeSheet)) *App {
		a := roomsApp(nil, nil)
		a.openRelaySheet(relay)
		if mod != nil {
			mod(a.home.sheet)
		}
		return a
	}
	add("rooms-1g-relay-sheet", 420, 640, relaySheet("r1", nil))
	add("rooms-1h-relay-sheet-remove-narrow", 340, 640, relaySheet("r1", func(p *homeSheet) { p.row.mode = relayRowConfirming }))
	add("rooms-1i-relay-sheet-rename-narrow", 340, 640, relaySheet("r2", func(p *homeSheet) {
		p.row.mode = relayRowRenaming
		p.row.edit.SetText(longRelayName)
	}))

	add("rooms-2-home-request", 420, 800, roomsApp(waiting, func(s *config.Settings) { s.HostOn, s.HostRoom = "r1", hexID(gamesID) }))
	add("rooms-2b-home-request-long-rtl-narrow", 340, 800, roomsApp(func(f *fakeBackend) {
		f.relayViews["r1"][1].Name = "اتاق بازی آخر هفته"
		f.reqs = []engine.JoinRequest{ask(gamesID, "اتاق بازی آخر هفته", 1, "علی رضایی")}
	}, nil))
	add("rooms-2c-home-gone-room", 340, 700, roomsApp(nil, func(s *config.Settings) { s.HostOn, s.HostRoom = "r1", "00" }))
	busy := roomsApp(waiting, nil)
	r := ask(gamesID, "Games", 1, "Bob")
	busy.reqUI.busy = []busyRequest{{req: r}}
	busy.reqUI.failed = []*failedRequest{{req: ask(workID, longRoomName, 9, "Nima"), msg: engine.ErrNoReceipt.Error()}}
	add("rooms-2d-home-request-busy-narrow", 340, 1000, busy)

	// In a room on a relay: the card of this room, and one from outside.
	sn := relayHostSnap(true, "")
	sn.Host.Pending = docHostView().Pending
	in := newShotApp(&fakeBackend{snap: sn})
	appFB(in).relays = fakeRelays()
	views := threeRooms()
	views[0].Here, views[0].State = true, engine.RoomHere
	appFB(in).relayViews = map[string][]engine.RoomView{"r1": views}
	appFB(in).reqs = []engine.JoinRequest{ask(gamesID, "Games", 1, "Bob")}
	in.refreshData()
	add("rooms-3-room-with-requests", 340, 700, in)

	// Settings, Hosting: removing a relay with several rooms.
	st := settingsApp(pageHosting, func(s *engine.Snapshot) { *s = engine.Snapshot{} }, func(a *App) {
		appFB(a).relays = fakeRelays()
		appFB(a).relayViews = map[string][]engine.RoomView{"r1": threeRooms()}
		a.refreshData()
		a.relayRow("r1").mode = relayRowConfirming
	})
	add("rooms-4-settings-remove-relay", 340, 1500, st)
	return out
}
