package ui

import (
	"image"
	"strings"
	"testing"
	"testing/synctest"

	"gioui.org/io/key"

	"squadvoice/internal/engine"
	"squadvoice/internal/server"
)

// press sends a key press to the window and lays out one frame.
func (f *frames) press(a layouter, name key.Name) {
	f.r.Queue(key.Event{Name: name, State: key.Press})
	f.frame(a)
}

// calmApp is a room app (guest or host) without pending requests.
func calmApp(host bool) (*App, *fakeBackend) {
	sn := busyRoom(host)
	if host {
		sn.Host.Pending = nil
	}
	a := roomApp(sn)
	return a, a.be.(*fakeBackend)
}

// reset puts back the state that a stray click of a sweep may have changed.
func (a *App) resetForSweep(sheet int) {
	a.settings.open = false
	a.inviteUI.open = false
	a.share.sheet = sheetNone
	a.room.hostOpen = false
	a.room.sheet.id = sheet
	a.viewers.mu.Lock()
	a.viewers.pending = map[uint8]bool{3: true} // a click on Watch must not open a window
	a.viewers.mu.Unlock()
}

// sweep clicks along the vertical line x from y0 to y1, twice per point (the
// removal asks for a second click), until done reports true. pre runs before
// the first click of a point.
func sweep(f *frames, a layouter, x, y0, y1, step int, pre func(), done func() bool) bool {
	for y := y0; y < y1; y += step {
		if pre != nil {
			pre()
		}
		f.click(a, image.Pt(x, y))
		f.click(a, image.Pt(x, y))
		if done() {
			return true
		}
	}
	return false
}

func TestRowClickOpensTheUserSheet(t *testing.T) {
	a, _ := calmApp(false)
	f := &frames{w: 420, h: 640}
	f.frame(a)
	opened := map[int]bool{}
	for y := 60; y < 440; y += 6 {
		f.click(a, image.Pt(200, y))
		if id := a.room.sheet.id; id >= 0 {
			opened[id] = true
			a.closeUserSheet()
		}
	}
	// Everyone but you has a sheet; your own row has none.
	for _, id := range []int{2, 3, 4, 5, 6} {
		if !opened[id] {
			t.Errorf("no sheet for user %d (opened %v)", id, opened)
		}
	}
	if opened[1] {
		t.Error("your own row opened a sheet")
	}
}

func TestUserSheetClosesWithEscAndScrim(t *testing.T) {
	a, _ := calmApp(false)
	f := &frames{w: 420, h: 700}
	a.openUserSheet(3)
	f.frame(a)
	if !a.userSheetOpen() {
		t.Fatal("the sheet is not open")
	}
	f.press(a, key.NameEscape)
	if a.userSheetOpen() {
		t.Fatal("Esc did not close the sheet")
	}
	// Esc without a sheet does nothing to the room.
	f.press(a, key.NameEscape)
	if a.settings.open || a.room.hostOpen {
		t.Fatal("Esc changed the room")
	}
	// A click on the scrim, above the sheet, closes it.
	a.openUserSheet(3)
	f.frame(a)
	f.click(a, image.Pt(f.w/2, 20))
	if a.userSheetOpen() {
		t.Fatal("a click on the scrim did not close the sheet")
	}
	// A click inside the sheet does not close it.
	a.openUserSheet(3)
	f.frame(a)
	f.click(a, image.Pt(f.w/2, f.h-30))
	if !a.userSheetOpen() {
		t.Fatal("a click inside the sheet closed it")
	}
	// The sheet goes when its person leaves the room, and for a room that ended.
	a.be.(*fakeBackend).snap.Users = a.be.(*fakeBackend).snap.Users[:2]
	f.frame(a)
	if a.userSheetOpen() {
		t.Fatal("the sheet of a person who left stays")
	}
}

