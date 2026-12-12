// Package tray puts a SquadVoice icon in the Windows notification area, with a
// menu, tooltip and balloon notifications. The model in this file is pure so it
// can be tested; the Win32 side is in tray_windows.go.
package tray

import "strconv"

// Menu command IDs.
const (
	CmdOpen = 1 + iota
	CmdMute
	CmdDeafen
	CmdLeave
	CmdStopShare
	CmdQuit
)

// Commands that other processes (or tests) can post to the tray window.
const (
	MsgOpen  = 1
	MsgQuit  = 2
	MsgStats = 3
)

// State is what the menu and tooltip depend on.
type State struct {
	InRoom       bool
	Reconnecting bool
	Waiting      bool
	Muted        bool
	Deafened     bool
	People       int
	// Sharing: this user shares their screen.
	Sharing bool
}

// Item is one menu entry.
type Item struct {
	ID        int
	Text      string
	Disabled  bool
	Separator bool
}

// BuildMenu returns the right-click menu. The room commands exist only while
// in a room.
func BuildMenu(s State) []Item {
	items := []Item{{ID: CmdOpen, Text: "Open SquadVoice"}}
	if s.InRoom {
		mute, deaf := "Mute", "Deafen"
		if s.Muted && !s.Deafened {
			mute = "Unmute"
		}
		if s.Deafened {
			deaf = "Undeafen"
			mute = "Unmute"
		}
		items = append(items, Item{Separator: true},
			Item{ID: CmdMute, Text: mute},
			Item{ID: CmdDeafen, Text: deaf},
			Item{ID: CmdLeave, Text: "Leave room"})
		if s.Sharing {
			items = append(items, Item{ID: CmdStopShare, Text: "Stop sharing"})
		}
	}
	return append(items, Item{Separator: true}, Item{ID: CmdQuit, Text: "Quit"})
}

// Tooltip is the hover text (at most 127 UTF-16 units; this is far shorter).
func Tooltip(s State) string {
	switch {
	case s.Reconnecting:
		return "SquadVoice - Reconnecting..."
	case s.Waiting:
		return "SquadVoice - Waiting for the host"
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
	if s.Sharing {
		t += " - Sharing screen"
	}
	return t
}
