package ui

import (
	"testing"

	"squadvoice/internal/engine"
)

func TestRoomTitleShowsTheRoomName(t *testing.T) {
	sara := []engine.UserView{{Name: "Sara", Host: true}}
	for _, c := range []struct {
		snap engine.Snapshot
		want string
	}{
		{engine.Snapshot{Hosting: true, RoomName: "Games"}, ltr("Games")},
		{engine.Snapshot{Users: sara, RoomName: "بازی"}, ltr("بازی")},
		{engine.Snapshot{Hosting: true}, "Your room"},
		{engine.Snapshot{Users: sara}, ltr("Sara") + "'s room"},
		{engine.Snapshot{}, "Voice room"},
	} {
		if got := roomTitle(c.snap); got != c.want {
			t.Errorf("title %q, want %q", got, c.want)
		}
	}
}
