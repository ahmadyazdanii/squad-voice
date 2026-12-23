package client

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"path/filepath"
	"testing"
	"time"

	"squadvoice/internal/e2e"
)

// The name of a room on a relay (docs/14, 14.14) in the away lab.

const labName, labName2 = "Zebra-Quartz-Room", "Walrus-Topaz-Room"

func (l *lab) nameDoc(version uint32, name string) []byte {
	l.t.Helper()
	b, err := (&e2e.RoomName{Room: l.owner.room, Version: version, Owner: l.owner.id, Name: name}).Sign(l.owner.sign)
	if err != nil {
		l.t.Fatal(err)
	}
	return b
}

func (n *labNode) roomName() string {
	_, name := n.s.roomName()
	return name
}

// nameRoom is a room whose owner's session hands out the document doc points at.
// Ann and Bob are members; the registry also holds the devices in more, and the
// owner's session lists everybody but those in waiting.
type nameRoom struct {
	l               *lab
	owner, ann, bob *labNode
	doc             []byte
	reg             []byte
}

func newNameRoom(t *testing.T, waiting map[[32]byte]bool, more ...func(*lab) *labNode) (*nameRoom, []*labNode) {
	t.Helper()
	r := &nameRoom{l: newLab(t)}
	r.ann, r.bob = r.l.device("Ann", 2, nil), r.l.device("Bob", 3, nil)
	members := []*labNode{r.ann, r.bob}
	var extra []*labNode
	for _, f := range more {
		n := f(r.l)
		extra = append(extra, n)
		members = append(members, n)
	}
	r.reg = r.l.registry(1, members...)
	r.doc = r.l.nameDoc(1, labName)
	r.owner = r.l.hostDevice(1, func() ([]byte, []byte) { return r.reg, nil }, nil)
	r.owner.m.hostCf.Vet = func(id e2e.PublicIdentity, _ string) bool { return !waiting[id.X25519] }
	r.owner.m.hostCf.RoomName = func() []byte { return r.doc }
	r.l.join(r.owner)
	r.l.join(r.ann)
	r.l.join(r.bob)
	r.l.setOwner(1)
	return r, extra
}

func (r *nameRoom) all(name string, nodes ...*labNode) func() bool {
	return func() bool {
		for _, n := range nodes {
			if n.roomName() != name {
				return false
			}
		}
		return true
	}
}

func (r *nameRoom) away() {
	r.l.setOwner(0)
	r.l.leave(r.owner)
}

func TestRoomNameReachesTheMembersAndWhoComesWithoutTheOwner(t *testing.T) {
	Bubble(t, func(t *testing.T) {
		var cat *labNode
		r, _ := newNameRoom(t, nil, func(l *lab) *labNode { cat = l.device("Cat", 4, nil); return cat })
		r.l.until("the members have the name", 8*time.Second, r.all(labName, r.ann, r.bob))
		r.doc = r.l.nameDoc(2, labName2)
		r.l.until("the new name reaches them at once", time.Second, r.all(labName2, r.ann, r.bob))

		r.away()
		r.l.run(time.Second)
		// Cat saved the registry earlier, but no name.
		cat.s.cfg.Registry = r.reg
		cat.m.rl.regTr.Accept(r.reg)
		r.l.join(cat)
		r.l.until("Cat learns it from the members", 10*time.Second, r.all(labName2, cat))
		if !r.all(labName2, r.ann, r.bob)() {
			t.Fatal("a member lost the name")
		}
		// Once everybody showed it holds it, it is not repeated.
		r.l.run(30 * time.Second)
		sent := func() (n int) {
			for _, a := range []*labNode{r.ann, r.bob, cat} {
				a.m.mu.Lock()
				for _, p := range a.m.peers {
					if p.ch != nil {
						n += p.ch.name.n
						if p.uid != 1 && p.ch.nameHave != 2 {
							t.Errorf("%s does not know that user %d holds the name", a.name, p.uid)
						}
					}
				}
				a.m.mu.Unlock()
			}
			return n
		}
		before := sent()
		r.l.run(time.Minute)
		if after := sent(); after != before {
			t.Fatalf("the name is still repeated: %d sends became %d", before, after)
		}
		for _, d := range r.l.seen {
			if bytes.Contains(d.op, []byte(labName)) || bytes.Contains(d.op, []byte(labName2)) {
				t.Fatal("the forwarder saw a name")
			}
		}
	})
}

