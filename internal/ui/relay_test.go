package ui

import (
	"image"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"gioui.org/io/key"

	"squadvoice/internal/config"
	"squadvoice/internal/engine"
	"squadvoice/internal/server"
)

func appFB(a *App) *fakeBackend { return a.be.(*fakeBackend) }

// firstRoomOf is the one room a relay of the fake has on the home screen.
func firstRoomOf(a *App, relay string) *roomRowUI {
	return a.home.rooms[roomKey{relay, fakeRoomID(relay)}]
}

// A first-time user chooses where the room lives; the choice and the port answer
// are remembered; hosting starts after the answer, whatever it is.
func TestHostFirstTimeAsksWhereAndAboutThePort(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := relayApp(nil, nil)
		f := &settingsFrames{t: t, a: a}
		f.frame()
		a.home.newRoom.Click()
		f.frame()
		if a.rl.flow.page != flowNew || a.rl.flow.newRoom.where != config.HostOnPC {
			t.Fatal("New room did not open with this PC chosen")
		}
		if appFB(a).did("host") || a.cfg.Get().HostOn != "" {
			t.Fatal("hosting started before the choice")
		}
		f.frame()
		a.rl.flow.newRoom.create.Click()
		f.frame()
		if a.rl.flow.page != flowPortAsk {
			t.Fatal("the port question was not asked")
		}
		if appFB(a).did("host") {
			t.Fatal("hosting started before the port question was answered")
		}
		if got := a.cfg.Get().HostOn; got != config.HostOnPC {
			t.Fatalf("the choice was not remembered: %q", got)
		}
		f.frame()
		a.rl.flow.allow.Click()
		f.frame()
		settled(t, "hosting to start", func() bool { return appFB(a).did("host") })
		if !appFB(a).did("portmapping on") {
			t.Fatal(appFB(a).logged())
		}
		if a.cfg.Get().PortMapping != config.PortMappingOn {
			t.Fatal("the answer was not stored")
		}
		// The setting is stored before the room is started.
		log := appFB(a).logged()
		if log[0] != "portmapping on" || log[1] != "host" {
			t.Fatalf("order: %v", log)
		}
	})
}

func TestPortQuestionNotNowMeansOffAndHostingStillStarts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := relayApp(nil, func(s *config.Settings) { s.HostOn = config.HostOnPC })
		f := &settingsFrames{t: t, a: a}
		f.frame()
		a.home.startPC.Click() // starts at once, but asks the port question first
		f.frame()
		if a.rl.flow.page != flowPortAsk {
			t.Fatal("not asked")
		}
		f.frame()
		a.rl.flow.notNow.Click()
		f.frame()
		settled(t, "hosting", func() bool { return appFB(a).did("host") })
		if a.cfg.Get().PortMapping != config.PortMappingOff || !appFB(a).did("portmapping off") {
			t.Fatalf("not now must be off: %q %v", a.cfg.Get().PortMapping, appFB(a).logged())
		}
		// Asked once: the next time nothing is asked.
		b := relayApp(nil, func(s *config.Settings) { s.HostOn = config.HostOnPC; s.PortMapping = config.PortMappingOff })
		fb := &settingsFrames{t: t, a: b}
		fb.frame()
		b.home.startPC.Click()
		fb.frame()
		settled(t, "hosting", func() bool { return appFB(b).did("host") })
		if b.rl.flow.page != flowNone || appFB(b).did("portmapping off") {
			t.Fatal("asked again")
		}
	})
}

func TestPortQuestionBackAndEscapeDoNotHostOrAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, how := range []string{"back", "esc"} {
			a := relayApp(nil, func(s *config.Settings) { s.HostOn = config.HostOnPC })
			f := &settingsFrames{t: t, a: a}
			f.frame()
			a.home.startPC.Click()
			f.frame()
			f.frame() // the page registers its Esc filter
			if how == "back" {
				a.rl.flow.back.Click()
				f.frame()
			} else {
				f.press(key.NameEscape)
			}
			synctest.Wait()
			if a.rl.flow.page != flowNone || appFB(a).did("host") || a.cfg.Get().PortMapping != "" {
				t.Fatalf("%s: page %v, log %v, mapping %q", how, a.rl.flow.page, appFB(a).logged(), a.cfg.Get().PortMapping)
			}
		}
	})
}

