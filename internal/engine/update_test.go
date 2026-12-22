package engine

import (
	"bytes"
	"net/netip"
	"os"
	"path/filepath"
	"testing"
	"time"

	"squadvoice/internal/client"
	"squadvoice/internal/config"
	"squadvoice/internal/media"
	"squadvoice/internal/resume"
	"squadvoice/internal/server"
)

// samePort makes a node's server listen on addr (the address the previous
// host process used).
func samePort(addr netip.AddrPort) func(*Options) {
	return func(o *Options) {
		prev := o.ServerHook
		o.ServerHook = func(c *server.Config) {
			prev(c)
			c.Listen4, c.Candidates = addr.String(), []netip.AddrPort{addr}
		}
	}
}

func hostAddr(n *node) netip.AddrPort {
	n.e.mu.Lock()
	defer n.e.mu.Unlock()
	return n.e.srv.Addr()
}

// A host updates during a call: guests come back by themselves, with the same
// approvals, invites, lock and server-mutes, even though the new host starts
// later than the normal give-up time, and a guest's music resumes.
func TestHostUpdateRestartKeepsTheCall(t *testing.T) {
	bubble(t, func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "host")
		snd := &synthMusic{}
		smtc := &fakeSMTC{t: media.Track{AppID: "Spotify.exe", Title: "Blue Monday", Artist: "New Order", Playing: true}}
		alice := newNodeAt(t, "Alice", dir, true, nil, false)
		bob := musicNode(t, "Bob", snd, smtc, nil) // allowed once, plays music
		carol := newNode(t, "Carol", nil)          // allowed once, server-muted
		room(t, alice, bob, carol)
		carolID := alice.uid("Carol")
		if err := alice.e.SetServerMuted(carolID, true); err != nil {
			t.Fatal(err)
		}
		alice.e.SetLocked(true)
		spare, err := alice.e.CreateInvite(time.Hour, 3)
		if err != nil {
			t.Fatal(err)
		}
		waitMusicCaps(t, bob)
		if err := bob.e.StartMusic(spotifyPID); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "music heard", func() bool { v := alice.e.Snapshot().Music; return v.Active && v.Playing })

		addr := hostAddr(alice)
		token, _ := resume.NewToken()
		kind, err := alice.e.PrepareRestart(token)
		if err != nil || kind != RestartHost {
			t.Fatalf("%v %v", kind, err)
		}
		if _, err := os.Stat(resume.Path(dir)); err != nil {
			t.Fatal("no resume file")
		}
		alice.e.CloseForUpdate()
		alice.cfg.Close()

		// Guests see "host updating", not "host closed".
		waitFor(t, "guests wait for the host", func() bool {
			return bob.e.Snapshot().HostUpdating && carol.e.Snapshot().HostUpdating
		})
		// Longer than the guests' normal give-up time (2 min), and within the
		// time the host asked for (proto.MaxHostRestartSeconds): they must keep
		// waiting.
		time.Sleep(150 * time.Second)
		for _, g := range []*node{bob, carol} {
			if p := g.e.Snapshot().Phase; p != PhaseReconnecting {
				t.Fatalf("%s is %v, want reconnecting", g.e.cfg.Get().Name, p)
			}
		}

		alice2 := newNodeAt(t, "Alice", dir, true, nil, false, samePort(addr))
		if k, err := alice2.e.ResumeAfterUpdate(token); err != nil || k != RestartHost {
			t.Fatalf("%v %v", k, err)
		}
		if _, err := os.Stat(resume.Path(dir)); err == nil {
			t.Fatal("resume file kept after load")
		}
		bob.waitPhase(PhaseConnected)
		carol.waitPhase(PhaseConnected)
		waitFor(t, "roster of three", func() bool { return len(alice2.e.Snapshot().Users) == 3 })
		if n := len(alice2.e.Snapshot().Host.Pending); n != 0 {
			t.Fatalf("%d guests waiting for approval after the restart", n)
		}
		hv := alice2.e.Snapshot().Host
		if !hv.Locked {
			t.Fatal("lock lost")
		}
		if len(hv.Invites) != 1 {
			t.Fatalf("invites %+v", hv.Invites)
		}
		if c, ok := alice2.e.InviteCode(hv.Invites[0].ID); !ok || c != spare {
			t.Fatal("invite changed")
		}
		waitFor(t, "Carol still muted by the host", func() bool { u, _ := alice2.userByName("Carol"); return u.ServerMuted })
		waitFor(t, "Bob's music is back", func() bool { v := alice2.e.Snapshot().Music; return v.Active && v.Playing })
		if bob.e.Snapshot().HostUpdating {
			t.Fatal("still shows host updating")
		}
	})
}

