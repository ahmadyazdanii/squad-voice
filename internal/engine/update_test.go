package engine

import (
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

func slowGiveUp() func(*Options) {
	return func(o *Options) { o.ClientTimings.ReconnectGiveUp = 1500 * time.Millisecond }
}

// A host updates during a call: guests come back by themselves, with the same
// approvals, invites, lock and server-mutes, even though the new host starts
// later than the normal give-up time, and a guest's music resumes.
func TestHostUpdateRestartKeepsTheCall(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "host")
	snd := &synthMusic{}
	smtc := &fakeSMTC{t: media.Track{AppID: "Spotify.exe", Title: "Blue Monday", Artist: "New Order", Playing: true}}
	alice := newNodeAt(t, "Alice", dir, true, nil, false)
	bob := musicNode(t, "Bob", snd, smtc, nil, slowGiveUp()) // allowed once, plays music
	carol := newNode(t, "Carol", nil)                        // allowed once, server-muted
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
	// Longer than the guests' normal give-up time (1.5 s / 2 s): they must keep waiting.
	time.Sleep(2500 * time.Millisecond)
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
}

// A guest updates during a call: the new process rejoins from the token.
func TestGuestUpdateRestartRejoins(t *testing.T) {
	gdir := filepath.Join(t.TempDir(), "guest")
	alice := newNode(t, "Alice", nil)
	bob := newNodeAt(t, "Bob", gdir, true, nil, false)
	room(t, alice, bob) // Bob is allowed for this run only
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
}

func TestResumeWithWrongTokenOrNothing(t *testing.T) {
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
}

// A normal Leave of a host still says goodbye (no update involved).
func TestHostLeaveStillClosesTheRoom(t *testing.T) {
	alice := newNode(t, "Alice", nil)
	bob := newNode(t, "Bob", nil)
	room(t, alice, bob)
	alice.e.Leave()
	waitFor(t, "Bob told the host closed", func() bool { return bob.e.Snapshot().EndReason == client.ReasonHostClosed })
}

var _ = config.PolicyEveryone

// A guest's screen share announces itself again after the host came back.
func TestHostUpdateRestartKeepsGuestShare(t *testing.T) {
	requireVideo(t)
	dir := filepath.Join(t.TempDir(), "host")
	alice := newNodeAt(t, "Alice", dir, true, nil, false)
	bob := newShareNode(t, "Bob", nil, slowGiveUp())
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
}