func TestRememberedChoiceStartsDirectlyAndAnotherCanBeChosen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		relays := fakeRelays()
		a := relayApp(relays, func(s *config.Settings) { s.HostOn = "r1" })
		f := &settingsFrames{t: t, a: a}
		f.frame()
		synctest.Wait()
		f.frame()
		has(t, &frames{r: f.r}, "Last used")
		firstRoomOf(a, "r1").act.Click()
		f.frame()
		settled(t, "the relay to be hosted", func() bool { return appFB(a).did("hostrelay r1") })
		if a.rl.flow.page != flowNone || appFB(a).did("host") {
			t.Fatal("the remembered relay should start without a page, and not on this PC")
		}
		// The other relay: remembered.
		settled(t, "idle", func() bool { return !a.isBusy() })
		f.frame()
		firstRoomOf(a, "r2").act.Click()
		f.frame()
		settled(t, "r2", func() bool { return appFB(a).did("hostrelay r2") })
		if a.cfg.Get().HostOn != "r2" {
			t.Fatalf("%q", a.cfg.Get().HostOn)
		}
	})
}

func TestRememberedRelayThatIsGoneMarksNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := relayApp(fakeRelays(), func(s *config.Settings) { s.HostOn = "gone" })
		f := &settingsFrames{t: t, a: a}
		f.frame()
		synctest.Wait()
		f.frame()
		hasNot(t, &frames{r: f.r}, "Last used")
		if appFB(a).did("hostrelay gone") || len(appFB(a).logged()) != 0 {
			t.Fatal("a relay that no longer exists was hosted on")
		}
		if w, _ := hostChoice(a.cfg.Get(), fakeRelays()); w != "" {
			t.Fatal(w)
		}
		a.home.newRoom.Click()
		f.frame()
		if a.rl.flow.newRoom.where != "r1" {
			t.Fatalf("chosen %q, want the first relay", a.rl.flow.newRoom.where)
		}
	})
}

func TestNewRoomBackEscapeAndAddRelay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := relayApp(fakeRelays(), nil)
		f := &settingsFrames{t: t, a: a}
		f.frame()
		a.openNewRoom("")
		f.frame()
		f.press(key.NameEscape)
		if a.rl.flow.page != flowNone {
			t.Fatal("Esc did not go back")
		}
		a.openNewRoom("")
		f.frame()
		a.rl.flow.newRoom.add.Click()
		f.frame()
		if !a.rl.add.open {
			t.Fatal("Add a relay did not open the page")
		}
		f.frame()
		f.press(key.NameEscape)
		if a.rl.add.open || a.rl.flow.page != flowNew {
			t.Fatalf("Esc on the add page: open=%v, page=%v (want back on New room)", a.rl.add.open, a.rl.flow.page)
		}
		f.frame()
		a.rl.flow.back.Click()
		f.frame()
		if a.rl.flow.page != flowNone {
			t.Fatal("back")
		}
	})
}

// A failed host start stays on the home screen and shows the engine's words.
func TestHostRelayFailureIsShown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := relayApp(fakeRelays(), nil)
		appFB(a).hostErr = engine.ErrRelayVersion
		f := &settingsFrames{t: t, a: a}
		f.frame()
		firstRoomOf(a, "r1").act.Click()
		f.frame()
		settled(t, "error", func() bool { return a.getErr() == engine.ErrRelayVersion.Error() })
		f.frame()
		if a.rl.flow.page != flowNone {
			t.Fatal("the home screen was left on a failure")
		}
		has(t, &frames{r: f.r}, engine.ErrRelayVersion.Error())
	})
}