// A guest updates during a call: the new process rejoins from the token.
func TestGuestUpdateRestartRejoins(t *testing.T) {
	bubble(t, func(t *testing.T) {
		gdir := filepath.Join(t.TempDir(), "guest")
		alice := newNode(t, "Alice", nil)
		bob := newNodeAt(t, "Bob", gdir, true, nil, false)
		room(t, alice, bob) // Bob is allowed for this run only
		aliceBefore, bobBefore := alice.keys(), bob.keys()
		token, _ := resume.NewToken()
		if k, err := bob.e.PrepareRestart(token); err != nil || k != RestartGuest {
			t.Fatalf("%v %v", k, err)
		}
		bob.e.CloseForUpdate()
		bob.cfg.Close()
		waitFor(t, "Bob left", func() bool { return len(alice.e.Snapshot().Users) == 1 })

		bob2 := newNodeAt(t, "Bob", gdir, true, nil, false)
		if k, err := bob2.e.ResumeAfterUpdate(token); err != nil || k != RestartGuest {
			t.Fatalf("%v %v", k, err)
		}
		if s := bob2.e.Snapshot().Resuming; s == "" {
			t.Fatal("no 'rejoining' message while connecting")
		}
		bob2.waitPhase(PhaseConnected)
		if n := len(alice.e.Snapshot().Host.Pending); n != 0 {
			t.Fatal("rejoin needed approval")
		}
		waitFor(t, "roster", func() bool { return len(alice.e.Snapshot().Users) == 2 })
		if bob2.e.Snapshot().Resuming != "" {
			t.Fatal("message not cleared")
		}
		// New process, new keys: nobody reuses a key or an (epoch, key ID).
		waitFor(t, "new keys after the guest's restart", func() bool {
			a, b := alice.keys(), bob2.keys()
			return a.Epoch > aliceBefore.Epoch && a.Epoch == b.Epoch && a.RoomKey.Epoch == a.Epoch && b.RoomKey.Epoch == b.Epoch
		})
		a, b := alice.keys(), bob2.keys()
		for name, k := range map[string]client.KeyInfo{"alice": a.RoomKey, "bob": b.RoomKey} {
			if k.Fingerprint == aliceBefore.RoomKey.Fingerprint || k.Fingerprint == bobBefore.RoomKey.Fingerprint {
				t.Fatalf("%s reuses a key from before the restart", name)
			}
			if k.Epoch <= bobBefore.RoomKey.Epoch {
				t.Fatalf("%s: key epoch %d is not above %d", name, k.Epoch, bobBefore.RoomKey.Epoch)
			}
		}
		if a.RoomKey.Fingerprint == b.RoomKey.Fingerprint {
			t.Fatal("two members have the same key")
		}
	})
}

func TestResumeWithWrongTokenOrNothing(t *testing.T) {
	bubble(t, func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "x")
		n := newNodeAt(t, "X", dir, true, nil, false)
		if _, err := n.e.ResumeAfterUpdate("tok"); err != ErrNoResume {
			t.Fatalf("%v", err)
		}
		if err := resume.Save(dir, resume.KindGuest, "right", resume.GuestTTL, resume.GuestState{RoomID: "abcd"}); err != nil {
			t.Skip(err)
		}
		if _, err := n.e.ResumeAfterUpdate("wrong"); err != ErrNoResume {
			t.Fatalf("%v", err)
		}
		if _, err := os.Stat(resume.Path(dir)); err == nil {
			t.Fatal("file kept")
		}
		// Outside a room there is nothing to carry over.
		if k, err := n.e.PrepareRestart("t"); k != RestartNone || err != nil {
			t.Fatalf("%v %v", k, err)
		}
	})
}

