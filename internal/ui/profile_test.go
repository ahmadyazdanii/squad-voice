package ui

import (
	"strings"
	"testing"
	"testing/synctest"

	"gioui.org/io/key"

	"squadvoice/internal/engine"
	"squadvoice/internal/proto"
)

// The name is changed in Settings, on the Profile page. All names are made up.

// typeName replaces the text of the focused name field.
func typeName(a *App, f *frames, name string) {
	f.r.Queue(key.EditEvent{Range: key.Range{Start: 0, End: a.home.name.Len()}, Text: name})
	f.frame(a)
	f.frame(a)
}

// focusName gives the name field the keyboard.
func focusName(t *testing.T, a *App, f *frames) {
	t.Helper()
	p := placedOn(f)
	f.click(a, middle(p.one(t, "nameField")).Div(2))
}

func openProfile(a *App, f *frames) {
	a.openSettings()
	f.frame(a)
	a.settings.homeBtn[pageProfile].Click()
	f.frame(a)
	synctest.Wait()
	f.frame(a)
}

func TestHomeHeaderHasNoName(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := roomsApp(nil, nil)
		f := tall()
		shownHome(a, f)
		hasNot(t, f, "Alex")
		has(t, f, "SquadVoice")
	})
}

func TestChangingTheNameOnTheProfilePage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := roomsApp(nil, nil)
		f := &frames{w: 420, h: 900}
		openProfile(a, f)
		if a.settings.page != pageProfile {
			t.Fatal("the Profile row did not open its page")
		}
		has(t, f, "Friends see this name in a room.")
		hasNot(t, f, "the next time you enter a room")

		focusName(t, a, f)
		typeName(a, f, "  Sam ")
		if got := a.cfg.Get().Name; got != "Sam" {
			t.Fatalf("saved %q", got)
		}
		// Enter leaves the field and stays on the page.
		f.r.Queue(key.EditEvent{Range: key.Range{Start: 6, End: 6}, Text: "\n"})
		f.frame(a)
		f.frame(a)
		if a.settings.page != pageProfile || f.r.Source().Focused(&a.home.name) {
			t.Fatal("Enter did not just leave the field")
		}
		// Escape goes back and keeps the name.
		focusName(t, a, f)
		typeName(a, f, "مریم احمدی")
		f.press(a, key.NameEscape)
		f.frame(a)
		if !a.settings.open || a.settings.page != pageHome || a.cfg.Get().Name != "مریم احمدی" {
			t.Fatal(a.settings.open, a.settings.page, a.cfg.Get().Name)
		}
		has(t, f, "مریم احمدی") // the summary of the row

		openProfile(a, f)
		if got := a.home.name.Text(); got != "مریم احمدی" {
			t.Fatalf("reopened with %q", got)
		}
		focusName(t, a, f)
		typeName(a, f, strings.Repeat("x", 40))
		if got := a.cfg.Get().Name; len(got) > 24 {
			t.Fatalf("a name of %d bytes", len(got))
		}
		// Empty means the default name.
		typeName(a, f, "")
		if got := a.cfg.Get().Name; got != proto.DefaultName {
			t.Fatalf("saved %q", got)
		}
		a.settingsBack()
		f.frame(a)
		has(t, f, proto.DefaultName)
	})
}

func TestProfileInARoomSaysWhenTheNameShows(t *testing.T) {
	for _, phase := range []engine.Phase{engine.PhaseConnecting, engine.PhaseWaiting, engine.PhaseConnected, engine.PhaseReconnecting} {
		synctest.Test(t, func(t *testing.T) {
			a := newShotApp(&fakeBackend{snap: engine.Snapshot{Phase: phase}})
			f := &frames{w: 420, h: 900}
			openProfile(a, f)
			has(t, f, "Your new name shows the next time you enter a room.")
		})
	}
}

// First start and Profile show the same name, whichever changed it.
func TestFirstStartAndProfileShareTheName(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := newShotApp(&fakeBackend{})
		f := &frames{w: 420, h: 900}
		shownHome(a, f)
		has(t, f, "Your name")
		focusName(t, a, f)
		typeName(a, f, "Sara ")
		openProfile(a, f)
		if got := a.home.name.Text(); got != "Sara" {
			t.Fatalf("Profile shows %q", got)
		}
		focusName(t, a, f)
		typeName(a, f, "Nima")
		a.closeSettings()
		f.frame(a)
		f.frame(a)
		if got := a.home.name.Text(); got != "Nima" || a.cfg.Get().Name != "Nima" {
			t.Fatalf("first start shows %q, stored %q", got, a.cfg.Get().Name)
		}
	})
}

func TestSearchFindsTheName(t *testing.T) {
	for _, q := range []string{"name", "nickname", "profile", "display", "avatar", "rename", "user"} {
		found := false
		for _, e := range searchSettings(q) {
			found = found || e.key == "prof.name" && e.page == pageProfile
		}
		if !found {
			t.Errorf("%q does not find the name", q)
		}
	}
}