func TestClaimRelaySuccessAndTheCodeIsNeverKept(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const secret = "CODE-9F2K-TESTONLY"
		a := relayApp(nil, nil)
		f := &settingsFrames{t: t, a: a}
		a.openAddRelay()
		f.frame()
		ad := &a.rl.add
		ad.addr.SetText("SQR1-EXAMPLE")
		ad.code.SetText(secret)
		ad.name.SetText("Home relay")
		gate := make(chan struct{})
		appFB(a).claimGate = gate
		f.frame()
		ad.claim.Click()
		f.frame()
		// At once the code is gone from the field; the claim is busy and cannot be started twice.
		if ad.code.Text() != "" {
			t.Fatal("the claim code is still in the field")
		}
		settled(t, "claim call", func() bool { return len(appFB(a).claims()) == 1 })
		if !a.isBusy() {
			t.Fatal("no busy state while claiming")
		}
		ad.claim.Click()
		ad.addr.SetText("SQR1-EXAMPLE")
		ad.code.SetText("again")
		f.frame()
		ad.claim.Click()
		f.frame()
		synctest.Wait()
		if n := len(appFB(a).claims()); n != 1 {
			t.Fatalf("%d claims started at once", n)
		}
		ad.code.SetText("")
		close(gate)
		settled(t, "done", func() bool { return !a.isBusy() })
		f.frame()
		f.frame()
		if ad.open {
			t.Fatal("the page stays open after a successful claim")
		}
		if c := appFB(a).claims()[0]; c.addr != "SQR1-EXAMPLE" || c.code != secret || c.label != "Home relay" {
			t.Fatalf("the engine got %+v", c)
		}
		if got := a.currentToast(); got != "Relay added" {
			t.Fatalf("toast %q", got)
		}
		// Nothing the UI keeps or shows holds the code or the address.
		for _, s := range []string{a.getErr(), a.currentToast(), ad.addr.Text(), ad.code.Text(), ad.name.Text(), a.rl.leftNote} {
			if strings.Contains(s, secret) || strings.Contains(s, "SQR1-") {
				t.Fatalf("a secret leaked into %q", s)
			}
		}
		if len(appFB(a).Relays()) != 1 {
			t.Fatal("the relay was not saved")
		}
	})
}

func TestClaimRelayErrorIsVerbatimAndTheCodeStillGone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := relayApp(nil, nil)
		appFB(a).claimErr = engine.ErrRelayUnreachable
		f := &settingsFrames{t: t, a: a}
		a.openAddRelay()
		f.frame()
		ad := &a.rl.add
		ad.addr.SetText("SQR1-EXAMPLE")
		ad.code.SetText("SECRETCODE")
		f.frame()
		ad.claim.Click()
		f.frame()
		settled(t, "the error", func() bool { return a.getErr() != "" })
		if a.getErr() != engine.ErrRelayUnreachable.Error() {
			t.Fatalf("%q", a.getErr())
		}
		f.frame()
		if !ad.open || ad.code.Text() != "" || ad.addr.Text() != "SQR1-EXAMPLE" {
			t.Fatalf("after a failure: open=%v code=%q addr=%q", ad.open, ad.code.Text(), ad.addr.Text())
		}
		if strings.Contains(a.getErr(), "SECRETCODE") || a.currentToast() != "" {
			t.Fatal("the error or a toast carries the code")
		}
		// Claim is off without both fields.
		ad.claim.Click()
		f.frame()
		if n := len(appFB(a).claims()); n != 1 {
			t.Fatalf("a claim without a code was sent (%d)", n)
		}
		// Back clears the form and the error.
		ad.back.Click()
		f.frame()
		if ad.open || ad.addr.Text() != "" || a.getErr() != "" {
			t.Fatal("back did not clear the page")
		}
	})
}

func TestClaimNeedsBothFields(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := relayApp(nil, nil)
		a.openAddRelay()
		a.rl.add.addr.SetText("SQR1-EXAMPLE")
		a.claim()
		synctest.Wait()
		if len(appFB(a).claims()) != 0 {
			t.Fatal("claimed without a code")
		}
	})
}

// ---- settings: Hosting ------------------------------------------------------

func hostingFrames(t *testing.T, relays []engine.RelayView) (*App, *settingsFrames) {
	a := settingsApp(pageHosting, func(s *engine.Snapshot) { *s = engine.Snapshot{} }, func(a *App) { appFB(a).relays = relays })
	f := &settingsFrames{t: t, a: a}
	f.frame()
	return a, f
}

func TestSettingsRelayRenameRemoveMoveStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rel := fakeRelays()
		rel[0].Hosting = true
		a, f := hostingFrames(t, rel)
		r1, r2 := a.relayRow("r1"), a.relayRow("r2")

		// Rename.
		r2.rename.Click()
		f.frame()
		if r2.mode != relayRowRenaming || r2.edit.Text() != longRelayName {
			t.Fatalf("mode %v text %q", r2.mode, r2.edit.Text())
		}
		r2.edit.SetText("  Weekend relay  ")
		f.frame()
		r2.save.Click()
		f.frame()
		settled(t, "rename", func() bool { return appFB(a).Relays()[1].Label == "Weekend relay" })
		// An empty name does not rename.
		r2.rename.Click()
		f.frame()
		r2.edit.SetText("   ")
		f.frame()
		r2.save.Click()
		f.frame()
		synctest.Wait()
		if appFB(a).Relays()[1].Label != "Weekend relay" {
			t.Fatal("renamed to nothing")
		}

		// Remove: asks first, Keep it cancels, a relay in use cannot be removed.
		r1.remove.Click()
		f.frame()
		if r1.mode != relayRowNormal {
			t.Fatal("the relay we host on can be removed")
		}
		r2.remove.Click()
		f.frame()
		if r2.mode != relayRowConfirming {
			t.Fatal("no question before removing")
		}
		r2.keep.Click()
		f.frame()
		if r2.mode != relayRowNormal || len(appFB(a).Relays()) != 2 {
			t.Fatal("Keep it removed the relay")
		}
		r2.remove.Click()
		f.frame()
		r2.confirm.Click()
		f.frame()
		settled(t, "remove", func() bool { return len(appFB(a).Relays()) == 1 })

		// Move and Stop.
		f.frame()
		r1.move.Click()
		f.frame()
		settled(t, "announce", func() bool { return appFB(a).Relays()[0].Announcing })
		f.frame()
		r1.stop.Click()
		f.frame()
		settled(t, "stop", func() bool { return !appFB(a).Relays()[0].Announcing })
	})
}

func TestSettingsHostingErrorIsShown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rel := fakeRelays()
		a, f := hostingFrames(t, rel)
		// The relay vanished while the user clicked Move.
		appFB(a).relays = nil
		a.bg(func() error { return appFB(a).AnnounceRelayMove("r1") })
		settled(t, "error", func() bool { return a.getErr() == engine.ErrNoRelay.Error() })
		f.frame()
		a.closeSettings()
		if a.getErr() != "" {
			t.Fatal("the error stays after leaving settings")
		}
	})
}

// Sweeps clicks over a page until until() holds, like the other settings tests.
func sweepClicks(a *App, w, h int, until func() bool, between func()) {
	f := &frames{w: w, h: h}
	f.frame(a)
	for y := 60; y < h-60 && !until(); y += 3 {
		for _, x := range []int{w - 50} {
			f.click(a, image.Pt(x, y))
			if between != nil {
				between()
			}
		}
	}
}

func TestSettingsPortSwitches(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, _ := hostingFrames(t, nil)
		sweepClicks(a, 420, 1200, func() bool { return a.cfg.Get().PortMapping == config.PortMappingOn }, nil)
		if a.cfg.Get().PortMapping != config.PortMappingOn {
			t.Fatal("the router switch never changed the setting")
		}
		settled(t, "the engine to be told", func() bool { return appFB(a).did("portmapping on") })
		// The random port.
		sweepClicks(a, 420, 1200, func() bool { return a.cfg.Get().RandomPort }, nil)
		s := a.cfg.Get()
		if !s.RandomPort || s.Port < config.RandomPortMin || s.Port > config.RandomPortMax {
			t.Fatalf("random port: %+v", s.Port)
		}
		// Turn the router switch off again with another sweep: it is the first row.
		sweepClicks(a, 420, 1200, func() bool { return a.cfg.Get().PortMapping == config.PortMappingOff }, nil)
		if a.cfg.Get().PortMapping != config.PortMappingOff {
			t.Fatal("could not switch it off")
		}
		settled(t, "off reaches the engine", func() bool { return appFB(a).did("portmapping off") })
	})
}

func TestSettingsPortEditorFollowsTheStoredPort(t *testing.T) {
	a, f := hostingFrames(t, nil)
	a.cfg.SetRandomPort(true)
	f.frame()
	f.frame()
	want := a.cfg.Get().PortString()
	if a.settings.port.Text() != want {
		t.Fatalf("editor %q, port %q", a.settings.port.Text(), want)
	}
	a.cfg.SetRandomPort(false)
	f.frame()
	f.frame()
	if a.settings.port.Text() != "7788" || a.cfg.Get().Port != 7788 {
		t.Fatalf("editor %q, port %d", a.settings.port.Text(), a.cfg.Get().Port)
	}
}

