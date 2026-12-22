package client

import (
	"crypto/rand"
	"net/netip"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"squadvoice/internal/e2e"
	"squadvoice/internal/invite"
)

// What a member saved of a room (the owner's newest documents, its pass, the
// newest move) is never replaced by something older or by nothing, whoever
// writes, and a session that joins the saved room by an invite starts from it.

func savedRoom(l *lab, relayKey [32]byte, registry, rules, pass []byte, move uint32) Room {
	var hs [32]byte
	copy(hs[:], l.owner.id.Ed25519)
	return Room{HostKey: relayKey, Candidates: []netip.AddrPort{netip.MustParseAddrPort("127.0.0.1:9")}, HostSign: hs,
		HostDevice: l.owner.id.X25519, RoomID: l.owner.room, Relay: true, Registry: registry, Rules: rules, Pass: pass, MoveVersion: move}
}

func relayInvite(t *testing.T, r Room) string {
	t.Helper()
	inv := &invite.Invite{Mode: invite.ModeRelay, HostKey: r.HostKey, HostSign: r.HostSign, HostDevice: r.HostDevice, Room: r.RoomID, Candidates: r.Candidates}
	rand.Read(inv.Secret[:])
	code, err := inv.Encode()
	if err != nil {
		t.Fatal(err)
	}
	return code
}

func (l *lab) rules(version uint32) []byte {
	b, err := (&e2e.Rules{Room: l.owner.room, Version: version, Owner: l.owner.id}).Sign(l.owner.sign)
	if err != nil {
		l.t.Fatal(err)
	}
	return b
}

// A session that joins a saved relay room with an invite starts with the saved
// registry: an older registry that a forwarder serves is not taken, and what is
// saved afterwards is not older than what was saved before.
func TestJoiningASavedRoomByInviteKeepsWhatWasSaved(t *testing.T) {
	Bubble(t, func(t *testing.T) {
		l := newLab(t)
		ann, xan := l.device("Ann", 1, nil), l.device("Xan", 3, nil)
		rs, _ := OpenRoomStore("")
		relayKey := [32]byte{7}
		reg5, rules4 := l.registry(5, ann), l.rules(4)
		pass, _ := l.passID(ann)
		saved := savedRoom(l, relayKey, reg5, rules4, pass, 6)
		if err := rs.Upsert(saved); err != nil {
			t.Fatal(err)
		}
		s := New(Config{Key: ann.x, Sign: ann.sign, Name: "Ann", Rooms: rs, Network: Device(t)})
		if err := s.ConnectInvite(relayInvite(t, saved)); err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		m := s.mp.Load()
		m.mu.Lock()
		v, rv := m.regVersionLocked(), m.rulesVersionLocked()
		okOld := m.acceptRegistryLocked(l.registry(1, ann, xan), time.Now())
		hasPass := m.rl.myPassInfo != nil
		m.mu.Unlock()
		if v != 5 || rv != 4 || !hasPass {
			t.Fatalf("the session started with registry %d, rules %d, pass %v", v, rv, hasPass)
		}
		if okOld {
			t.Fatal("an older registry was taken by a session that joined a saved room by an invite")
		}
		if s.cfg.MoveVersion != 6 {
			t.Fatalf("move version %d", s.cfg.MoveVersion)
		}
		s.saveRoom()
		got, _ := rs.Get(relayKey)
		if sv, _ := e2e.PeekRegistryVersion(got.Registry); sv != 5 {
			t.Fatalf("saved registry %d", sv)
		}
		if got.MoveVersion != 6 {
			t.Fatalf("saved move version %d", got.MoveVersion)
		}
	})
}

// An invite to another room, or one that names another owner, is a new room: it
// starts with nothing of what is saved under the same relay key.
func TestJoiningAnotherRoomByInviteStartsClean(t *testing.T) {
	Bubble(t, func(t *testing.T) {
		l := newLab(t)
		ann := l.device("Ann", 1, nil)
		rs, _ := OpenRoomStore("")
		relayKey := [32]byte{7}
		saved := savedRoom(l, relayKey, l.registry(5, ann), l.rules(4), nil, 6)
		rs.Upsert(saved)
		for name, mod := range map[string]func(*Room){
			"another room":   func(r *Room) { r.RoomID[0] ^= 1 },
			"another owner":  func(r *Room) { r.HostSign[0] ^= 1 },
			"another device": func(r *Room) { r.HostDevice[0] ^= 1 },
		} {
			other := saved
			mod(&other)
			s := New(Config{Key: ann.x, Sign: ann.sign, Name: "Ann", Rooms: rs, Network: Device(t)})
			if err := s.ConnectInvite(relayInvite(t, other)); err != nil {
				t.Fatal(name, err)
			}
			if s.cfg.Registry != nil || s.cfg.Rules != nil || s.cfg.MoveVersion != 0 {
				t.Fatalf("%s: the session took what was saved for another room", name)
			}
			s.Close()
		}
	})
}

