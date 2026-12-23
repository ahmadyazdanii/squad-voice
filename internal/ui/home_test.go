package ui

import (
	"image"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"gioui.org/io/key"

	"squadvoice/internal/config"
	"squadvoice/internal/engine"
)

// The home screen, its sheets and New room. All names are made up.

// shownHome draws the home screen until what it asked for has arrived.
func shownHome(a *App, f *frames) {
	f.frame(a)
	synctest.Wait()
	f.frame(a)
}

func TestEveryRoomIsEnteredFromHome(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, v := range threeRooms() {
			a := roomsApp(nil, nil)
			f := tall()
			shownHome(a, f)
			a.home.rooms[roomKey{"r1", v.Room}].act.Click()
			f.frame(a)
			synctest.Wait()
			want := "hostroom r1 " + hexID(v.Room)
			if v.First {
				want = "hostrelay r1"
			}
			if got := appFB(a).logged(); len(got) != 1 || got[0] != want {
				t.Fatalf("%s: %v", v.Name, got)
			}
			if s := a.cfg.Get(); s.HostOn != "r1" || s.HostRoom != roomSetting(v) {
				t.Fatalf("%s remembered as %q %q", v.Name, s.HostOn, s.HostRoom)
			}
		}
	})
}

// A relay with one room has that room as a row, like any other.
func TestOneRoomRelayHasItsRow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := relayApp(fakeRelays()[:1], nil)
		f := tall()
		shownHome(a, f)
		has(t, f, "Enter")
		firstRoomOf(a, "r1").more.Click()
		f.frame(a)
		f.frame(a)
		p := a.home.sheet
		if p == nil || !p.isRoom || p.room != fakeRoomID("r1") {
			t.Fatalf("%+v", p)
		}
		has(t, f, "The first room cannot be deleted")
		p.enter.Click()
		f.frame(a)
		synctest.Wait()
		if got := appFB(a).logged(); len(got) != 1 || got[0] != "hostrelay r1" {
			t.Fatal(got)
		}
	})
}

func TestSheetActsOnItsRoomWhenTheListReorders(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := roomsApp(nil, nil)
		f, p := openSheet(a, gamesID)
		synctest.Wait()
		v := threeRooms()
		slices.Reverse(v)
		appFB(a).rmu.Lock()
		appFB(a).relayViews["r1"] = v
		appFB(a).rmu.Unlock()
		p.del.Click()
		a.refreshData()
		f.frame(a)
		f.frame(a)
		has(t, f, "Delete Games?")
		time.Sleep(confirmGuard)
		p.confirm.Click()
		f.frame(a)
		synctest.Wait()
		if got := appFB(a).logged(); len(got) != 1 || got[0] != "deleteroom r1 "+hexID(gamesID) {
			t.Fatal(got)
		}
	})
}

func TestSheetClosesWhenItsRoomOrRelayDisappears(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := roomsApp(nil, nil)
		f, p := openSheet(a, gamesID)
		synctest.Wait()
		p.invite.Click()
		f.frame(a)
		f.frame(a)
		if !a.inviteUI.open {
			t.Fatal("no dialog")
		}
		appFB(a).relayViews["r1"] = slices.Delete(threeRooms(), 1, 2)
		a.refreshData()
		p.enter.Click()
		f.frame(a)
		f.frame(a)
		synctest.Wait()
		if a.home.sheet != nil || a.inviteUI.open || len(appFB(a).logged()) != 0 {
			t.Fatal(a.home.sheet, a.inviteUI.open, appFB(a).logged())
		}
		a.openRelaySheet("r2")
		f.frame(a)
		appFB(a).relays = fakeRelays()[:1]
		a.refreshData()
		f.frame(a)
		if a.home.sheet != nil {
			t.Fatal("the sheet of a relay that is gone stays")
		}
	})
}