func TestSettingsSearchFindsRelayAndPortRows(t *testing.T) {
	for q, key := range map[string]string{
		"relay": "host.relays", "reset-owner": "host.relays", "move": "host.move", "announce": "host.move",
		"upnp": "host.map", "router": "host.map", "pcp": "host.map", "random": "host.random", "cgnat": "host.map",
	} {
		found := false
		for _, e := range searchSettings(q) {
			found = found || e.key == key
		}
		if !found {
			t.Errorf("%q does not find %s", q, key)
		}
	}
}

// ---- host panel and room ------------------------------------------------------

func TestMemberSwitchReachesTheBackendAndKeepsItsValue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sn := relayHostSnap(true, "")
		sn.Host.Members = sn.Host.Members[:1]
		sn.Host.Members[0].Key = [32]byte{3}
		sn.Host.Members[0].CanJoinWithoutOwner = true
		sn.Host.Invites = nil
		a := newShotApp(&fakeBackend{snap: sn})
		a.room.hostOpen = true
		reset := func() { a.inviteUI.open, a.rl.add.open, a.settings.open, a.room.hostOpen = false, false, false, true }
		// Stop at the click itself: the call to the backend comes later, from another
		// goroutine, and one more click would switch it back.
		sweepClicks(a, 420, 1300, func() bool {
			cj := a.rl.canJoin[[32]byte{3}]
			return cj != nil && !cj.changed.IsZero()
		}, reset)
		settled(t, "the backend to be told", func() bool { return appFB(a).did("canjoin 3 false") })
		if !appFB(a).did("canjoin 3 false") {
			t.Fatalf("the switch never reached the backend: %v err=%q", appFB(a).logged(), a.getErr())
		}
		// The snapshot still says true for a moment: the switch keeps what the user chose.
		f := &frames{w: 420, h: 1300}
		f.frame(a)
		if a.rl.canJoin[[32]byte{3}].b.Value {
			t.Fatal("the switch jumped back before the engine answered")
		}
	})
}

// However the calls are scheduled, the engine ends with the last choice.
func TestSwitchCallsEndWithTheNewestValue(t *testing.T) {
	var l latest[int]
	var got []int
	var calls []func() error
	for i := 1; i <= 3; i++ {
		calls = append(calls, l.set(i, func(v int) error { got = append(got, v); return nil }))
	}
	for i := len(calls) - 1; i >= 0; i-- { // the oldest click runs last
		_ = calls[i]()
	}
	if got[len(got)-1] != 3 {
		t.Fatalf("the engine ended with %d (calls %v)", got[len(got)-1], got)
	}
}

func TestRoomShowsOwnerAwayAndRelayName(t *testing.T) {
	plain := docRoom(false)
	away := plain
	away.OwnerAway, away.RelayRoom = true, true
	a := newShotApp(&fakeBackend{snap: plain})
	if n, m := len(a.roomNotices(plain)), len(a.roomNotices(away)); m != n+1 {
		t.Fatalf("notices %d -> %d", n, m)
	}
	own := relayHostSnap(true, "")
	if txt, _ := roomStatus(own); !strings.Contains(txt, "hosting on") || !strings.Contains(txt, "Home relay") {
		t.Fatalf("%q", txt)
	}
	local := docRoom(true)
	local.Host = hostView()
	if txt, _ := roomStatus(local); strings.Contains(txt, " on ") || !strings.Contains(txt, "hosting") {
		t.Fatalf("%q", txt)
	}
}

func TestLeavingAsOwnerOnARelaySaysItOnce(t *testing.T) {
	own := relayHostSnap(true, "")
	a := newShotApp(&fakeBackend{snap: own})
	f := &settingsFrames{t: t, a: a}
	f.frame()
	a.room.leave.Click()
	f.frame()
	if !strings.Contains(a.rl.leftNote, "stays open") || !a.cfg.Get().RelayLeaveHintShown {
		t.Fatalf("note %q, shown %v", a.rl.leftNote, a.cfg.Get().RelayLeaveHintShown)
	}
	a.rl.leftNote = ""
	a.room.leave.Click()
	f.frame()
	if a.rl.leftNote != "" {
		t.Fatal("said twice")
	}
	// A local host, and a guest, are not told.
	for _, sn := range []engine.Snapshot{docRoom(false), func() engine.Snapshot { s := docRoom(true); s.HostMode = engine.HostLocal; return s }()} {
		b := newShotApp(&fakeBackend{snap: sn})
		fb := &settingsFrames{t: t, a: b}
		fb.frame()
		b.room.leave.Click()
		fb.frame()
		if b.rl.leftNote != "" {
			t.Fatal("told without a relay")
		}
	}
}

