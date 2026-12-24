package ui

import (
	"encoding/hex"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"gioui.org/io/input"

	"squadvoice/internal/config"
	"squadvoice/internal/e2e"
	"squadvoice/internal/engine"
)

// Several rooms of one relay. What matters most: nothing shows or acts on
// another room than the one meant. All names are made up.

var (
	lobbyID = fakeRoomID("r1")
	gamesID = e2e.RoomID{2}
	workID  = e2e.RoomID{3}
)

func threeRooms() []engine.RoomView {
	return []engine.RoomView{
		{Relay: "r1", Room: lobbyID, Name: "Lobby", First: true, State: engine.RoomConnected},
		{Relay: "r1", Room: gamesID, Name: "Games", State: engine.RoomConnected, Members: 3},
		{Relay: "r1", Room: workID, Name: "Work", State: engine.RoomConnected, Members: 1},
	}
}

// roomsApp is an app on the home screen whose first relay has three rooms.
func roomsApp(set func(*fakeBackend), cfg func(*config.Settings)) *App {
	a := relayApp(fakeRelays(), cfg)
	fb := appFB(a)
	fb.relayViews = map[string][]engine.RoomView{"r1": threeRooms()}
	if set != nil {
		set(fb)
	}
	a.refreshData()
	return a
}

// ask is a request from outside in a room of the first relay.
func ask(room e2e.RoomID, roomName string, id uint32, name string) engine.JoinRequest {
	return engine.JoinRequest{Ref: engine.RequestRef{Relay: "r1", Room: room, ID: id, Key: [32]byte{byte(id)}},
		RoomName: roomName, Name: name, SafetyCode: "K3QD-8M2V"}
}

// settle draws the card on top and lets it be there long enough to take a click.
func settle(f *frames, a *App) {
	f.frame(a)
	time.Sleep(cardGuard)
}

// tall draws every row of a page.
func tall() *frames { return &frames{w: 420, h: 2400} }

// drawn is all the text of the last frame.
func drawn(f *frames) string {
	var b strings.Builder
	seen := map[input.SemanticID]bool{}
	var walk func(n input.SemanticNode)
	walk = func(n input.SemanticNode) {
		if seen[n.ID] {
			return
		}
		seen[n.ID] = true
		b.WriteString(n.Desc.Label + "\n")
		for _, c := range n.Children {
			walk(c)
		}
	}
	for _, n := range f.r.AppendSemantics(nil) {
		walk(n)
	}
	return strings.ReplaceAll(b.String(), "\u200e", "")
}

func has(t *testing.T, f *frames, want string) {
	t.Helper()
	if got := drawn(f); !strings.Contains(got, want) {
		t.Fatalf("%q is not drawn:\n%s", want, got)
	}
}

func hasNot(t *testing.T, f *frames, not string) {
	t.Helper()
	if got := drawn(f); strings.Contains(got, not) {
		t.Fatalf("%q is drawn:\n%s", not, got)
	}
}

func hexID(id e2e.RoomID) string { return hex.EncodeToString(id[:]) }

// The same waiting number, and even the same device, in two rooms: each answer
// is about the room on the card.
func TestSameWaitingNumberInTwoRoomsActsOnTheShownOne(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		games, work := ask(gamesID, "Games", 1, "Bob"), ask(workID, "Work", 1, "Bob")
		a := roomsApp(func(f *fakeBackend) { f.reqs = []engine.JoinRequest{games, work} }, nil)
		f := tall()
		f.frame(a)
		has(t, f, "Bob wants to join Games")
		hasNot(t, f, "Bob wants to join Work")
		has(t, f, "+1 more waiting")
		settle(f, a)
		a.reqUI.rows[games.Ref].remember.Click()
		f.frame(a)
		synctest.Wait()
		f.frame(a)
		has(t, f, "Bob wants to join Work")
		settle(f, a)
		a.reqUI.rows[work.Ref].deny.Click()
		f.frame(a)
		synctest.Wait()
		got := appFB(a).decisions()
		want := []decision{{ref: games.Ref, remember: true}, {ref: work.Ref, deny: true}}
		if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
			t.Fatalf("answered %+v", got)
		}
	})
}

