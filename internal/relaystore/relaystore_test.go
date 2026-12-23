package relaystore

import (
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"squadvoice/internal/e2e"
	"squadvoice/internal/proto"
	"squadvoice/internal/relaywire"
)

func testRelay(t *testing.T, label string) Relay {
	t.Helper()
	k, err := proto.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	a := relaywire.Address{Key: k.Public, Candidates: nil}
	a.Candidates = append(a.Candidates, mustAP("203.0.113.5:7788"))
	text, err := a.Encode()
	if err != nil {
		t.Fatal(err)
	}
	return Relay{Addr: text, Key: a.Key, Candidates: a.Candidates, Room: e2e.RoomID{1, 2, 3}, Label: label, Claimed: time.Now()}
}

func TestStoreSavesAndReloadsAndKeepsNoSecret(t *testing.T) {
	path := filepath.Join(t.TempDir(), "relays.json")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	r := testRelay(t, "Home")
	if err := s.Upsert(r); err != nil {
		t.Fatal(err)
	}
	s2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := s2.ByID(r.ID())
	if !ok || got.Label != "Home" || got.Room != r.Room || got.Key != r.Key || len(got.Candidates) != 1 {
		t.Fatalf("%+v %v", got, ok)
	}
	raw, _ := os.ReadFile(path)
	if len(raw) == 0 || containsSecretish(raw) {
		t.Fatalf("file: %s", raw)
	}
	if err := s2.Remove(r.Key); err != nil {
		t.Fatal(err)
	}
	if len(s2.List()) != 0 {
		t.Fatal("not removed")
	}
}

func containsSecretish(b []byte) bool {
	for _, w := range []string{"code", "private", "secret", "password"} {
		if indexFold(string(b), w) >= 0 {
			return true
		}
	}
	return false
}

func indexFold(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if equalFold(s[i:i+len(sub)], sub) {
			return i
		}
	}
	return -1
}

func equalFold(a, b string) bool {
	for i := range a {
		x, y := a[i], b[i]
		if x >= 'A' && x <= 'Z' {
			x += 32
		}
		if y >= 'A' && y <= 'Z' {
			y += 32
		}
		if x != y {
			return false
		}
	}
	return true
}