// A normal Leave of a host still says goodbye (no update involved).
func TestHostLeaveStillClosesTheRoom(t *testing.T) {
	bubble(t, func(t *testing.T) {
		alice := newNode(t, "Alice", nil)
		bob := newNode(t, "Bob", nil)
		room(t, alice, bob)
		alice.e.Leave()
		waitFor(t, "Bob told the host closed", func() bool { return bob.e.Snapshot().EndReason == client.ReasonHostClosed })
	})
}

var _ = config.PolicyEveryone

// A guest's screen share announces itself again after the host came back.
func TestHostUpdateRestartKeepsGuestShare(t *testing.T) {
	bubble(t, func(t *testing.T) {
		requireVideo(t)
		dir := filepath.Join(t.TempDir(), "host")
		alice := newNodeAt(t, "Alice", dir, true, nil, false)
		bob := newShareNode(t, "Bob", nil)
		room(t, alice, bob)
		waitCaps(t, bob)
		if err := bob.e.StartShare("s1", "auto", false); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "Bob shares", func() bool { u, _ := alice.userByName("Bob"); return u.Sharing })

		addr := hostAddr(alice)
		token, _ := resume.NewToken()
		if _, err := alice.e.PrepareRestart(token); err != nil {
			t.Fatal(err)
		}
		alice.e.CloseForUpdate()
		alice.cfg.Close()
		alice2 := newNodeAt(t, "Alice", dir, true, nil, false, samePort(addr))
		if _, err := alice2.e.ResumeAfterUpdate(token); err != nil {
			t.Fatal(err)
		}
		bob.waitPhase(PhaseConnected)
		waitFor(t, "Bob's share is announced again", func() bool { u, _ := alice2.userByName("Bob"); return u.Sharing })
		if !bob.e.Snapshot().MyShare.Active {
			t.Fatal("Bob's own share stopped")
		}
	})
}

func (n *node) keys() client.E2EStats { return n.e.cur.Load().E2EStats() }

