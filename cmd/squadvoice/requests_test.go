package main

import (
	"slices"
	"testing"

	"squadvoice/internal/e2e"
	"squadvoice/internal/engine"
)

// A balloon per person and room, naming the room and never the safety code.
func TestNewRequestsBalloons(t *testing.T) {
	req := func(room byte, id uint32, name, roomName string) engine.JoinRequest {
		return engine.JoinRequest{Ref: engine.RequestRef{Relay: "r", Room: e2e.RoomID{room}, ID: id},
			RoomName: roomName, Name: name, SafetyCode: "K3QD-8M2V"}
	}
	seen := map[engine.RequestRef]bool{}
	// The same number in two rooms is two people.
	both := []engine.JoinRequest{req(1, 7, "Bob", "Games"), req(2, 7, "Bob", "Work")}
	if got, want := newRequests(seen, both), []string{"Bob wants to join Games", "Bob wants to join Work"}; !slices.Equal(got, want) {
		t.Fatalf("%q", got)
	}
	if got := newRequests(seen, both); got != nil {
		t.Fatalf("said twice: %q", got)
	}
	// Who left and waits again is said again; a room on this PC has no name.
	newRequests(seen, both[1:])
	if got := newRequests(seen, append(both, req(3, 1, "Sara", ""))); !slices.Equal(got, []string{"Bob wants to join Games", "Sara wants to join"}) {
		t.Fatalf("%q", got)
	}
}