// Clicks anywhere while a sheet is open reach the sheet or close it, never the
// home screen behind it.
func TestClicksDoNotPassThroughTheSheet(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := roomsApp(nil, nil)
		f := &frames{w: 420, h: 900}
		shownHome(a, f)
		for _, x := range []int{60, 210, 320, 372, 395} {
			for y := 4; y < f.h; y += 6 {
				if a.home.sheet == nil {
					a.openRoomSheet("r1", gamesID)
					f.frame(a)
				}
				f.click(a, image.Pt(x, y))
				synctest.Wait()
				p := a.home.sheet
				if p != nil && (!p.isRoom || p.room != gamesID) {
					t.Fatalf("at %d,%d another sheet opened: %+v", x, y, p)
				}
				if a.settings.open || a.rl.flow.page != flowNone || a.rl.add.open || a.home.editingName {
					t.Fatalf("at %d,%d the screen behind took the click", x, y)
				}
				a.inviteUI.open = false
			}
		}
		for _, c := range appFB(a).logged() {
			// Actions of the sheet's own room only (Save keeps the name it has).
			if c != "hostroom r1 "+hexID(gamesID) && c != "renameroom r1 "+hexID(gamesID)+" Games" {
				t.Fatalf("a click did %q", c)
			}
		}
		// A click on the scrim closes the sheet, and only that.
		n := len(appFB(a).logged())
		a.openRoomSheet("r1", gamesID)
		f.frame(a)
		f.click(a, image.Pt(372, 8))
		synctest.Wait()
		if a.home.sheet != nil || a.settings.open || len(appFB(a).logged()) != n {
			t.Fatal("the scrim did not only close the sheet")
		}
	})
}

// Delete on a row of a room that is only left over asks first, and the question
// takes no click at once.
func TestDeleteOnARowNeedsASecondClick(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := roomsApp(func(f *fakeBackend) { f.relayViews["r1"][1].Sync = engine.RoomGoneOnRelay }, nil)
		f := tall()
		shownHome(a, f)
		a.home.rooms[roomKey{"r1", gamesID}].act.Click()
		f.frame(a)
		f.frame(a)
		p := a.home.sheet
		if p == nil || !p.confirming {
			t.Fatal("no question")
		}
		p.confirm.Click()
		f.frame(a)
		synctest.Wait()
		if len(appFB(a).logged()) != 0 {
			t.Fatal(appFB(a).logged())
		}
		time.Sleep(confirmGuard)
		p.confirm.Click()
		f.frame(a)
		synctest.Wait()
		if got := appFB(a).logged(); len(got) != 1 || got[0] != "deleteroom r1 "+hexID(gamesID) {
			t.Fatal(got)
		}
	})
}

func TestRelaySheetRenameNewRoomRemove(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := roomsApp(nil, nil)
		f := tall()
		shownHome(a, f)
		open := func() *homeSheet {
			a.home.relays["r1"].Click()
			f.frame(a)
			f.frame(a)
			if p := a.home.sheet; p == nil || p.isRoom || p.relay != "r1" {
				t.Fatalf("%+v", p)
			}
			return a.home.sheet
		}
		p := open()
		p.row.rename.Click()
		f.frame(a)
		p.row.edit.SetText("Weekend relay")
		f.frame(a)
		p.row.save.Click()
		f.frame(a)
		synctest.Wait()
		if appFB(a).Relays()[0].Label != "Weekend relay" {
			t.Fatal(appFB(a).Relays())
		}
		// Remove asks, and says what goes with the relay.
		f.frame(a)
		p.row.confirm.Click() // no question yet: nothing
		f.frame(a)
		p.row.remove.Click()
		f.frame(a)
		f.frame(a)
		has(t, f, "Remove Weekend relay?")
		has(t, f, "cannot bring it back: Games, Work")
		p.row.confirm.Click() // a double click
		f.frame(a)
		synctest.Wait()
		p.row.keep.Click()
		f.frame(a)
		if len(appFB(a).Relays()) != 2 || p.row.mode != relayRowNormal {
			t.Fatal("removed without a second, separate click")
		}
		p.newRoom.Click()
		f.frame(a)
		if a.rl.flow.page != flowNew || a.rl.flow.newRoom.where != "r1" || a.home.sheet != nil {
			t.Fatal("New room here did not choose the relay")
		}
		a.rl.flow.page = flowNone
		f.frame(a)
		p = open()
		p.row.remove.Click()
		f.frame(a)
		time.Sleep(confirmGuard)
		p.row.confirm.Click()
		f.frame(a)
		synctest.Wait()
		f.frame(a)
		if r := appFB(a).Relays(); len(r) != 1 || r[0].ID != "r2" || a.home.sheet != nil {
			t.Fatal(r, a.home.sheet)
		}
		// While hosting on it, a relay cannot be removed.
		appFB(a).relays[0].Hosting = true
		a.refreshData()
		a.openRelaySheet("r2")
		f.frame(a)
		has(t, f, "You cannot remove the relay while you host on it.")
		a.home.sheet.row.remove.Click()
		f.frame(a)
		if a.home.sheet.row.mode != relayRowNormal {
			t.Fatal("asked to remove the relay in use")
		}
	})
}

