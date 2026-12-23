package engine

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"

	"squadvoice/internal/client"
)

// An invite of protocol v1 says why it does not work.
func TestOldInviteSaysWhy(t *testing.T) {
	a := newNode(t, "Alice", nil)
	err := a.e.Join("SQ1-ABCDEFGH")
	if !errors.Is(err, ErrOldInvite) || !strings.Contains(err.Error(), "older version") {
		t.Fatalf("got %v", err)
	}
	if err := a.e.Join("nonsense"); !errors.Is(err, ErrBadInvite) {
		t.Fatalf("got %v", err)
	}
	if ReasonText(client.ReasonUpdateRequired) == "" || !strings.Contains(ReasonText(client.ReasonUpdateRequired), "Update") {
		t.Fatal(ReasonText(client.ReasonUpdateRequired))
	}
}

// A device remembered by protocol v1 (no signing key saved) comes back with
// protocol v2 without a new approval; its signing key is saved on the way, and
// a different key for the same device is refused from then on.
func TestRememberedV1MemberMigratesWithoutApproval(t *testing.T) {
	bubble(t, func(t *testing.T) {
		host := newNode(t, "Alice", nil)
		bob := newNode(t, "Bob", nil)
		room(t, host, bob)
		// remember Bob (this stores his signing key)
		code, err := host.e.CreateInvite(time.Hour, 1)
		if err != nil {
			t.Fatal(err)
		}
		bob.e.Leave()
		waitFor(t, "bob gone", func() bool { return len(host.e.Snapshot().Users) == 1 })
		if err := bob.e.Join(code); err != nil {
			t.Fatal(err)
		}
		bob.waitPhase(PhaseWaiting)
		waitFor(t, "pending", func() bool { return len(host.e.Snapshot().Host.Pending) == 1 })
		if err := host.e.Allow(host.e.Snapshot().Host.Pending[0].ID, true); err != nil {
			t.Fatal(err)
		}
		bob.waitPhase(PhaseConnected)
		key := bob.e.identKey()
		m, ok := host.e.firstMembers().Get(key)
		if !ok || m.Name != "Bob" || len(m.Sign) != 32 {
			t.Fatalf("remembered %+v %v", m, ok)
		}
		// make the entry a v1 entry: no signing key
		if _, err := host.e.firstMembers().Remove(key); err != nil {
			t.Fatal(err)
		}
		if err := host.e.firstMembers().Add(key, "Bob", time.Now()); err != nil {
			t.Fatal(err)
		}
		if m, _ := host.e.firstMembers().Get(key); len(m.Sign) != 0 {
			t.Fatal("setup: still has a signing key")
		}
		bob.e.Leave()
		waitFor(t, "bob gone", func() bool { return len(host.e.Snapshot().Users) == 1 })
		rooms := bob.e.Rooms()
		if len(rooms) != 1 {
			t.Fatalf("rooms %v", rooms)
		}
		if err := bob.e.JoinRoom(rooms[0].ID()); err != nil {
			t.Fatal(err)
		}
		bob.waitPhase(PhaseConnected)
		if n := len(host.e.Snapshot().Host.Pending); n != 0 {
			t.Fatalf("%d waiting after the migration", n)
		}
		waitFor(t, "signing key saved", func() bool { m, _ := host.e.firstMembers().Get(key); return len(m.Sign) == 32 })
		// the saved key is now pinned: another key for the same device is refused
		m, _ = host.e.firstMembers().Get(key)
		if !bytes.Equal(m.Sign, bob.e.ident.SignPublic()) {
			t.Fatal("saved a different key")
		}
	})
}

// A saved room of protocol v1 pins the host's device key only. The v2 app joins
// it without a new invite: the host tells it its signing key and room ID over
// the channel of the pinned key, and the room is saved with them.
func TestOldSavedRoomJoinsAndLearnsTheHostKeys(t *testing.T) {
	bubble(t, func(t *testing.T) {
		host := newNode(t, "Alice", nil)
		bob := newNode(t, "Bob", nil)
		if err := host.e.Host(); err != nil {
			t.Fatal(err)
		}
		host.waitPhase(PhaseConnected)
		joinMore(t, host, bob, true) // remembered: may come back without approval
		var saved client.Room
		waitFor(t, "room saved", func() bool {
			rs := bob.e.Rooms()
			if len(rs) != 1 || !rs[0].Pinned() {
				return false
			}
			saved = rs[0]
			return true
		})
		bob.e.Leave()
		waitFor(t, "bob gone", func() bool { return len(host.e.Snapshot().Users) == 1 })
		// Make it a v1 room: the device key only.
		v1 := saved
		v1.HostSign, v1.HostDevice, v1.RoomID = [32]byte{}, [32]byte{}, [8]byte{}
		if err := bob.e.rooms.Upsert(v1); err != nil {
			t.Fatal(err)
		}
		if r := bob.e.Rooms()[0]; r.Pinned() {
			t.Fatal("setup: still pinned")
		}
		if err := bob.e.JoinRoom(saved.ID()); err != nil {
			t.Fatal(err)
		}
		bob.waitPhase(PhaseConnected)
		if n := len(host.e.Snapshot().Host.Pending); n != 0 {
			t.Fatalf("%d waiting: the old room needed an approval", n)
		}
		waitFor(t, "room pinned", func() bool { return bob.e.Rooms()[0].Pinned() })
		got := bob.e.Rooms()[0]
		if got.HostSign != saved.HostSign || got.HostDevice != saved.HostDevice || got.RoomID != saved.RoomID {
			t.Fatalf("learned %x %x %x, want %x %x %x", got.HostSign, got.HostDevice, got.RoomID, saved.HostSign, saved.HostDevice, saved.RoomID)
		}
		if got.HostDevice != host.e.identKey() || got.HostSign != [32]byte(host.e.ident.SignPublic()) {
			t.Fatal("the learned keys are not the host's")
		}
		// The saved room now works like any other, and the call works.
		bob.e.Leave()
		waitFor(t, "bob gone again", func() bool { return len(host.e.Snapshot().Users) == 1 })
		if err := bob.e.JoinRoom(saved.ID()); err != nil {
			t.Fatal(err)
		}
		bob.waitPhase(PhaseConnected)
		// A room that pins half of the keys cannot be used.
		half := saved
		half.RoomID = [8]byte{}
		half.HostDevice = [32]byte{}
		if err := bob.e.rooms.Upsert(half); err != nil {
			t.Fatal(err)
		}
		bob.e.Leave()
		if err := bob.e.JoinRoom(saved.ID()); !errors.Is(err, ErrOldRoom) {
			t.Fatalf("half pinned room: %v", err)
		}
		if err := bob.e.JoinRoom("nonexistent"); !errors.Is(err, ErrNoRoom) {
			t.Fatal(err)
		}
	})
}