func TestRoomNameNeverReachesSomebodyWhoIsNotAdmitted(t *testing.T) {
	Bubble(t, func(t *testing.T) {
		waiting := map[[32]byte]bool{}
		r, _ := newNameRoom(t, waiting)
		// Wen asks to join and is not let in; its session would take a name from
		// anybody who sent it one.
		wen := r.l.device("Wen", 5, nil)
		waiting[wen.id.X25519] = true
		r.l.join(wen)
		r.l.until("the members have the name", 8*time.Second, r.all(labName, r.ann, r.bob))
		r.l.run(30 * time.Second)
		wen.m.mu.Lock()
		channel := wen.m.peers[1] != nil && wen.m.peers[1].ch != nil
		wen.m.mu.Unlock()
		if !channel {
			t.Fatal("Wen has no channel to the owner: the test shows nothing")
		}
		if wen.roomName() != "" {
			t.Fatal("somebody who waits was given the name")
		}
		// Without the owner Wen is verified by nobody.
		r.away()
		r.l.run(time.Minute)
		if wen.roomName() != "" {
			t.Fatal("somebody who is not verified was given the name")
		}
	})
}

// plant makes n give out this signed name whatever its peers showed they hold,
// as a member with a changed program could.
func (n *labNode) plant(doc []byte) {
	n.m.mu.Lock()
	defer n.m.mu.Unlock()
	n.m.rl.nameSigned, n.m.rl.nameVer = doc, 1000
	for _, p := range n.m.peers {
		if p.ch != nil {
			p.ch.nameHave, p.ch.nameOf = 0, 0
		}
	}
}

func TestRoomNameForgeriesAndOldNamesAreRefused(t *testing.T) {
	Bubble(t, func(t *testing.T) {
		r, _ := newNameRoom(t, nil)
		r.doc = r.l.nameDoc(5, labName)
		r.l.until("the members have the name", 8*time.Second, r.all(labName, r.ann, r.bob))
		r.away()
		r.l.run(5 * time.Second)

		otherRoom := r.l.owner.room
		otherRoom[0] ^= 1
		sameOwner, err := (&e2e.RoomName{Room: otherRoom, Version: 9, Owner: r.l.owner.id, Name: labName2}).Sign(r.l.owner.sign)
		if err != nil {
			t.Fatal(err)
		}
		pub, priv, _ := ed25519.GenerateKey(rand.Reader)
		stranger, err := (&e2e.RoomName{Room: r.l.owner.room, Version: 9, Owner: e2e.PublicIdentity{X25519: r.ann.id.X25519, Ed25519: pub}, Name: labName2}).Sign(priv)
		if err != nil {
			t.Fatal(err)
		}
		good := r.l.nameDoc(9, labName2)
		wrongKey := bytes.Clone(good)
		copy(wrongKey[len(wrongKey)-64:], ed25519.Sign(priv, append([]byte(e2e.LabelRoomName), good[:len(good)-64]...)))
		tampered := bytes.Clone(good)
		tampered[len(tampered)-65] ^= 1
		for _, c := range []struct {
			what string
			doc  []byte
		}{
			{"an older version", r.l.nameDoc(4, labName2)},
			{"the same version with another name", r.l.nameDoc(5, labName2)},
			{"the name of another room of the owner", sameOwner},
			{"another owner", stranger},
			{"the owner's keys signed by somebody else", wrongKey},
			{"a changed name", tampered},
		} {
			r.ann.plant(c.doc)
			r.l.run(12 * time.Second)
			if got := r.bob.roomName(); got != labName {
				t.Fatalf("%s was taken: %q", c.what, got)
			}
		}
		r.ann.plant(good)
		r.l.until("a newer name of the owner is taken from a member", 12*time.Second, r.all(labName2, r.bob))
	})
}