func TestUserSheetHostSectionOnlyForTheHost(t *testing.T) {
	sn := busyRoom(false)
	u := sn.Users[2]
	forYou, asHost := userActions(sn, u, false)
	if len(asHost) != 0 {
		t.Fatalf("a guest sees host actions: %+v", asHost)
	}
	if len(forYou) != 2 || forYou[0].label != "Watch screen" || forYou[1].label != "Mute for me" {
		t.Fatalf("for you: %+v", forYou)
	}
	// What the sheet shows for a quiet person: no watch row.
	forYou, _ = userActions(sn, sn.Users[1], false)
	if len(forYou) != 1 || forYou[0].label != "Mute for me" {
		t.Fatalf("for you (not sharing): %+v", forYou)
	}

	hs := busyRoom(true)
	hs.Music = musicSnap(true, listening).Music
	hs.Music.PlayerID = 3
	u = hs.Users[2]
	_, asHost = userActions(hs, u, false)
	var labels []string
	for _, act := range asHost {
		labels = append(labels, act.label)
	}
	want := "Mute for everyone|Stop their screen share|Stop their music|Remove from room"
	if got := strings.Join(labels, "|"); got != want {
		t.Fatalf("host actions %q, want %q", got, want)
	}
	if !asHost[len(asHost)-1].danger {
		t.Fatal("the removal is not marked as dangerous")
	}
	// Only while they share, only while they play.
	_, asHost = userActions(hs, hs.Users[1], false)
	if len(asHost) != 2 || asHost[1].act != actKick {
		t.Fatalf("a quiet person's host actions: %+v", asHost)
	}
	hs.Users[1].ServerMuted = true
	if _, asHost = userActions(hs, hs.Users[1], true); asHost[0].label != "Unmute for everyone" || !strings.HasPrefix(asHost[1].label, "Click again") {
		t.Fatalf("muted / confirming: %+v", asHost)
	}
	// Your own music has no "stop their music" row for the host's own row.
	hs.Music = musicSnap(true, playing).Music
	if _, asHost = userActions(hs, hs.Users[0], false); len(asHost) != 2 {
		t.Fatalf("own music: %+v", asHost)
	}
}

func TestUserSheetGuestSweepNeverReachesHostActions(t *testing.T) {
	a, fb := calmApp(false)
	a.be.(*fakeBackend).snap.Users[2].Sharing = true
	f := &frames{w: 420, h: 700}
	f.frame(a)
	sweep(f, a, 210, 0, f.h, 5, func() { a.resetForSweep(3) }, func() bool { return false })
	sweep(f, a, 60, 0, f.h, 5, func() { a.resetForSweep(3) }, func() bool { return false })
	// The for-you rows did work ...
	if !fb.did("mute 3 true") {
		t.Fatalf("mute for me never reached the backend: %v", fb.logged())
	}
	// ... and nothing of the host's did.
	for _, c := range fb.logged() {
		for _, bad := range []string{"smute", "kick", "stopshare"} {
			if strings.HasPrefix(c, bad) {
				t.Fatalf("a guest did %q", c)
			}
		}
	}
	if c := strings.Join(fb.music.called(), ","); strings.Contains(c, "stop user") {
		t.Fatalf("a guest stopped someone's music: %s", c)
	}
}

func TestUserSheetActionsReachTheBackend(t *testing.T) {
	sn := busyRoom(true)
	sn.Host.Pending = nil
	sn.Music = musicSnap(true, listening).Music
	sn.Music.PlayerID, sn.Music.PlayerName = 3, "Ali"
	a := roomApp(sn)
	fb := a.be.(*fakeBackend)
	f := &frames{w: 420, h: 800}
	f.frame(a)
	for _, x := range []int{210, 300, 60} {
		sweep(f, a, x, 0, f.h, 4, func() { a.resetForSweep(3) }, func() bool { return false })
	}
	for _, want := range []string{"mute 3 true", "smute 3 true", "stopshare 3", "kick 3"} {
		if !fb.did(want) {
			t.Errorf("%q never reached the backend: %v", want, fb.logged())
		}
	}
	vol := false
	for _, c := range fb.logged() {
		vol = vol || strings.HasPrefix(c, "volume 3 ")
	}
	if !vol {
		t.Errorf("the volume slider never reached the backend: %v", fb.logged())
	}
	if !strings.Contains(strings.Join(fb.music.called(), ","), "stop user 3") {
		t.Errorf("stop their music never reached the backend: %v", fb.music.called())
	}
}

func TestKickAsksTwice(t *testing.T) {
	a, fb := calmApp(true)
	f := &frames{w: 420, h: 800}
	a.openUserSheet(2)
	f.frame(a)
	// Find the row of the removal: the click that arms the confirmation.
	row := a.room.userRowOf(2)
	armed := false
	var at image.Point
	for y := f.h - 40; y > f.h/2 && !armed; y -= 4 {
		a.resetForSweep(2)
		f.click(a, image.Pt(210, y))
		if row.confirm {
			armed, at = true, image.Pt(210, y)
		}
	}
	if !armed {
		t.Fatalf("no click armed the removal: %v", fb.logged())
	}
	if fb.did("kick 2") {
		t.Fatal("the first click removed the person")
	}
	f.click(a, at)
	if !fb.did("kick 2") {
		t.Fatalf("the second click did not remove the person: %v", fb.logged())
	}
	if a.userSheetOpen() {
		t.Fatal("the sheet stays open after the removal")
	}
}