// Two quick clicks at the same place: the second one meets the card of the next
// person, which has just appeared, and lets nobody in.
func TestSecondClickDoesNotAnswerTheNextCard(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		games, work := ask(gamesID, "Games", 1, "Bob"), ask(workID, "Work", 2, "Sara")
		a := roomsApp(func(f *fakeBackend) { f.reqs = []engine.JoinRequest{games, work} }, nil)
		f := tall()
		// The first card is just as new: it may have pushed another button away.
		f.frame(a)
		a.reqUI.rows[games.Ref].remember.Click()
		f.frame(a)
		synctest.Wait()
		if n := len(appFB(a).decisions()); n != 0 {
			t.Fatalf("a new card took a click: %d", n)
		}
		settle(f, a)
		a.reqUI.rows[games.Ref].remember.Click()
		f.frame(a)
		synctest.Wait()
		f.frame(a)
		time.Sleep(cardGuard - time.Millisecond)
		a.reqUI.rows[work.Ref].remember.Click()
		f.frame(a)
		synctest.Wait()
		if got := appFB(a).decisions(); len(got) != 1 || got[0].ref != games.Ref {
			t.Fatalf("answered %+v", got)
		}
		time.Sleep(time.Millisecond)
		a.reqUI.rows[work.Ref].remember.Click()
		f.frame(a)
		synctest.Wait()
		if got := appFB(a).decisions(); len(got) != 2 || got[1].ref != work.Ref {
			t.Fatalf("answered %+v", got)
		}
	})
}

// A click made on a card stays with that card when the queue changes before it is
// handled.
func TestClickStaysWithTheDrawnRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		games, work := ask(gamesID, "Games", 1, "Bob"), ask(workID, "Work", 1, "Bob")
		a := roomsApp(func(f *fakeBackend) { f.reqs = []engine.JoinRequest{games, work} }, nil)
		f := tall()
		f.frame(a)
		settle(f, a)
		a.reqUI.rows[games.Ref].once.Click()
		appFB(a).reqs = []engine.JoinRequest{work, games}
		a.refreshData()
		f.frame(a)
		synctest.Wait()
		if got := appFB(a).decisions(); len(got) != 1 || got[0].ref != games.Ref || got[0].remember {
			t.Fatalf("answered %+v", got)
		}
	})
}

// An approval that waits shows on its card, without buttons; the window goes on
// and other requests can be answered.
func TestBusyRequestCard(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		games, work := ask(gamesID, "Games", 1, "Bob"), ask(workID, "Work", 2, "Sara")
		gate := make(chan struct{})
		a := roomsApp(func(f *fakeBackend) {
			f.reqs = []engine.JoinRequest{games, work}
			f.approveGate = map[engine.RequestRef]chan struct{}{games.Ref: gate}
		}, nil)
		f := tall()
		f.frame(a)
		row := a.reqUI.rows[games.Ref]
		settle(f, a)
		row.remember.Click()
		f.frame(a) // returns although Approve does not
		synctest.Wait()
		f.frame(a)
		has(t, f, "Letting them in")
		has(t, f, "Bob wants to join Games")
		has(t, f, "Sara wants to join Work")
		hasNot(t, f, "more waiting")
		// The busy card has no buttons: nothing more is sent for it.
		settle(f, a)
		row.deny.Click()
		f.frame(a)
		synctest.Wait()
		a.decide(games, false, false)
		synctest.Wait()
		settle(f, a)
		a.reqUI.rows[work.Ref].once.Click()
		f.frame(a)
		synctest.Wait()
		got := appFB(a).decisions()
		if len(got) != 2 || got[0].ref != games.Ref || got[1].ref != work.Ref || got[1].deny {
			t.Fatalf("answered %+v", got)
		}
		close(gate)
		synctest.Wait()
		f.frame(a)
		hasNot(t, f, "Letting them in")
		hasNot(t, f, "Bob")
	})
}

func TestFailedApprovalSaysWhy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		games := ask(gamesID, "Games", 1, "Bob")
		a := roomsApp(func(f *fakeBackend) {
			f.reqs = []engine.JoinRequest{games}
			f.approveErr = engine.ErrNoReceipt
		}, nil)
		f := tall()
		f.frame(a)
		settle(f, a)
		a.reqUI.rows[games.Ref].remember.Click()
		f.frame(a)
		synctest.Wait()
		f.frame(a)
		has(t, f, engine.ErrNoReceipt.Error())
		// The person gave up meanwhile: the message stays and names the room.
		appFB(a).reqs = nil
		a.refreshData()
		f.frame(a)
		has(t, f, "Games, Bob: "+engine.ErrNoReceipt.Error())
		a.reqUI.failed[0].dismiss.Click()
		f.frame(a)
		hasNot(t, f, "Bob")
	})
}

