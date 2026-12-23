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
	choose := func(set func(*fakeBackend), last string) *App {
		a := roomsApp(set, func(s *config.Settings) { s.HostOn, s.HostRoom = "r1", last })
		a.rl.flow.page = flowChoose
		return a
	}
	add("rooms-0-choice-three-rooms", 420, 900, choose(nil, hexID(gamesID)))
	add("rooms-0b-choice-eight-rooms-narrow", 340, 1500, choose(eight, hexID(gamesID)))
	add("rooms-0c-choice-one-room-each", 340, 1000, choose(func(f *fakeBackend) { delete(f.relayViews, "r1") }, ""))
	add("rooms-0d-choice-old-relay", 340, 1100, choose(func(f *fakeBackend) {
		f.relayViews = map[string][]engine.RoomView{
			"r1": {{Relay: "r1", Room: lobbyID, Name: "Home relay", First: true, State: engine.RoomNeedsUpdate}},
			"r2": {{Relay: "r2", Room: workID, Name: longRelayName, First: true, State: engine.RoomUnreachable}},
		}
		f.damaged = true
	}, ""))
	nr := choose(nil, "")
	b := nr.relayBlock("r1")
	b.adding = true
	b.name.SetText("Games")
	nr.errMsg = errNameTaken
	add("rooms-0e-choice-new-room", 340, 1100, nr)

	page := func(set func(*fakeBackend), room e2e.RoomID, mod func(*App)) *App {
		a := roomsApp(set, nil)
		a.openRoomPage("r1", room)
		if mod != nil {
			mod(a)
		}
		return a
	}
	add("rooms-1-room-page", 420, 800, page(nil, gamesID, nil))
	add("rooms-1b-room-page-first-narrow", 340, 800, page(nil, lobbyID, nil))
	add("rooms-1c-room-page-delete", 340, 900, page(func(f *fakeBackend) { f.relayViews["r1"][1].Name = longRoomName }, gamesID,
		func(a *App) { a.rl.flow.room.confirming = true }))
	add("rooms-1d-room-page-not-here", 340, 640, page(eight, e2e.RoomID{24}, func(a *App) { a.rl.flow.room.confirming = true }))
	add("rooms-1e-room-page-unreachable-rename", 340, 900, page(eight, workID, func(a *App) {
		a.rl.flow.room.renaming = true
		a.rl.flow.room.edit.SetText(longRoomName)
	}))
	add("rooms-1f-invite-dialog", 340, 640, page(func(f *fakeBackend) { f.relayViews["r1"][1].Name = longRoomName }, gamesID,
		func(a *App) {
			a.openInvite(inviteTarget{relay: "r1", room: gamesID, name: "\u200e" + longRoomName}, true, true)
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