func TestWatchRowOpensNoSheetForYourself(t *testing.T) {
	// The LIVE chip of your own row is a label, not a button.
	a := roomApp(sharingSnap(false, false))
	f := &frames{w: 420, h: 640}
	f.frame(a)
	for x := 300; x < 410; x += 6 {
		f.click(a, image.Pt(x, 60+25))
	}
	if a.userSheetOpen() || a.viewers.has(1) {
		t.Fatal("a click on your own row did something")
	}
}

func TestCrownBadgeCountsPendingRequests(t *testing.T) {
	sn := busyRoom(true)
	if hostBadge(sn) != 0 {
		t.Fatalf("badge %d without requests", hostBadge(sn))
	}
	sn.Host.Pending = []server.PendingInfo{{ID: 7, Name: "Dara"}}
	if hostBadge(sn) != 1 {
		t.Fatalf("badge %d with one request", hostBadge(sn))
	}
	sn.Host.Pending = append(sn.Host.Pending, server.PendingInfo{ID: 8}, server.PendingInfo{ID: 9})
	if hostBadge(sn) != 3 || badgeText(3) != "3" {
		t.Fatalf("badge %d, text %q", hostBadge(sn), badgeText(3))
	}
	if badgeText(10) != "9+" || badgeText(9) != "9" {
		t.Fatalf("long queues: %q %q", badgeText(9), badgeText(10))
	}
	// A guest has no crown and so no badge, whatever the snapshot says.
	g := busyRoom(false)
	g.Host = &engine.HostView{Pending: sn.Host.Pending}
	if hostBadge(g) != 0 {
		t.Fatalf("guest badge %d", hostBadge(g))
	}
	if hostBadge(engine.Snapshot{Hosting: true}) != 0 {
		t.Fatal("badge without a host view")
	}
}

func TestHeaderStatusAndTitle(t *testing.T) {
	g := busyRoom(false)
	if s, _ := roomStatus(g); s != "6 here" {
		t.Errorf("guest status %q", s)
	}
	h := busyRoom(true)
	if s, _ := roomStatus(h); s != "6 here · hosting" {
		t.Errorf("host status %q", s)
	}
	h.Phase = engine.PhaseReconnecting
	if s, _ := roomStatus(h); s != "Reconnecting…" {
		t.Errorf("reconnecting status %q", s)
	}
	if roomTitle(h) != "Your room" || roomTitle(g) != "‎Sara's room" {
		t.Errorf("titles %q %q", roomTitle(h), roomTitle(g))
	}
}

func TestCrownOpensAndClosesTheHostPanel(t *testing.T) {
	a, _ := calmApp(true)
	f := &frames{w: 420, h: 900}
	f.frame(a)
	crown := headerButtonPoint(f.w, 2)
	f.click(a, crown)
	if !a.room.hostOpen {
		t.Fatal("the crown did not open the host panel")
	}
	f.click(a, image.Pt(pagePad+21, 12+21)) // the back arrow of the page
	if a.room.hostOpen {
		t.Fatal("the back arrow did not close the host panel")
	}
	f.click(a, crown)
	f.press(a, key.NameEscape)
	if a.room.hostOpen {
		t.Fatal("Esc did not close the host panel")
	}
	// A guest has no panel, even when the flag is set.
	g, _ := calmApp(false)
	g.room.hostOpen = true
	(&frames{w: 420, h: 640}).frame(g)
	if g.room.hostOpen {
		t.Fatal("a guest has the host panel open")
	}
}