// Rooms of the same name on two relays are told apart, and the card of the room
// on screen keeps the device fingerprint.
func TestRequestCardNamesTheRoom(t *testing.T) {
	same := ask(gamesID, "Games", 1, "Bob")
	a := roomsApp(func(f *fakeBackend) {
		f.reqs = []engine.JoinRequest{same}
		f.relayViews["r2"] = []engine.RoomView{{Relay: "r2", Room: e2e.RoomID{9}, Name: "games", First: true, State: engine.RoomConnected}}
	}, nil)
	f := tall()
	f.frame(a)
	has(t, f, "Bob wants to join Games (Home relay)")

	sn := relayHostSnap(true, "")
	sn.Host.Pending = docHostView().Pending
	b := newShotApp(&fakeBackend{snap: sn})
	g := tall()
	g.frame(b)
	has(t, g, "Dara wants to join this room")
	has(t, g, "Device fingerprint A1B2")
}

func TestCrownCountsTheRequestsOfAllRooms(t *testing.T) {
	sn := relayHostSnap(true, "")
	sn.Host.Pending = docHostView().Pending
	a := newShotApp(&fakeBackend{snap: sn})
	appFB(a).reqs = []engine.JoinRequest{ask(gamesID, "Games", 1, "Bob"), ask(workID, "Work", 1, "Sara")}
	a.refreshData()
	if n := a.badge(sn); n != 3 {
		t.Fatalf("badge %d", n)
	}
	sn.Hosting = false
	if n := a.badge(sn); n != 0 {
		t.Fatalf("badge in someone else's room: %d", n)
	}
}

// Someone else's room, as a guest without relays: no sign that rooms exist.
func TestGuestSeesNothingOfRooms(t *testing.T) {
	sn := docRoom(false)
	sn.RelayRoom = true
	a := newShotApp(&fakeBackend{snap: sn})
	// Even a request of a hosted room, if one were left over, is not for a guest.
	stale := ask(gamesID, "Games", 1, "Bob")
	stale.Here = true
	appFB(a).reqs = []engine.JoinRequest{stale}
	a.refreshData()
	f := tall()
	f.frame(a)
	for _, not := range []string{"wants to join", "Games", "New room", "Invite to", "other room"} {
		hasNot(t, f, not)
	}
	if a.badge(sn) != 0 || len(a.queue(sn)) != 0 {
		t.Fatal("a guest has requests")
	}
}

func TestHomeListsTheRooms(t *testing.T) {
	a := roomsApp(func(f *fakeBackend) {
		v := f.relayViews["r1"]
		v[1].Waiting = 2
		v[2].State = engine.RoomUnreachable
	}, nil)
	f := tall()
	f.frame(a)
	for _, want := range []string{"Lobby", "Games", "Work", "2 waiting to join", "No answer", "New room", longRelayName} {
		has(t, f, want)
	}
	// The green dot says Connected, and a room with nothing to tell says nothing.
	hasNot(t, f, "Connected")
	hasNot(t, f, "Ready")
	// The full sentence is in the room's sheet.
	a.openRoomSheet("r1", workID)
	f.frame(a)
	has(t, f, "does not answer")
}

func TestEnteringARoomRemembersIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := roomsApp(nil, nil)
		f := tall()
		f.frame(a)
		a.home.rooms[roomKey{"r1", gamesID}].act.Click()
		f.frame(a)
		synctest.Wait()
		s := a.cfg.Get()
		if !appFB(a).did("hostroom r1 "+hexID(gamesID)) || s.HostOn != "r1" || s.HostRoom != hexID(gamesID) {
			t.Fatalf("%v, %q %q", appFB(a).logged(), s.HostOn, s.HostRoom)
		}
		// Home marks the room and enters it again.
		f.frame(a)
		has(t, f, "Last used")
		a.home.rooms[roomKey{"r1", gamesID}].act.Click()
		f.frame(a)
		synctest.Wait()
		if n := len(appFB(a).logged()); n != 2 || appFB(a).logged()[1] != "hostroom r1 "+hexID(gamesID) {
			t.Fatal(appFB(a).logged())
		}
		// The first room of the same relay is remembered as before.
		f.frame(a)
		a.home.rooms[roomKey{"r1", lobbyID}].act.Click()
		f.frame(a)
		synctest.Wait()
		if !appFB(a).did("hostrelay r1") || a.cfg.Get().HostRoom != "" {
			t.Fatal(appFB(a).logged())
		}
	})
}