// join one more guest into a running room, remembered or for this run.
func joinMore(t *testing.T, host, g *node, remember bool) {
	t.Helper()
	code, err := host.e.CreateInvite(time.Hour, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.e.Join(code); err != nil {
		t.Fatal(err)
	}
	g.waitPhase(PhaseWaiting)
	waitFor(t, "pending", func() bool { return len(host.e.Snapshot().Host.Pending) == 1 })
	if err := host.e.Allow(host.e.Snapshot().Host.Pending[0].ID, remember); err != nil {
		t.Fatal(err)
	}
	g.waitPhase(PhaseConnected)
}

// An update restart of the host: the room continues as the same room with a
// higher epoch, the remembered members and the rules are the same documents
// (even if the files next to the resume file were lost), the person allowed once
// is still pinned to its signing key, and every member has new sender keys.
func TestHostUpdateRestartCarriesTheRoomAndMakesNewKeys(t *testing.T) {
	bubble(t, func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "host")
		alice := newNodeAt(t, "Alice", dir, true, nil, false)
		bob := newNode(t, "Bob", nil)     // remembered
		carol := newNode(t, "Carol", nil) // allowed once
		if err := alice.e.Host(); err != nil {
			t.Fatal(err)
		}
		alice.waitPhase(PhaseConnected)
		joinMore(t, alice, bob, true)
		joinMore(t, alice, carol, false)
		waitFor(t, "roster of three", func() bool { return len(alice.e.Snapshot().Users) == 3 })
		alice.e.SetLocked(true)
		alice.e.SetSharePolicy(config.PolicyHost)
		waitFor(t, "documents signed", func() bool {
			_, r := alice.e.docs.Load().Registry()
			_, u := alice.e.docs.Load().Rules()
			return r != nil && len(r.Entries) == 1 && u != nil && u.Locked
		})
		regSigned, reg := alice.e.docs.Load().Registry()
		rulesSigned, rules := alice.e.docs.Load().Rules()
		if reg.Entries[0].Name != "Bob" || reg.Entries[0].Identity.X25519 != bob.e.identKey() {
			t.Fatalf("registry %+v", reg.Entries)
		}
		room0 := alice.e.rstate.Room()
		before := map[string]client.E2EStats{"alice": alice.keys(), "bob": bob.keys(), "carol": carol.keys()}
		for n, k := range before {
			if k.RoomKey.Fingerprint == 0 || k.Epoch == 0 {
				t.Fatalf("%s has no key before: %+v", n, k)
			}
		}

		addr := hostAddr(alice)
		token, _ := resume.NewToken()
		if k, err := alice.e.PrepareRestart(token); err != nil || k != RestartHost {
			t.Fatalf("%v %v", k, err)
		}
		alice.e.CloseForUpdate()
		alice.cfg.Close()
		// The files next to the resume file are gone: the resume file alone must
		// carry the room ID, the epoch counter, the documents and the pins.
		for _, f := range []string{"room.json", "registry.sig", "rules.sig"} {
			if err := os.Remove(filepath.Join(dir, f)); err != nil {
				t.Fatalf("%s: %v", f, err)
			}
		}
		alice2 := newNodeAt(t, "Alice", dir, true, nil, false, samePort(addr))
		if k, err := alice2.e.ResumeAfterUpdate(token); err != nil || k != RestartHost {
			t.Fatalf("%v %v", k, err)
		}
		bob.waitPhase(PhaseConnected)
		carol.waitPhase(PhaseConnected)
		waitFor(t, "roster of three", func() bool { return len(alice2.e.Snapshot().Users) == 3 })
		if n := len(alice2.e.Snapshot().Host.Pending); n != 0 {
			t.Fatalf("%d waiting for approval", n)
		}
		if alice2.e.rstate.Room() != room0 {
			t.Fatal("the room ID changed")
		}
		// Documents: the carried ones, unchanged.
		waitFor(t, "documents", func() bool { s, _ := alice2.e.docs.Load().Registry(); return s != nil })
		if s, r := alice2.e.docs.Load().Registry(); !bytes.Equal(s, regSigned) || r.Version != reg.Version {
			t.Fatal("registry not carried over")
		}
		if s, u := alice2.e.docs.Load().Rules(); !bytes.Equal(s, rulesSigned) || u.Version != rules.Version {
			t.Fatal("rules not carried over")
		}
		// The person allowed once is pinned to its key, the remembered one needs no pin.
		alice2.e.pinMu.Lock()
		pin := alice2.e.pins[carol.e.identKey()]
		alice2.e.pinMu.Unlock()
		if !bytes.Equal(pin, carol.e.ident.SignPublic()) {
			t.Fatal("the allow-once identity was not carried over")
		}
		// A higher epoch everywhere, and nobody keeps or reuses a key.
		waitFor(t, "new keys", func() bool {
			e := alice2.keys().Epoch
			return e > before["alice"].Epoch && bob.keys().Epoch == e && carol.keys().Epoch == e &&
				alice2.keys().RoomKey.Epoch == e && bob.keys().RoomKey.Epoch == e && carol.keys().RoomKey.Epoch == e
		})
		seen := map[uint64]string{}
		for n, k := range before {
			seen[k.RoomKey.Fingerprint] = n
		}
		for n, k := range map[string]client.E2EStats{"alice2": alice2.keys(), "bob": bob.keys(), "carol": carol.keys()} {
			if old, dup := seen[k.RoomKey.Fingerprint]; dup {
				t.Fatalf("%s uses the key %s used before the restart", n, old)
			}
			if k.RoomKey.Epoch <= before["alice"].Epoch {
				t.Fatalf("%s: key epoch %d did not go up (was %d)", n, k.RoomKey.Epoch, before["alice"].Epoch)
			}
			seen[k.RoomKey.Fingerprint] = n
		}
		if len(seen) != 6 {
			t.Fatalf("keys are not all different: %v", seen)
		}
		// A new member after the restart gets a still higher epoch and a still newer document.
		dave := newNode(t, "Dave", nil)
		alice2.e.SetLocked(false)
		joinMore(t, alice2, dave, true)
		waitFor(t, "registry with Dave", func() bool { _, r := alice2.e.docs.Load().Registry(); return r != nil && len(r.Entries) == 2 })
		if _, r := alice2.e.docs.Load().Registry(); r.Version <= reg.Version {
			t.Fatalf("registry version %d after %d", r.Version, reg.Version)
		}
		if _, u := alice2.e.docs.Load().Rules(); u.Version <= rules.Version || u.Locked {
			t.Fatalf("rules %+v", u)
		}
	})
}
