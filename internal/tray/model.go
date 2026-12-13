// Package tray puts a SquadVoice icon in the Windows notification area, with a
// menu, tooltip and balloon notifications. The model in this file is pure so it
// can be tested; the Win32 side is in tray_windows.go.
package tray

import (
	"strconv"
	"unicode/utf16"
)

// Menu command IDs.
const (
	CmdOpen = 1 + iota
	CmdMute
	CmdDeafen
	CmdLeave
	CmdStopShare
	CmdQuit
	CmdStopMusic
	CmdUpdate
)

// Commands that other processes (or tests) can post to the tray window.
const (
	MsgOpen  = 1
	MsgQuit  = 2
	MsgStats = 3
)

// State is what the menu, tooltip and icon depend on.
type State struct {
	InRoom bool
	// Connecting: a join is under way (before the host answers). Waiting: the
	// host has not admitted us yet. Reconnecting: the room was lost.
	Connecting   bool
	Reconnecting bool
	Waiting      bool
	Muted        bool
	Deafened     bool
	// ServerMuted: the host muted this user for everyone.
	ServerMuted bool
	// Talking: this user's voice is being sent right now (voice activation
	// above the threshold, or push-to-talk held).
	Talking bool
	People  int
	// Sharing: this user shares their screen.
	Sharing bool
	// PlayingMusic: this user plays an app's sound to the room (music player).
	PlayingMusic bool
	// UpdateReady: a verified update is waiting; the menu offers to restart.
	UpdateReady bool
}

// Item is one menu entry.
type Item struct {
	ID        int
	Text      string
	Disabled  bool
	Separator bool
	// Checked draws a checkmark: the toggle is on.
	Checked bool
}

// BuildMenu returns the right-click menu. The room commands exist only while
// in a room. Mute and Deafen are toggles: they keep their text and show a
// checkmark while on.
func BuildMenu(s State) []Item {
	items := []Item{{ID: CmdOpen, Text: "Open SquadVoice"}}
	if s.InRoom {
		items = append(items, Item{Separator: true},
			Item{ID: CmdMute, Text: "Mute", Checked: s.Muted || s.Deafened},
			Item{ID: CmdDeafen, Text: "Deafen", Checked: s.Deafened},
			Item{ID: CmdLeave, Text: "Leave room"})
		if s.Sharing {
			items = append(items, Item{ID: CmdStopShare, Text: "Stop sharing"})
		}
		if s.PlayingMusic {
			items = append(items, Item{ID: CmdStopMusic, Text: "Stop music"})
		}
	}
	if s.UpdateReady {
		items = append(items, Item{Separator: true}, Item{ID: CmdUpdate, Text: "Restart to update"})
	}
	return append(items, Item{Separator: true}, Item{ID: CmdQuit, Text: "Quit"})
}

// maxTooltip is the longest tooltip in UTF-16 units, without the terminator.
const maxTooltip = 127

// Tooltip is the hover text. It names the state the icon shows; it is cut to
// maxTooltip units if it would ever be longer.
func Tooltip(s State) string {
	t := tooltip(s)
	if u := utf16.Encode([]rune(t)); len(u) > maxTooltip {
		t = string(utf16.Decode(u[:maxTooltip-3])) + "..."
	}
	return t
}

func tooltip(s State) string {
	switch {
	case s.Reconnecting:
		return "SquadVoice - Reconnecting..."
	case s.Waiting:
		return "SquadVoice - Waiting for the host"
	case s.Connecting:
		return "SquadVoice - Connecting..."
	case !s.InRoom:
		return "SquadVoice"
	}
	t := "SquadVoice - In a room - " + strconv.Itoa(s.People) + " "
	if s.People == 1 {
		t += "person"
	} else {
		t += "people"
	}
	switch {
	case s.Deafened:
		t += " - Deafened"
	case s.Muted:
		t += " - Muted"
	}
	if s.ServerMuted {
		t += " - Muted by host"
	}
	if s.Talking && !s.Muted && !s.Deafened && !s.ServerMuted {
		t += " - Talking"
	}
	if s.Sharing {
		t += " - Sharing screen"
	}
	if s.PlayingMusic {
		t += " - Playing music"
	}
	return t
}
