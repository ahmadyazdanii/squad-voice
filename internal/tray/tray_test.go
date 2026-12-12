package tray

import "testing"

func texts(items []Item) []string {
	var out []string
	for _, it := range items {
		if it.Separator {
			out = append(out, "-")
		} else {
			out = append(out, it.Text)
		}
	}
	return out
}

func eq(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestMenuOutsideRoom(t *testing.T) {
	got := texts(BuildMenu(State{}))
	if !eq(got, []string{"Open SquadVoice", "-", "Quit"}) {
		t.Fatalf("%v", got)
	}
}

func TestMenuInRoom(t *testing.T) {
	got := texts(BuildMenu(State{InRoom: true}))
	want := []string{"Open SquadVoice", "-", "Mute", "Deafen", "Leave room", "-", "Quit"}
	if !eq(got, want) {
		t.Fatalf("%v", got)
	}
	got = texts(BuildMenu(State{InRoom: true, Muted: true}))
	if got[2] != "Unmute" || got[3] != "Deafen" {
		t.Fatalf("%v", got)
	}
	got = texts(BuildMenu(State{InRoom: true, Muted: true, Deafened: true}))
	if got[2] != "Unmute" || got[3] != "Undeafen" {
		t.Fatalf("%v", got)
	}
}

func TestMenuWhileSharing(t *testing.T) {
	got := texts(BuildMenu(State{InRoom: true, Sharing: true}))
	want := []string{"Open SquadVoice", "-", "Mute", "Deafen", "Leave room", "Stop sharing", "-", "Quit"}
	if !eq(got, want) {
		t.Fatalf("%v", got)
	}
	// Sharing outside a room cannot happen; the item must not show.
	if got := texts(BuildMenu(State{Sharing: true})); !eq(got, []string{"Open SquadVoice", "-", "Quit"}) {
		t.Fatalf("%v", got)
	}
}

func TestTooltip(t *testing.T) {
	cases := map[string]State{
		"SquadVoice":                                                 {},
		"SquadVoice - In a room - 3 people":                          {InRoom: true, People: 3},
		"SquadVoice - In a room - 1 person - Muted":                  {InRoom: true, People: 1, Muted: true},
		"SquadVoice - In a room - 2 people - Deafened":               {InRoom: true, People: 2, Muted: true, Deafened: true},
		"SquadVoice - In a room - 2 people - Sharing screen":         {InRoom: true, People: 2, Sharing: true},
		"SquadVoice - In a room - 2 people - Muted - Sharing screen": {InRoom: true, People: 2, Muted: true, Sharing: true},
		"SquadVoice - Reconnecting...":                               {InRoom: true, Reconnecting: true},
		"SquadVoice - Waiting for the host":                          {Waiting: true},
	}
	for want, s := range cases {
		if got := Tooltip(s); got != want {
			t.Errorf("%+v: got %q want %q", s, got, want)
		}
	}
}