// A remembered room that is gone never turns into another one.
func TestRememberedRoomThatIsGone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for name, set := range map[string]func(*fakeBackend){
			"deleted":           func(f *fakeBackend) { f.relayViews["r1"] = threeRooms()[:1] },
			"gone on the relay": func(f *fakeBackend) { f.relayViews["r1"][1].Sync = engine.RoomGoneOnRelay },
		} {
			a := roomsApp(set, func(s *config.Settings) { s.HostOn, s.HostRoom = "r1", hexID(gamesID) })
			f := tall()
			f.frame(a)
			synctest.Wait()
			f.frame(a)
			has(t, f, "The room you used last is not available")
			hasNot(t, f, "Last used")
			if len(appFB(a).logged()) != 0 || a.cfg.Get().HostRoom != hexID(gamesID) {
				t.Fatalf("%s: %v", name, appFB(a).logged())
			}
		}
	})
}

func openSheet(a *App, room e2e.RoomID) (*frames, *homeSheet) {
	a.openRoomSheet("r1", room)
	f := tall()
	f.frame(a)
	return f, a.home.sheet
}

func TestDeleteRoomAsksAndDeletesTheShownRoom(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := roomsApp(nil, nil)
		f, p := openSheet(a, gamesID)
		p.confirm.Click() // no question yet: nothing
		f.frame(a)
		synctest.Wait()
		p.del.Click()
		f.frame(a)
		f.frame(a)
		has(t, f, "Delete Games?")
		has(t, f, "3 people lose access")
		// The second click of a double click does not answer the question.
		p.confirm.Click()
		f.frame(a)
		synctest.Wait()
		p.keep.Click()
		f.frame(a)
		f.frame(a)
		hasNot(t, f, "Delete Games?")
		if len(appFB(a).logged()) != 0 {
			t.Fatal(appFB(a).logged())
		}
		p.del.Click()
		f.frame(a)
		time.Sleep(confirmGuard)
		p.confirm.Click()
		f.frame(a)
		synctest.Wait()
		if got := appFB(a).logged(); len(got) != 1 || got[0] != "deleteroom r1 "+hexID(gamesID) {
			t.Fatal(got)
		}
		f.frame(a)
		if a.home.sheet != nil || a.currentToast() != "\u200eGames deleted" {
			t.Fatalf("sheet %v, toast %q", a.home.sheet, a.currentToast())
		}
		// The first room cannot be deleted.
		g, first := openSheet(a, lobbyID)
		first.del.Click()
		g.frame(a)
		time.Sleep(confirmGuard)
		first.confirm.Click()
		g.frame(a)
		synctest.Wait()
		has(t, g, "The first room cannot be deleted")
		hasNot(t, g, "Delete room")
		if len(appFB(a).logged()) != 1 {
			t.Fatal(appFB(a).logged())
		}
	})
}

// The invite is for the room of the sheet, and its code goes to the clipboard and
// nowhere else.
func TestRoomSheetInvite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := roomsApp(nil, nil)
		f, p := openSheet(a, workID)
		has(t, f, "Create invite")
		has(t, f, "contains the relay's IP address. Send it privately.")
		p.invite.Click()
		f.frame(a)
		f.frame(a)
		if !a.inviteUI.open {
			t.Fatal("no dialog")
		}
		has(t, f, "Invite to Work")
		a.inviteUI.create.Click()
		f.frame(a)
		synctest.Wait()
		f.frame(a)
		mime, content, ok := f.r.WriteClipboard()
		if !ok || mime != "application/text" || string(content) != fakeInviteCode {
			t.Fatalf("clipboard %v %q %q", ok, mime, content)
		}
		if got := appFB(a).logged(); len(got) != 1 || !strings.HasPrefix(got[0], "invitefor r1 "+hexID(workID)+" ") {
			t.Fatal(got)
		}
		f.frame(a)
		has(t, f, "Invite to Work copied to clipboard")
		hasNot(t, f, "SECRETCODE")
		for _, s := range []string{a.getErr(), a.currentToast(), strings.Join(appFB(a).logged(), " ")} {
			if strings.Contains(s, "SECRETCODE") {
				t.Fatalf("the code is in %q", s)
			}
		}
	})
}

// In a relay room the host panel invites to exactly that room, off the UI
// goroutine.
func TestHostPanelInviteNamesTheRoom(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sn := relayHostSnap(true, "")
		a := newShotApp(&fakeBackend{snap: sn})
		appFB(a).relays = fakeRelays()
		views := threeRooms()
		views[1].Here, views[1].State = true, engine.RoomHere
		appFB(a).relayViews = map[string][]engine.RoomView{"r1": views}
		a.refreshData()
		a.room.hostOpen = true
		f := tall()
		f.frame(a)
		a.room.invite.Click()
		f.frame(a)
		f.frame(a)
		has(t, f, "Invite to Games")
		a.inviteUI.create.Click()
		f.frame(a)
		synctest.Wait()
		if got := appFB(a).logged(); len(got) != 1 || !strings.HasPrefix(got[0], "invitefor r1 "+hexID(gamesID)+" ") {
			t.Fatal(got)
		}
	})
}

