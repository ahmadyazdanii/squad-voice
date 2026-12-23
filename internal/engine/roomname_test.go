package engine

import (
	"bytes"
	"encoding/hex"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"squadvoice/internal/e2e"
	"squadvoice/internal/hostdocs"
	"squadvoice/internal/memnet"
	"squadvoice/internal/relay/relaytest"
	"squadvoice/internal/resume"
)

// The name of a room on a relay, from its owner to its members and to nobody
// else (docs/14, 14.14).

const (
	nameOne   = "Zebra-Quartz-Room"
	nameTwo   = "Walrus-Topaz-Room"
	nameThree = "Lynx-Garnet-Room"
)

// syncLog keeps everything that was logged.
type syncLog struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *syncLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *syncLog) has(s string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return bytes.Contains(l.b.Bytes(), []byte(s))
}

func (l *syncLog) logger() *slog.Logger {
	return slog.New(slog.NewTextHandler(l, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

func (h *house) rename(t *testing.T, room e2e.RoomID, name string) {
	t.Helper()
	if err := h.host.e.RenameRoom(h.rv.ID, room, name); err != nil {
		t.Fatal(err)
	}
}

// heldName is what the node's session holds, whatever the node shows.
func heldName(n *node) string {
	if s := n.e.cur.Load(); s != nil {
		return s.Status().RoomName
	}
	return ""
}

func waitName(t *testing.T, name string, nodes ...*node) {
	t.Helper()
	for _, n := range nodes {
		waitFor(t, n.cfgName()+" shows the room's name", func() bool { return n.e.Snapshot().RoomName == name })
	}
}

// never checks for d that no node holds one of the names.
func never(t *testing.T, d time.Duration, nodes []*node, names ...string) {
	t.Helper()
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		for _, n := range nodes {
			got := heldName(n)
			for _, name := range names {
				if got == name {
					t.Fatalf("%s was given a name it must not have", n.cfgName())
				}
			}
		}
	}
}

// signedVersion is the version of the name the owner signed for a room.
func (h *house) signedVersion(t *testing.T, room e2e.RoomID) (uint32, string) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(h.localDir(room), hostdocs.NameFile))
	if err != nil {
		t.Fatal(err)
	}
	ident, err := h.host.e.identity()
	if err != nil {
		t.Fatal(err)
	}
	n, err := e2e.ParseSignedRoomName(b, ownerIdentity(ident))
	if err != nil || n.Room != room {
		t.Fatal(err)
	}
	return n.Version, n.Name
}