func TestDamagedFileIsAnErrorAndIsNotOverwritten(t *testing.T) {
	path := filepath.Join(t.TempDir(), "relays.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(path); err == nil {
		t.Fatal("a damaged file was accepted")
	}
	if b, _ := os.ReadFile(path); string(b) != "{not json" {
		t.Fatal("the damaged file was changed")
	}
	// an address that does not decode is damage too
	if err := os.WriteFile(path, []byte(`{"version":1,"relays":[{"addr":"SQR1-0000","room":"0102030405060708"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(path); err == nil {
		t.Fatal("a bad address was accepted")
	}
}

func TestMoveVersionsOnlyGoUpAndSurviveACrash(t *testing.T) {
	path := filepath.Join(t.TempDir(), "relays.json")
	s, _ := Open(path)
	r := testRelay(t, "R")
	if err := s.Upsert(r); err != nil {
		t.Fatal(err)
	}
	var last uint32
	for i := 0; i < 20; i++ {
		v, err := s.NextMoveVersion(r.Key)
		if err != nil || v <= last {
			t.Fatalf("version %d after %d: %v", v, last, err)
		}
		last = v
	}
	// a restart (or a crash right after a version was handed out) never repeats one
	s2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	v, err := s2.NextMoveVersion(r.Key)
	if err != nil || v <= last {
		t.Fatalf("after a restart: %d, last %d, %v", v, last, err)
	}
	if _, err := s2.NextMoveVersion([32]byte{9}); err == nil {
		t.Fatal("a version for a relay that is not saved")
	}
}

func TestAtMostMaxRelays(t *testing.T) {
	s, _ := Open("")
	for i := 0; i < MaxRelays; i++ {
		if err := s.Upsert(testRelay(t, "r")); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Upsert(testRelay(t, "one too many")); err == nil {
		t.Fatal("too many relays accepted")
	}
}

func mustAP(s string) netip.AddrPort { return netip.MustParseAddrPort(s) }

// A relays.json written before relays had further rooms loads as it is, and the
// further rooms are saved and read back.
func TestFurtherRooms(t *testing.T) {
	path := filepath.Join(t.TempDir(), "relays.json")
	a := &relaywire.Address{Key: [32]byte{1}, Candidates: []netip.AddrPort{netip.MustParseAddrPort("192.0.2.1:7788")}}
	addr, err := a.Encode()
	if err != nil {
		t.Fatal(err)
	}
	old := `{"version":1,"relays":[{"addr":"` + addr + `","room":"0102030405060708","label":"Mine","claimed":"2026-12-01T00:00:00Z"}]}`
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	r, ok := s.Get(a.Key)
	if !ok || r.Label != "Mine" || len(r.Rooms) != 0 {
		t.Fatalf("%+v", r)
	}
	// A relay without further rooms is written as before.
	if err := s.Upsert(r); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(path); strings.Contains(string(raw), `"rooms"`) {
		t.Fatalf("a new field without rooms: %s", raw)
	}

	sub := SubRoom{Room: e2e.RoomID{9}, Key: [32]byte{9}, Name: "Raid night"}
	r.Rooms = []SubRoom{sub}
	if err := s.Upsert(r); err != nil {
		t.Fatal(err)
	}
	r.Rooms[0].Name = "changed by the caller"
	s2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := s2.Get(a.Key)
	if f, ok := got.Further(sub.Room); !ok || f != sub {
		t.Fatalf("%+v", got.Rooms)
	}
	if kept, _ := s.Get(a.Key); kept.Rooms[0].Name != sub.Name {
		t.Fatal("the store shares the list with its caller")
	}

	// No two rooms, of one relay or of two, share an ID or a key.
	other := Relay{Addr: addr, Key: [32]byte{2}, Room: r.Room}
	for name, bad := range map[string]Relay{
		"the first room's ID":     {Addr: r.Addr, Key: r.Key, Room: r.Room, Rooms: []SubRoom{{Room: r.Room, Key: [32]byte{7}}}},
		"the relay's key":         {Addr: r.Addr, Key: r.Key, Room: r.Room, Rooms: []SubRoom{{Room: e2e.RoomID{7}, Key: r.Key}}},
		"the same room twice":     {Addr: r.Addr, Key: r.Key, Room: r.Room, Rooms: []SubRoom{sub, sub}},
		"a zero ID":               {Addr: r.Addr, Key: r.Key, Room: r.Room, Rooms: []SubRoom{{Key: [32]byte{7}}}},
		"a long name":             {Addr: r.Addr, Key: r.Key, Room: r.Room, Rooms: []SubRoom{{Room: e2e.RoomID{7}, Key: [32]byte{7}, Name: strings.Repeat("x", MaxRoomName+1)}}},
		"another relay's ID":      {Addr: other.Addr, Key: other.Key, Room: other.Room, Rooms: []SubRoom{{Room: sub.Room, Key: [32]byte{7}}}},
		"another relay's key":     {Addr: other.Addr, Key: other.Key, Room: other.Room, Rooms: []SubRoom{{Room: e2e.RoomID{7}, Key: sub.Key}}},
		"another relay's own key": {Addr: other.Addr, Key: other.Key, Room: other.Room, Rooms: []SubRoom{{Room: e2e.RoomID{7}, Key: r.Key}}},
	} {
		if err := s.Upsert(bad); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if got, _ := s.Get(a.Key); len(got.Rooms) != 1 || len(s.List()) != 1 {
		t.Fatalf("a refused change was kept: %+v", s.List())
	}
}

// The owner's names and the rooms still being made are kept, and Update changes
// one relay as a whole or not at all.
func TestNamesAndUnfinishedRooms(t *testing.T) {
	path := filepath.Join(t.TempDir(), "relays.json")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	r := testRelay(t, "a")
	if err := s.Upsert(r); err != nil {
		t.Fatal(err)
	}
	id := e2e.RoomID{9}
	if _, err := s.Update(r.Key, func(r *Relay) error {
		r.Name, r.Creating = "Home", []PendingRoom{{Room: id, Name: "Film"}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	again, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := again.Get(r.Key)
	if got.Name != "Home" || len(got.Creating) != 1 || got.Creating[0] != (PendingRoom{Room: id, Name: "Film"}) {
		t.Fatalf("reloaded: %q %+v", got.Name, got.Creating)
	}
	before, _ := os.ReadFile(path)
	refused := errors.New("no")
	if _, err := s.Update(r.Key, func(r *Relay) error { r.Name = "x"; return refused }); err != refused {
		t.Fatalf("update: %v", err)
	}
	// The same ID twice is not a room list.
	if _, err := s.Update(r.Key, func(r *Relay) error {
		r.Creating = []PendingRoom{{Room: id}, {Room: id}}
		return nil
	}); err == nil {
		t.Fatal("a room twice")
	}
	after, _ := os.ReadFile(path)
	if got, _ := s.Get(r.Key); got.Name != "Home" || string(before) != string(after) {
		t.Fatalf("changed by a refused update: %q", got.Name)
	}
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(path); !errors.Is(err, ErrDamaged) {
		t.Fatalf("damaged: %v", err)
	}
}