func TestHostPanelInvitesLockAndDevices(t *testing.T) {
	sn := busyRoom(true)
	sn.Host = hostView()
	sn.Host.Pending = nil
	a := roomApp(sn)
	fb := a.be.(*fakeBackend)
	a.room.hostOpen = true
	f := &frames{w: 420, h: 900}
	f.frame(a)

	// The lock toggle sits at the right of its card.
	closeDialog := func() { a.inviteUI.open = false } // a stray click may open it
	if !sweep(f, a, f.w-pagePad-14-20, 60, f.h-170, 4, closeDialog, func() bool { return fb.did("lock true") }) {
		t.Fatalf("the lock toggle did not reach the backend: %v", fb.logged())
	}
	// Create invite opens the dialog, and the dialog creates it.
	opened := false
	for y := 60; y < f.h-170 && !opened; y += 4 {
		f.click(a, image.Pt(f.w/2, y))
		opened = a.inviteUI.open
	}
	if !opened {
		t.Fatal("Create invite did not open the dialog")
	}
	made := func() bool {
		for _, c := range fb.logged() {
			if strings.HasPrefix(c, "invite ") {
				return true
			}
		}
		return false
	}
	for y := 200; y < f.h-170 && !made(); y += 4 {
		f.click(a, image.Pt(f.w-80, y))
	}
	if !made() {
		t.Fatalf("the dialog did not create an invite: %v", fb.logged())
	}
	if a.inviteUI.open {
		t.Fatal("the dialog stays open")
	}
	// An active invite is revoked with its bin button, a remembered device is
	// forgotten with Remove.
	if !sweep(f, a, 360, 60, f.h-170, 4, nil, func() bool { return fb.did("revoke 1") }) {
		t.Fatalf("revoke never reached the backend: %v", fb.logged())
	}
	if !sweep(f, a, 350, 60, f.h-170, 4, nil, func() bool { return fb.did("forget 9") }) {
		t.Fatalf("Remove never reached the backend: %v", fb.logged())
	}
}

func TestJoinRequestCardButtons(t *testing.T) {
	synctest.Test(t, joinRequestCardButtons)
}

func joinRequestCardButtons(t *testing.T) {
	sn := busyRoom(true)
	sn.Host.Pending = []server.PendingInfo{{ID: 7, Name: "Dara", SafetyCode: "K3QD-8M2V", Fingerprint: "A1B2-C3D4-E5F6"}}
	for _, c := range []struct {
		name string
		x    int
		want string
	}{
		{"Allow remembers", 90, "allow 7 remember=true"},
		{"Allow once", 210, "allow 7 remember=false"},
		{"Deny", 340, "deny 7"},
	} {
		a := roomApp(sn)
		fb := a.be.(*fakeBackend)
		f := &frames{w: 420, h: 700}
		settle(f, a)
		ok := false
		for y := 100; y < 330 && !ok; y += 3 {
			a.resetForSweep(-1)
			f.click(a, image.Pt(c.x, y))
			synctest.Wait() // the answer goes off the UI goroutine
			ok = fb.did(c.want)
		}
		if !ok {
			t.Errorf("%s: %q never reached the backend: %v", c.name, c.want, fb.logged())
		}
		for _, other := range fb.logged() {
			if other != c.want {
				t.Errorf("%s: also did %q", c.name, other)
			}
		}
	}
}

func TestOnlyTheFirstRequestHasACard(t *testing.T) {
	synctest.Test(t, onlyTheFirstRequestHasACard)
}

func onlyTheFirstRequestHasACard(t *testing.T) {
	sn := busyRoom(true)
	sn.Host.Pending = hostView().Pending
	a := roomApp(sn)
	f := &frames{w: 420, h: 700}
	settle(f, a)
	fb := a.be.(*fakeBackend)
	for y := 100; y < 330; y += 3 {
		a.resetForSweep(-1)
		f.click(a, image.Pt(340, y))
		synctest.Wait()
	}
	if !fb.did("deny 7") || fb.did("deny 8") {
		t.Fatalf("the queue: %v", fb.logged())
	}
}

// The sheet of a person is chosen before the roster reads its clicks, so the
// frame that handles the click must ask for the next one at once; before, the
// sheet showed (and hid) only on the next unrelated redraw.
func TestUserSheetRedrawsAtOnce(t *testing.T) {
	a, _ := calmApp(false)
	f := &frames{w: 420, h: 700}
	f.frame(a)
	f.frame(a)
	if _, ok := f.r.WakeupTime(); ok {
		t.Fatal("an idle room asks for frames; the test cannot tell")
	}
	a.room.userRowOf(3).click.Click()
	f.frame(a)
	if !a.userSheetOpen() {
		t.Fatal("the click did not open the sheet")
	}
	if _, ok := f.r.WakeupTime(); !ok {
		t.Fatal("opening the sheet did not ask for a new frame")
	}
	f.frame(a) // the sheet is drawn
	if _, ok := f.r.WakeupTime(); ok {
		t.Fatal("an open sheet keeps asking for frames")
	}
	f.press(a, key.NameEscape)
	if a.userSheetOpen() {
		t.Fatal("Esc did not close the sheet")
	}
	if _, ok := f.r.WakeupTime(); !ok {
		t.Fatal("closing the sheet did not ask for a new frame")
	}
}
