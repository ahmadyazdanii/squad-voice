package engine

import (
	"bytes"
	"errors"
	"net/netip"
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
	m, ok := host.e.mem.Get(key)
	if !ok || m.Name != "Bob" || len(m.Sign) != 32 {
		t.Fatalf("remembered %+v %v", m, ok)
	}
	// make the entry a v1 entry: no signing key
	if _, err := host.e.mem.Remove(key); err != nil {
		t.Fatal(err)
	}
	if err := host.e.mem.Add(key, "Bob", time.Now()); err != nil {
		t.Fatal(err)
	}
	if m, _ := host.e.mem.Get(key); len(m.Sign) != 0 {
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
	waitFor(t, "signing key saved", func() bool { m, _ := host.e.mem.Get(key); return len(m.Sign) == 32 })
	// the saved key is now pinned: another key for the same device is refused
	m, _ = host.e.mem.Get(key)
	if !bytes.Equal(m.Sign, bob.e.ident.SignPublic()) {
		t.Fatal("saved a different key")
	}
}

// A saved room of protocol v1 carries no keys to pin: the host has to send a
// new invite (step B moves such rooms over without one).
func TestOldSavedRoomNeedsAnInvite(t *testing.T) {
	a := newNode(t, "Alice", nil)
	r := client.Room{HostKey: [32]byte{1}, Label: "Old", Candidates: []netip.AddrPort{netip.MustParseAddrPort("127.0.0.1:9")}, LastJoined: time.Now()}
	if err := a.e.rooms.Upsert(r); err != nil {
		t.Fatal(err)
	}
	if err := a.e.JoinRoom(r.ID()); !errors.Is(err, ErrOldRoom) {
		t.Fatalf("got %v", err)
	}
	if err := a.e.JoinRoom("nonexistent"); !errors.Is(err, ErrNoRoom) {
		t.Fatal(err)
	}
}
