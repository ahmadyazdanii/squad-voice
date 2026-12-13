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

func checks(items []Item) map[int]bool {
	m := map[int]bool{}
	for _, it := range items {
		if it.ID != 0 {
			m[it.ID] = it.Checked
		}
	}
	return m
}

func TestMenuInRoom(t *testing.T) {
	got := texts(BuildMenu(State{InRoom: true}))
	want := []string{"Open SquadVoice", "-", "Mute", "Deafen", "Leave room", "-", "Quit"}
	if !eq(got, want) {
		t.Fatalf("%v", got)
	}
	// Mute and Deafen keep their text and show a checkmark while on.
	cases := []struct {
		s          State
		mute, deaf bool
	}{
		{State{InRoom: true}, false, false},
		{State{InRoom: true, Muted: true}, true, false},
		{State{InRoom: true, Muted: true, Deafened: true}, true, true},
		{State{InRoom: true, Deafened: true}, true, true},
	}
	for _, c := range cases {
		items := BuildMenu(c.s)
		if got := texts(items); !eq(got, want) {
			t.Fatalf("%+v: %v", c.s, got)
		}
		ck := checks(items)
		if ck[CmdMute] != c.mute || ck[CmdDeafen] != c.deaf || ck[CmdLeave] || ck[CmdOpen] {
			t.Errorf("%+v: checks %v", c.s, ck)
		}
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
		"SquadVoice":                                                   {},
		"SquadVoice - In a room - 3 people":                            {InRoom: true, People: 3},
		"SquadVoice - In a room - 1 person - Muted":                    {InRoom: true, People: 1, Muted: true},
		"SquadVoice - In a room - 2 people - Deafened":                 {InRoom: true, People: 2, Muted: true, Deafened: true},
		"SquadVoice - In a room - 2 people - Sharing screen":           {InRoom: true, People: 2, Sharing: true},
		"SquadVoice - In a room - 2 people - Muted - Sharing screen":   {InRoom: true, People: 2, Muted: true, Sharing: true},
		"SquadVoice - Reconnecting...":                                 {InRoom: true, Reconnecting: true},
		"SquadVoice - Waiting for the host":                            {Waiting: true},
		"SquadVoice - Connecting...":                                   {Connecting: true},
		"SquadVoice - In a room - 2 people - Muted by host":            {InRoom: true, People: 2, ServerMuted: true},
		"SquadVoice - In a room - 2 people - Talking":                  {InRoom: true, People: 2, Talking: true},
		"SquadVoice - In a room - 2 people - Talking - Sharing screen": {InRoom: true, People: 2, Talking: true, Sharing: true},
	}
	for want, s := range cases {
		if got := Tooltip(s); got != want {
			t.Errorf("%+v: got %q want %q", s, got, want)
		}
	}
}

func TestTooltipLength(t *testing.T) {
	s := State{InRoom: true, People: 100, Muted: true, Deafened: true, ServerMuted: true, Sharing: true}
	if got := Tooltip(s); len(got) > maxTooltip {
		t.Fatalf("%d chars: %q", len(got), got)
	}
	// The cut applies to anything the model might produce.
	if got := Tooltip(State{InRoom: true, People: 1 << 40}); len(got) > maxTooltip {
		t.Fatal(got)
	}
}

func TestMenuAndTooltipWhilePlayingMusic(t *testing.T) {
	got := texts(BuildMenu(State{InRoom: true, PlayingMusic: true}))
	want := []string{"Open SquadVoice", "-", "Mute", "Deafen", "Leave room", "Stop music", "-", "Quit"}
	if !eq(got, want) {
		t.Fatalf("%v", got)
	}
	if got := texts(BuildMenu(State{PlayingMusic: true})); !eq(got, []string{"Open SquadVoice", "-", "Quit"}) {
		t.Fatalf("outside a room: %v", got)
	}
	if got := Tooltip(State{InRoom: true, People: 2, PlayingMusic: true}); got != "SquadVoice - In a room - 2 people - Playing music" {
		t.Fatalf("%q", got)
	}
	if got := Tooltip(State{InRoom: true, People: 2, Sharing: true, PlayingMusic: true, Talking: true}); got != "SquadVoice - In a room - 2 people - Talking - Sharing screen - Playing music" {
		t.Fatalf("%q", got)
	}
	s := State{InRoom: true, People: 100, Muted: true, Deafened: true, ServerMuted: true, Sharing: true, PlayingMusic: true}
	if got := Tooltip(s); len(got) > maxTooltip {
		t.Fatalf("%d chars: %q", len(got), got)
	}
}

func TestMenuUpdateItem(t *testing.T) {
	got := texts(BuildMenu(State{UpdateReady: true}))
	if !eq(got, []string{"Open SquadVoice", "-", "Restart to update", "-", "Quit"}) {
		t.Fatalf("%v", got)
	}
	got = texts(BuildMenu(State{InRoom: true, UpdateReady: true}))
	if got[len(got)-2] != "Restart to update" && got[len(got)-3] != "Restart to update" {
		t.Fatalf("%v", got)
	}
	for _, it := range BuildMenu(State{}) {
		if it.ID == CmdUpdate {
			t.Fatal("update item without an update")
		}
	}
}