// The members of each room get its name and only its: inside, from a member
// while the owner is away, and after a rename. Nobody who waits gets it, and the
// relay stores and carries none of them.
func TestRoomNameEachRoomItsOwnMembersOnly(t *testing.T) {
	bubble(t, func(t *testing.T) {
		var forwarded, sent sync.Map
		var logs syncLog
		names := []string{nameOne, nameTwo, nameThree}
		note := func(where *sync.Map, p []byte) {
			for _, name := range names {
				if bytes.Contains(p, []byte(name)) {
					where.Store(name, true)
				}
			}
		}
		h := newHouse(t, relaytest.Options{Logger: logs.logger(),
			Tap: func(_ bool, _ uint8, p []byte) { note(&forwarded, p) }})
		netOf(t).nw.Observe(func(d memnet.Datagram) { note(&sent, d.Payload) })
		h.host.e.Close()
		h.host.cfg.Close()
		h.host = h.app(t, func(o *Options) { o.Logger = logs.logger() })
		h.connected(t, h.first, h.second)

		h.rename(t, h.first, nameOne)
		h.rename(t, h.second, nameTwo)
		withLog := func(o *Options) { o.Logger = logs.logger() }
		bob := newNodeAt(t, "Bob", filepath.Join(t.TempDir(), "Bob"), false, nil, false, withLog)
		carol := newNodeAt(t, "Carol", filepath.Join(t.TempDir(), "Carol"), false, nil, false, withLog)
		wendy := newNodeAt(t, "Wendy", filepath.Join(t.TempDir(), "Wendy"), false, nil, false, withLog)

		h.enter(t, h.first)
		h.admit(t, bob, h.first, true)
		waitName(t, nameOne, h.host, bob)

		// Wendy waits while the owner is in the room.
		h.knock(t, wendy, h.first)
		never(t, 30*time.Second, []*node{wendy}, names...)
		if got := wendy.e.Snapshot(); got.Phase != PhaseWaiting || got.RoomName != "" {
			t.Fatalf("waiting: phase %v, name shown %v", got.Phase, got.RoomName != "")
		}
		if err := h.host.e.Deny(h.request(t, wendy).Ref.ID); err != nil {
			t.Fatal(err)
		}

		h.host.e.Leave()
		h.enter(t, h.second)
		h.admit(t, carol, h.second, true)
		waitName(t, nameTwo, h.host, carol)
		never(t, 30*time.Second, []*node{carol}, nameOne)
		never(t, time.Second, []*node{bob}, nameTwo)
		waitName(t, nameOne, bob)

		// Renaming the room the owner is not in waits for the owner.
		h.rename(t, h.first, nameThree)
		never(t, 30*time.Second, []*node{bob}, nameThree, nameTwo)

		// Wendy waits again, for the first room, while the owner is elsewhere: not
		// before the approval, and then from Bob.
		r := h.knock(t, wendy, h.first)
		never(t, 30*time.Second, []*node{wendy}, names...)
		var early []string
		check := func(step string) bool {
			if step == "journaled" || step == "signed" {
				if n := heldName(wendy); n != "" {
					early = append(early, n)
				}
			}
			return false
		}
		h.step.Store(&check)
		if err := h.host.e.Approve(r.Ref, true); err != nil {
			t.Fatal(err)
		}
		h.step.Store(nil)
		if len(early) != 0 {
			t.Fatal("the name came before the approval")
		}
		wendy.waitPhase(PhaseConnected)
		waitName(t, nameOne, wendy)
		never(t, 10*time.Second, []*node{wendy, bob}, nameTwo, nameThree)

		// Back in the first room the new name goes out, and a rename there at once.
		h.host.e.Leave()
		h.enter(t, h.first)
		waitName(t, nameThree, h.host, bob, wendy)
		h.rename(t, h.first, nameOne)
		start := time.Now()
		waitName(t, nameOne, bob, wendy)
		if d := time.Since(start); d > 2*time.Second {
			t.Fatalf("the new name took %v", d)
		}
		never(t, 5*time.Second, []*node{carol}, nameOne, nameThree)
		waitName(t, nameTwo, carol)

		// The relay: what its forwarder saw, what it stored, what it logged, and
		// every datagram of the network.
		for _, name := range names {
			if _, ok := forwarded.Load(name); ok {
				t.Error("the relay's forwarder saw a name")
			}
			if _, ok := sent.Load(name); ok {
				t.Error("a datagram holds a name")
			}
			if logs.has(name) {
				t.Error("a name was logged")
			}
		}
		h.r.Stop()
		n := 0
		err := filepath.WalkDir(h.r.Dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			n++
			for _, name := range names {
				for _, form := range []string{name, hex.EncodeToString([]byte(name))} {
					if bytes.Contains(b, []byte(form)) || bytes.Contains([]byte(path), []byte(form)) {
						t.Errorf("the relay stores a name in %s", filepath.Base(path))
					}
				}
			}
			return nil
		})
		if err != nil || n < 5 {
			t.Fatal(n, err)
		}
	})
}