func TestNewRoomAndRename(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := roomsApp(nil, nil)
		f := tall()
		f.frame(a)
		a.home.newRoom.Click()
		f.frame(a)
		n := a.rl.flow.newRoom
		if a.rl.flow.page != flowNew || n.where != "r1" {
			t.Fatal("New room did not open with the first relay chosen")
		}
		// A name the relay already has would make two cards read the same.
		n.name.SetText("games")
		f.frame(a)
		n.create.Click()
		f.frame(a)
		synctest.Wait()
		if a.getErr() != errNameTaken || len(appFB(a).logged()) != 0 {
			t.Fatal(a.getErr(), appFB(a).logged())
		}
		n.name.SetText("  Movie night ")
		f.frame(a)
		n.create.Click()
		f.frame(a)
		synctest.Wait()
		f.frame(a)
		f.frame(a)
		p := a.home.sheet
		if !appFB(a).did("createroom r1 Movie night") || a.rl.flow.page != flowNone || p == nil || !p.isRoom {
			t.Fatal(appFB(a).logged(), a.rl.flow.page, p)
		}
		has(t, f, "Movie night")
		p.rename.Click()
		f.frame(a)
		p.edit.SetText("Lobby")
		f.frame(a)
		p.save.Click()
		f.frame(a)
		synctest.Wait()
		if a.getErr() != errNameTaken || len(appFB(a).logged()) != 1 {
			t.Fatal(a.getErr(), appFB(a).logged())
		}
		p.edit.SetText("Films")
		f.frame(a)
		p.save.Click()
		f.frame(a)
		synctest.Wait()
		if want := "renameroom r1 " + hexID(p.room) + " Films"; !appFB(a).did(want) {
			t.Fatal(appFB(a).logged())
		}
	})
}

func TestRoomsThatNeedTheOwner(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		unfinished, unknown := e2e.RoomID{4}, e2e.RoomID{0x5a, 0x5b}
		a := roomsApp(func(f *fakeBackend) {
			f.relayViews["r1"] = append(f.relayViews["r1"],
				engine.RoomView{Relay: "r1", Room: unfinished, Name: "Chess", Sync: engine.RoomUnfinished},
				engine.RoomView{Relay: "r1", Room: unknown, Sync: engine.RoomNotHere, Members: 2})
		}, nil)
		f := tall()
		f.frame(a)
		has(t, f, "Not finished")
		has(t, f, "Room 5a5b")
		a.openRoomSheet("r1", unfinished)
		f.frame(a)
		has(t, f, "Press Finish")
		a.closeHomeSheet()
		f.frame(a)
		a.home.rooms[roomKey{"r1", unfinished}].act.Click()
		f.frame(a)
		synctest.Wait()
		if !appFB(a).did("createroom r1 Chess") {
			t.Fatal(appFB(a).logged())
		}
		f.frame(a)
		f.frame(a)
		a.closeHomeSheet()
		f.frame(a)
		a.home.rooms[roomKey{"r1", unknown}].act.Click()
		f.frame(a)
		f.frame(a)
		has(t, f, "2 people lose access")
		has(t, f, "Delete this room?")
		p := a.home.sheet
		// The sheet of such a room has only Delete. (The home rows behind it are
		// still drawn.)
		for _, not := range []string{"Create invite", "Rename"} {
			hasNot(t, f, not)
		}
		time.Sleep(confirmGuard)
		p.confirm.Click()
		f.frame(a)
		synctest.Wait()
		if !appFB(a).did("deleteroom r1 " + hexID(unknown)) {
			t.Fatal(appFB(a).logged())
		}
	})
}

func TestRemovingARelaySaysItsRoomsGoToo(t *testing.T) {
	a := roomsApp(nil, nil)
	if got := a.forgetText("r1"); !strings.Contains(got, "Games") || !strings.Contains(got, "Work") || strings.Contains(got, "Lobby") {
		t.Fatal(got)
	}
	if got := a.forgetText("r2"); strings.Contains(got, "these rooms") {
		t.Fatal(got)
	}
}

func TestDamagedRelayListIsSaid(t *testing.T) {
	a := newShotApp(&fakeBackend{})
	appFB(a).damaged = true
	a.refreshData()
	f := tall()
	f.frame(a)
	has(t, f, "a copy was kept as relays.json.bak")
}