func TestNewRoomOnThisPCAndOnARelay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := roomsApp(nil, func(s *config.Settings) { s.HostOn = "r2"; s.PortMapping = config.PortMappingOff })
		f := tall()
		shownHome(a, f)
		a.openNewRoom("")
		f.frame(a)
		n := a.rl.flow.newRoom
		if n.where != "r2" {
			t.Fatalf("the remembered relay is not chosen: %q", n.where)
		}
		has(t, f, "Create room")
		has(t, f, "The people in the room see this name. The relay does not.")
		has(t, f, "not what is said, shared or written")
		// Without a name nothing is made.
		n.create.Click()
		f.frame(a)
		synctest.Wait()
		if len(appFB(a).logged()) != 0 {
			t.Fatal(appFB(a).logged())
		}
		n.card(config.HostOnPC).Click()
		f.frame(a)
		f.frame(a)
		has(t, f, "Guests can see your home IP address.")
		has(t, f, "CGNAT")
		hasNot(t, f, "The people in the room see this name")
		hasNot(t, f, "Create room")
		n.create.Click()
		f.frame(a)
		synctest.Wait()
		if got := appFB(a).logged(); len(got) != 1 || got[0] != "host" || a.cfg.Get().HostOn != config.HostOnPC {
			t.Fatal(got, a.cfg.Get().HostOn)
		}
	})
}

func TestARelayThatNeedsAnUpdateTakesNoNewRoom(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := roomsApp(func(f *fakeBackend) { f.relayViews["r1"][0].State = engine.RoomNeedsUpdate },
			func(s *config.Settings) { s.HostOn = "r1" })
		f := tall()
		shownHome(a, f)
		a.openNewRoom("")
		f.frame(a)
		n := a.rl.flow.newRoom
		if n.where != "r2" {
			t.Fatalf("chosen %q", n.where)
		}
		has(t, f, "Update the relay to make new rooms on it.")
		n.card("r1").Click()
		f.frame(a)
		if n.where != "r2" {
			t.Fatal("the old relay was chosen")
		}
		// It becomes old while chosen.
		n.name.SetText("Films")
		appFB(a).relayViews["r2"] = []engine.RoomView{{Relay: "r2", Room: workID, First: true, State: engine.RoomNeedsUpdate}}
		a.refreshData()
		f.frame(a)
		n.create.Click()
		f.frame(a)
		synctest.Wait()
		if len(appFB(a).logged()) != 0 {
			t.Fatal(appFB(a).logged())
		}
	})
}

func TestAddRelayReturnsToNewRoomWithItChosen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := relayApp(nil, nil)
		f := tall()
		shownHome(a, f)
		a.openNewRoom("")
		f.frame(a)
		a.rl.flow.newRoom.add.Click()
		f.frame(a)
		f.frame(a)
		ad := &a.rl.add
		ad.addr.SetText("SQR1-EXAMPLE")
		ad.code.SetText("CODE")
		ad.name.SetText("Attic")
		f.frame(a)
		ad.claim.Click()
		f.frame(a)
		synctest.Wait()
		f.frame(a)
		f.frame(a)
		if ad.open || a.rl.flow.page != flowNew || a.rl.flow.newRoom.where != "r-Attic" {
			t.Fatal(ad.open, a.rl.flow.page, a.rl.flow.newRoom.where)
		}
		has(t, f, "Attic")
		has(t, f, "Create room")
	})
}

func TestEscapeOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := roomsApp(nil, nil)
		f, p := openSheet(a, gamesID)
		synctest.Wait()
		p.invite.Click()
		f.frame(a)
		f.frame(a)
		f.press(a, key.NameEscape) // the dialog first
		if a.inviteUI.open || a.home.sheet != p {
			t.Fatal("Esc on the dialog", a.inviteUI.open, a.home.sheet)
		}
		for _, step := range []func(){p.del.Click, p.rename.Click} {
			step()
			f.frame(a)
			f.frame(a)
			f.press(a, key.NameEscape) // the question or the rename field
			if p.confirming || p.renaming || a.home.sheet != p {
				t.Fatal("Esc did not only give up the step", p.confirming, p.renaming)
			}
		}
		f.frame(a)
		f.press(a, key.NameEscape)
		if a.home.sheet != nil {
			t.Fatal("Esc did not close the sheet")
		}
		f.press(a, key.NameEscape)
		if a.rl.flow.page != flowNone || a.settings.open || len(appFB(a).logged()) != 0 {
			t.Fatal("Esc on the home screen did something")
		}
	})
}

func TestFirstStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := newShotApp(&fakeBackend{snap: engine.Snapshot{EndText: "Something happened."}})
		f := tall()
		shownHome(a, f)
		for _, want := range []string{"Join a friend", "Make your own room", "On this PC, or on your own server.", "New room", "Your name", "Something happened."} {
			has(t, f, want)
		}
		hasNot(t, f, "My rooms")
		hasNot(t, f, "This PC\n")
		a.home.newRoom.Click()
		f.frame(a)
		if a.rl.flow.page != flowNew || a.rl.flow.newRoom.where != config.HostOnPC {
			t.Fatal("New room")
		}
		// Anything saved or remembered ends the first start.
		for _, b := range []*App{
			relayApp(nil, nil),
			relayApp(fakeRelays(), nil),
			newShotApp(&fakeBackend{}),
		} {
			b.cfg.Update(func(s *config.Settings) {
				if len(b.savedRooms()) == 0 && len(b.relayList()) == 0 {
					s.HostOn = config.HostOnPC
				}
			})
			g := tall()
			shownHome(b, g)
			has(t, g, "My rooms")
			hasNot(t, g, "Join a friend")
		}
	})
}

// The relays are asked for their rooms once each time the home screen comes on
// screen, not for every frame.
func TestHomeAsksForRoomsOncePerShowing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := relayApp(fakeRelays(), nil)
		f := tall()
		want := func(n int, when string) {
			t.Helper()
			synctest.Wait()
			if got := appFB(a).refreshes(); len(got) != n {
				t.Fatalf("%s: %v, want %d", when, got, n)
			}
		}
		for range 5 {
			f.frame(a)
		}
		want(2, "first showing")
		a.openRoomSheet("r1", fakeRoomID("r1"))
		f.frame(a)
		a.closeHomeSheet()
		f.frame(a)
		want(2, "a sheet")
		a.openSettings()
		f.frame(a)
		want(2, "settings")
		a.closeSettings()
		f.frame(a)
		f.frame(a)
		want(4, "back from settings")
		a.minimized.Store(true)
		f.frame(a)
		want(4, "minimized")
		a.minimized.Store(false)
		f.frame(a)
		want(6, "restored")
		a.closeTransient()
		f.frame(a)
		want(8, "a new window")
	})
}

func TestNameButtonBecomesAFieldAndBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, how := range []string{"enter", "esc", "focus"} {
			a := relayApp(fakeRelays(), nil)
			f := &frames{w: 420, h: 700}
			shownHome(a, f)
			has(t, f, "Alex")
			f.click(a, image.Pt(335, 37))
			f.frame(a)
			if !a.home.editingName {
				t.Fatalf("%s: a click on the name did not open the field", how)
			}
			f.r.Queue(key.EditEvent{Range: key.Range{Start: 0, End: 4}, Text: "Sam"})
			f.frame(a)
			f.frame(a)
			// Saved as it is typed.
			if a.cfg.Get().Name != "Sam" || !a.home.editingName {
				t.Fatalf("%s: name %q, editing %v", how, a.cfg.Get().Name, a.home.editingName)
			}
			switch how {
			case "enter":
				f.r.Queue(key.EditEvent{Range: key.Range{Start: 3, End: 3}, Text: "\n"})
				f.frame(a)
			case "esc":
				f.press(a, key.NameEscape)
			case "focus":
				f.click(a, image.Pt(210, 660))
			}
			f.frame(a)
			f.frame(a)
			if a.home.editingName || a.cfg.Get().Name != "Sam" {
				t.Fatalf("%s: editing %v, name %q", how, a.home.editingName, a.cfg.Get().Name)
			}
			has(t, f, "Sam")
		}
	})
}

func TestRoomStatesAndRelayDots(t *testing.T) {
	room := func(s engine.RoomState) engine.RoomView { return engine.RoomView{State: s} }
	for _, c := range []struct {
		views []engine.RoomView
		text  string
		col   colorNRGBA
	}{
		{nil, "Saved", colDim},
		{[]engine.RoomView{room(engine.RoomOff)}, "Saved", colDim},
		{[]engine.RoomView{room(engine.RoomDamaged)}, "Saved", colDim},
		{[]engine.RoomView{room(engine.RoomConnecting)}, "Connecting…", colSub},
		{[]engine.RoomView{room(engine.RoomConnecting), room(engine.RoomConnected)}, "Connected", colGood},
		{[]engine.RoomView{room(engine.RoomHere)}, "Connected", colGood},
		{[]engine.RoomView{room(engine.RoomUnreachable), room(engine.RoomConnecting)}, "Does not answer", colWarn},
		{[]engine.RoomView{room(engine.RoomConnected), room(engine.RoomNeedsUpdate)}, "Needs an update", colWarn},
	} {
		if text, col := relayState(c.views); text != c.text || col != c.col {
			t.Errorf("%v: %q %v", c.views, text, col)
		}
	}
	for _, c := range []struct {
		v    engine.RoomView
		last bool
		want string
	}{
		{engine.RoomView{State: engine.RoomConnected}, false, "Ready"},
		{engine.RoomView{State: engine.RoomConnected}, true, "Last used"},
		{engine.RoomView{State: engine.RoomConnected, Waiting: 1}, true, "1 waiting to join"},
		{engine.RoomView{State: engine.RoomConnecting}, true, "Connecting…"},
		{engine.RoomView{State: engine.RoomUnreachable}, false, "No answer"},
		{engine.RoomView{State: engine.RoomNeedsUpdate}, false, "Needs an update"},
		{engine.RoomView{State: engine.RoomDamaged}, false, "Files cannot be used"},
		{engine.RoomView{State: engine.RoomHere}, false, "You are in it"},
		{engine.RoomView{UndoPending: true}, false, "Approval not undone yet"},
		{engine.RoomView{Sync: engine.RoomUnfinished}, false, "Not finished"},
		{engine.RoomView{Sync: engine.RoomNotHere}, false, "Not on this PC"},
		{engine.RoomView{Sync: engine.RoomGoneOnRelay}, false, "Gone from the relay"},
	} {
		if got, _ := shortState(c.v, c.last); got != c.want {
			t.Errorf("%+v: %q want %q", c.v, got, c.want)
		}
		if strings.Contains(c.want, ".") {
			t.Errorf("%q is not a short line", c.want)
		}
	}
}

// Removing a friend's room keeps working: it leaves the list.
func TestRemoveAFriendsRoom(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := relayApp(nil, nil)
		f := tall()
		shownHome(a, f)
		has(t, f, "Mehdi's room")
		id := a.savedRooms()[0].ID()
		a.home.rows[id].remove.Click()
		f.frame(a)
		synctest.Wait()
		if !appFB(a).did("removeroom " + id) {
			t.Fatal(appFB(a).logged())
		}
		a.home.rows[id].join.Click()
		f.frame(a)
		synctest.Wait()
		if !appFB(a).did("joinroom " + id) {
			t.Fatal(appFB(a).logged())
		}
	})
}