// A first room the owner did not name has none for its members: the relay's
// label is the owner's alone.
func TestRoomNameIsNeverTheRelayLabel(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHouse(t, relaytest.Options{})
		bob := newNode(t, "Bob", nil)
		h.enter(t, h.first)
		h.admit(t, bob, h.first, true)
		never(t, 30*time.Second, []*node{bob}, "Test relay", "Games")
		if a, b := h.host.e.Snapshot().RoomName, bob.e.Snapshot().RoomName; a != "" || b != "" || heldName(bob) != "" {
			t.Fatal("a room without a name shows one")
		}
		h.rename(t, h.first, nameOne)
		waitName(t, nameOne, h.host, bob)
	})
}

// The owner's version survives restarts, and so does the member's name, also
// with nobody there to tell it again.
func TestRoomNameSurvivesRestarts(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHouse(t, relaytest.Options{})
		bobDir := filepath.Join(t.TempDir(), "Bob")
		bob := newNodeAt(t, "Bob", bobDir, true, nil, false)
		h.rename(t, h.second, nameOne)
		h.enter(t, h.second)
		h.admit(t, bob, h.second, true)
		waitName(t, nameOne, bob)
		v1, _ := h.signedVersion(t, h.second)

		// The members see that the owner is gone before it comes back.
		leave(t, h.host)
		h.restart(t)
		h.connected(t, h.second)
		h.enter(t, h.second)
		listed := func() {
			waitFor(t, "listed again", func() bool { return len(h.host.e.Snapshot().Users) == 2 && !bob.e.Snapshot().OwnerAway })
		}
		listed()
		waitName(t, nameOne, h.host, bob)
		waitFor(t, "signed", func() bool { _, n := h.signedVersion(t, h.second); return n == nameOne })
		if v, _ := h.signedVersion(t, h.second); v != v1 {
			t.Fatalf("the same name was signed again: %d then %d", v1, v)
		}
		leave(t, h.host)
		h.restart(t)
		h.connected(t, h.second)
		h.rename(t, h.second, nameTwo)
		h.enter(t, h.second)
		listed()
		waitName(t, nameTwo, bob)
		if v, _ := h.signedVersion(t, h.second); v <= v1 {
			t.Fatalf("version %d after %d", v, v1)
		}

		// The member restarts while nobody who could tell it is there.
		id := bob.e.Rooms()[0].ID()
		h.host.e.Leave()
		bob.e.Close()
		bob.cfg.Close()
		time.Sleep(time.Minute)
		bob = newNodeAt(t, "Bob", bobDir, true, nil, false)
		if err := bob.e.JoinRoom(id); err != nil {
			t.Fatal(err)
		}
		bob.waitPhase(PhaseConnected)
		waitName(t, nameTwo, bob)
	})
}

// After an update restart the owner is back in the room with the same name and
// version, and the member never lost it.
func TestRoomNameUpdateRestart(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHouse(t, relaytest.Options{})
		bob := newNode(t, "Bob", nil)
		h.rename(t, h.second, nameOne)
		h.enter(t, h.second)
		h.admit(t, bob, h.second, true)
		waitName(t, nameOne, bob)
		v1, _ := h.signedVersion(t, h.second)
		token, _ := resume.NewToken()
		if k, err := h.host.e.PrepareRestart(token); err != nil || k != RestartHost {
			t.Fatalf("%v %v", k, err)
		}
		h.host.e.CloseForUpdate()
		h.host.cfg.Close()
		h.host = h.app(t)
		if k, err := h.host.e.ResumeAfterUpdate(token); err != nil || k != RestartHost {
			t.Fatalf("%v %v", k, err)
		}
		h.host.waitPhase(PhaseConnected)
		waitFor(t, "hosted again", func() bool {
			s := bob.e.Snapshot()
			if s.Phase == PhaseConnected && s.RoomName != nameOne {
				t.Fatal("the name went away")
			}
			return !s.OwnerAway && len(s.Users) == 2
		})
		waitName(t, nameOne, h.host, bob)
		if v, _ := h.signedVersion(t, h.second); v != v1 {
			t.Fatalf("version %d then %d", v1, v)
		}
	})
}
