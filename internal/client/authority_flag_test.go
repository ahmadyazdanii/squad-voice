package client

import (
	"testing"
	"time"

	"squadvoice/internal/proto"
)

// The owner flag of a user in the shown roster is the signed list's word, not
// the forwarder's: a forwarder that flags a member as the host shows nothing.
func TestShownOwnerFlagComesFromTheSignedList(t *testing.T) {
	Bubble(t, func(t *testing.T) {
		l, _, ann, bob, _, docs := ownedLab(t)
		*docs = l.registry(1, ann, bob)
		l.talkAll("hosted", ann, bob)
		l.until("a list", 8*time.Second, func() bool { return ann.m.rosterEpoch() > 0 && !ann.s.Away() })
		ann.s.mu.Lock()
		ann.s.fwdRoster = []proto.RosterEntry{{ID: 1}, {ID: 2, Flags: proto.FlagHost}, {ID: 9}}
		ann.s.mu.Unlock()
		owners := ann.m.ownerUIDs()
		if !owners[9] || owners[2] || owners[1] {
			t.Fatalf("owners according to the list: %v", owners)
		}
		ann.s.mu.Lock()
		shown := ann.s.displayRosterLocked(ann.m.names(), owners)
		ann.s.mu.Unlock()
		if len(shown) == 0 {
			t.Fatal("nobody is shown")
		}
		for _, u := range shown {
			if want := u.ID == 9; (u.Flags&proto.FlagHost != 0) != want {
				t.Fatalf("user %d is shown with flags %x", u.ID, u.Flags)
			}
		}
	})
}