func TestLeftNoteIsOneNoticeWithTheEndText(t *testing.T) {
	a := newShotApp(&fakeBackend{})
	a.rl.leftNote = "The room stays open on the relay for remembered friends."
	n := a.notices(engine.Snapshot{EndText: "You left the room."})
	if len(n) != 1 || !strings.Contains(n[0].msg, "You left the room.") || !strings.Contains(n[0].msg, "stays open") || !n[0].dismiss {
		t.Fatalf("%+v", n)
	}
	if n := a.notices(engine.Snapshot{}); len(n) != 1 || !n[0].dismiss {
		t.Fatalf("%+v", n)
	}
}

func TestPortStatusTexts(t *testing.T) {
	s := config.Default()
	cases := []struct {
		n    server.NetworkStatus
		want string
	}{
		{server.NetworkStatus{PortMap: server.PortMapMapped, PortMapMethod: "PCP", PortMapAddr: mustAP("203.0.113.5:7790")}, "opened UDP port 7790"},
		{server.NetworkStatus{PortMap: server.PortMapMapped, PortMapWarn: true}, "not confirmed"},
		{server.NetworkStatus{PortMap: server.PortMapFailed, PortMapError: "The router did not answer."}, "The router did not answer. Forward UDP port 7788"},
		{server.NetworkStatus{PortMap: server.PortMapLost}, "forgot"},
		{server.NetworkStatus{PortMap: server.PortMapSearching}, "Asking your router"},
		{server.NetworkStatus{PortMap: server.PortMapNotAsked}, "has not asked"},
		{server.NetworkStatus{PortMap: server.PortMapOff}, "is off"},
	}
	for _, c := range cases {
		got, _ := portStatusLine(c.n, 7788, s)
		if !strings.Contains(got, c.want) {
			t.Errorf("%v: %q does not contain %q", c.n.PortMap, got, c.want)
		}
		if strings.Contains(got, "203.0.113") {
			t.Errorf("an address in the status line: %q", got)
		}
	}
}

func TestUptimeText(t *testing.T) {
	for d, want := range map[time.Duration]string{
		30 * time.Second: "under a minute", 5 * time.Minute: "5 min", 125 * time.Minute: "2 h 5 min", 51 * time.Hour: "2 d 3 h",
	} {
		if got := uptimeText(d); got != want {
			t.Errorf("%v: %q want %q", d, got, want)
		}
	}
}

// The new pages must lay out in a narrow window with long names and error texts,
// and in a wide one, without a panic or an empty result.
func TestRelayPagesLayoutAtSeveralWidths(t *testing.T) {
	long := strings.Repeat("W", 200)
	relays := []engine.RelayView{{ID: "r1", Label: long, Hosting: true}, {ID: "r2", Label: "علی " + long, Announcing: true}}
	for _, w := range []int{300, 340, 420, 700} {
		for _, name := range []string{"new", "ask", "add", "hosting", "room", "home", "roomsheet", "relaysheet"} {
			a := relayApp(relays, func(s *config.Settings) { s.HostOn = "r1" })
			a.errMsg = engine.ErrRelayUnreachable.Error() + " " + long
			switch name {
			case "new":
				a.openNewRoom("r1")
				a.errMsg = engine.ErrRelayUnreachable.Error() + " " + long
			case "roomsheet":
				a.openRoomSheet("r1", fakeRoomID("r1"))
			case "relaysheet":
				a.openRelaySheet("r2")
			case "ask":
				a.rl.flow.page = flowPortAsk
			case "add":
				a.rl.add.open = true
			case "hosting":
				a.settings.open, a.settings.page = true, pageHosting
				a.relayRow("r1").mode = relayRowConfirming
				a.relayRow("r2").mode = relayRowRenaming
			case "room":
				sn := relayHostSnap(false, long)
				sn.Host.Relay.Label = long
				appFB(a).snap = sn
				a.room.hostOpen = true
			}
			f := &frames{w: w, h: 900}
			f.frame(a)
			f.frame(a)
		}
	}
}