func TestRoomNameAndItsVersionSurviveARestartOfTheMember(t *testing.T) {
	Bubble(t, func(t *testing.T) {
		r, _ := newNameRoom(t, nil)
		relayKey := [32]byte{7}
		path := filepath.Join(t.TempDir(), "rooms.json")
		rs, err := OpenRoomStore(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := rs.Upsert(savedRoom(r.l, relayKey, r.reg, nil, nil, 0)); err != nil {
			t.Fatal(err)
		}
		// Bob's session has saved the room, as a session on a network would.
		r.bob.s.cfg.Rooms = rs
		r.bob.s.tgt.host, r.bob.s.tgt.save, r.bob.s.admittedOne = relayKey, true, true
		r.doc = r.l.nameDoc(5, labName)
		r.l.until("the members have the name", 8*time.Second, r.all(labName, r.ann, r.bob))

		if rs, err = OpenRoomStore(path); err != nil {
			t.Fatal(err)
		}
		saved, _ := rs.Get(relayKey)
		if v, ok := e2e.PeekRoomNameVersion(saved.NameDoc); !ok || v != 5 {
			t.Fatalf("saved name version %d %v", v, ok)
		}
		// Nothing older, and nothing at all, replaces it.
		for _, b := range [][]byte{r.l.nameDoc(4, labName2), nil} {
			saved.NameDoc = b
			if err := rs.Upsert(saved); err != nil {
				t.Fatal(err)
			}
			got, _ := rs.Get(relayKey)
			if v, _ := e2e.PeekRoomNameVersion(got.NameDoc); v != 5 {
				t.Fatalf("saved name version %d", v)
			}
		}
		saved, _ = rs.Get(relayKey)

		// A session of the saved room, joined by it or by a new invite, starts
		// with the name.
		for _, how := range []string{"saved", "invite"} {
			s := New(Config{Key: r.bob.x, Sign: r.bob.sign, Name: "Bob", Rooms: rs, Network: Device(t)})
			if how == "saved" {
				err = s.ConnectRoom(saved)
			} else {
				err = s.ConnectInvite(relayInvite(t, saved))
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := s.Status().RoomName; got != labName {
				t.Fatalf("%s: started with %q", how, got)
			}
			s.saveRoom()
			s.Close()
		}
		got, _ := rs.Get(relayKey)
		if v, _ := e2e.PeekRoomNameVersion(got.NameDoc); v != 5 {
			t.Fatalf("saved name version %d after new sessions", v)
		}

		// The restarted member takes no older name.
		r.away()
		r.l.leave(r.bob)
		again := r.l.deviceKeys("Bob", 6, r.bob.x, r.bob.sign, r.bob.id, func(c *Config) { c.Registry, c.RoomName = saved.Registry, got.NameDoc })
		if again.roomName() != labName {
			t.Fatal("the name did not survive")
		}
		r.l.join(again)
		r.l.run(5 * time.Second)
		r.ann.plant(r.l.nameDoc(4, labName2))
		r.l.run(12 * time.Second)
		if again.roomName() != labName {
			t.Fatalf("rolled back to %q", again.roomName())
		}
		r.ann.plant(r.l.nameDoc(6, labName2))
		r.l.until("a newer name is taken", 12*time.Second, r.all(labName2, again))
	})
}

// A message type that a client does not know, as the room name is to a client
// before 2.2, changes nothing: the channel stays and what follows on it arrives.
func TestUnknownPairwiseMessageChangesNothing(t *testing.T) {
	Bubble(t, func(t *testing.T) {
		r, _ := newNameRoom(t, nil)
		r.l.until("the members have the name", 8*time.Second, r.all(labName, r.ann, r.bob))
		r.l.run(5 * time.Second)
		r.ann.m.mu.Lock()
		p := r.ann.m.peers[r.bob.uid]
		before := p.ch
		for i := 0; i < 20; i++ {
			if !r.ann.m.sendPlainLocked(p, []byte{200, 1, 2, 3}, time.Now()) {
				t.Error("not sent")
			}
		}
		r.ann.m.mu.Unlock()
		r.l.run(time.Second)
		r.doc = r.l.nameDoc(2, labName2)
		r.l.until("what follows arrives", 8*time.Second, r.all(labName2, r.ann, r.bob))
		r.ann.m.mu.Lock()
		same := r.ann.m.peers[r.bob.uid].ch == before
		r.ann.m.mu.Unlock()
		if !same {
			t.Fatal("the channel was replaced")
		}
		r.l.talkAll("voice", r.ann, r.bob)
	})
}