func TestRoomStoreNeverTakesAnOlderDocumentOrNothing(t *testing.T) {
	l := newLab(t)
	ann := l.device("Ann", 1, nil)
	rs, _ := OpenRoomStore(filepath.Join(t.TempDir(), "rooms.json"))
	k := [32]byte{7}
	pass, _ := l.passID(ann)
	if err := rs.Upsert(savedRoom(l, k, l.registry(5, ann), l.rules(4), pass, 6)); err != nil {
		t.Fatal(err)
	}
	version := func() (reg, rules, move uint32, hasPass bool) {
		r, _ := rs.Get(k)
		reg, _ = e2e.PeekRegistryVersion(r.Registry)
		rules, _ = e2e.PeekRulesVersion(r.Rules)
		return reg, rules, r.MoveVersion, len(r.Pass) > 0
	}
	// older documents, nothing at all, a lower move version: none of them replaces
	if err := rs.Upsert(savedRoom(l, k, l.registry(2, ann), l.rules(1), nil, 3)); err != nil {
		t.Fatal(err)
	}
	if reg, rules, move, hasPass := version(); reg != 5 || rules != 4 || move != 6 || hasPass {
		t.Fatalf("after an older write: registry %d rules %d move %d pass %v (the pass is cleared on purpose)", reg, rules, move, hasPass)
	}
	if err := rs.Upsert(savedRoom(l, k, nil, nil, nil, 0)); err != nil {
		t.Fatal(err)
	}
	if reg, rules, move, _ := version(); reg != 5 || rules != 4 || move != 6 {
		t.Fatalf("after an empty write: registry %d rules %d move %d", reg, rules, move)
	}
	// newer ones do
	if err := rs.Upsert(savedRoom(l, k, l.registry(9, ann), l.rules(8), nil, 7)); err != nil {
		t.Fatal(err)
	}
	if reg, rules, move, _ := version(); reg != 9 || rules != 8 || move != 7 {
		t.Fatalf("after a newer write: registry %d rules %d move %d", reg, rules, move)
	}
	// and so does a room of another owner or with another room ID, whatever it holds
	other := savedRoom(l, k, nil, nil, nil, 0)
	other.RoomID[0] ^= 1
	if err := rs.Upsert(other); err != nil {
		t.Fatal(err)
	}
	if reg, rules, move, _ := version(); reg != 0 || rules != 0 || move != 0 {
		t.Fatalf("another room kept what was saved: registry %d rules %d move %d", reg, rules, move)
	}
	// the file holds what the store holds
	rs2, err := OpenRoomStore(rs.path)
	if err != nil {
		t.Fatal(err)
	}
	if r, _ := rs2.Get(k); r.RoomID != other.RoomID {
		t.Fatal("the room was not written")
	}
}

// A writer that read the room a moment ago (to change its label) cannot lose a
// newer document that was saved in between: the compare is done under the lock.
func TestRoomStoreStaleWriterCannotLoseANewerDocument(t *testing.T) {
	l := newLab(t)
	ann := l.device("Ann", 1, nil)
	rs, _ := OpenRoomStore("")
	k := [32]byte{7}
	rs.Upsert(savedRoom(l, k, l.registry(5, ann), l.rules(4), nil, 6))
	stale, _ := rs.Get(k) // what a writer read
	rs.Upsert(savedRoom(l, k, l.registry(8, ann), l.rules(7), nil, 9))
	stale.Label = "Ann's room"
	if err := rs.Upsert(stale); err != nil {
		t.Fatal(err)
	}
	r, _ := rs.Get(k)
	if v, _ := e2e.PeekRegistryVersion(r.Registry); v != 8 || r.MoveVersion != 9 || r.Label != "Ann's room" {
		t.Fatalf("registry %d, move %d, label %q", v, r.MoveVersion, r.Label)
	}
	// Update is the read-modify-write in one step; many at once lose nothing
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if i%2 == 0 {
				rs.Update(k, func(r *Room) { r.Label = "Label" })
				return
			}
			rs.Update(k, func(r *Room) { r.Registry = l.registry(uint32(10+i), ann) })
		}(i)
	}
	wg.Wait()
	r, _ = rs.Get(k)
	if v, _ := e2e.PeekRegistryVersion(r.Registry); v != 49 {
		t.Fatalf("registry %d after the writers, want the newest, 49", v)
	}
}
