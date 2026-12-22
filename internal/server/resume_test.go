package server

import (
	"crypto/ed25519"
	"encoding/json"
	"net/netip"
	"testing"
	"time"

	"squadvoice/internal/client"
	"squadvoice/internal/invite"
	"squadvoice/internal/members"
	"squadvoice/internal/proto"
)

// restartHost simulates the update restart: export, hand off, start a new
// server with the same identity and port, and a new hosting client.
func restartHost(t *testing.T, h *host) *host {
	t.Helper()
	st := h.srv.ExportResume()
	// The state must survive its storage format.
	raw, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	var back ResumeState
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	addr := h.srv.Addr()
	h.cli.Close()
	h.srv.Handoff()
	h2 := &host{t: t, hostKey: kp(t), ident: h.ident, sign: h.sign, epochs: h.epochs, roomID: h.roomID, memPath: h.memPath, voiceGot: map[uint8]int{}}
	mem, err := members.Open(h.memPath)
	if err != nil {
		t.Fatal(err)
	}
	h2.mem = mem
	h2.srv, err = startServer(t, Config{Identity: h.ident, HostSign: h.sign.Public().(ed25519.PublicKey), Room: h.roomID, HostClientKey: h2.hostKey.Public, Members: mem,
		Listen4: addr.String(), DisableIPv6: true, Timings: srvTimings(), Resume: &back})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h2.srv.Stop)
	h2.srv.netMu.Lock()
	h2.srv.netSt.Candidates = []netip.AddrPort{addr}
	h2.srv.netMu.Unlock()
	h2.cli = newClient(t, client.Config{Network: netOf(t), Key: h2.hostKey, E2EKey: &h.ident, Sign: h.sign, Name: "Host", Timings: cliTimings(),
		Host: &client.HostConfig{Room: h.roomID, Epochs: h.epochs, KeyOf: h2.srv.UserKey}})
	if err := h2.cli.ConnectDirect(h.ident.Public, addr); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h2.cli.Close)
	waitState(t, h2.cli, client.StateConnected)
	return h2
}

func TestHostRestartKeepsGuestsAdmitted(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		once := newPeer(t, "Once")  // allowed for this run only
		member := newPeer(t, "Mem") // remembered
		h.join(t, once, false)
		h.join(t, member, true)
		h.srv.SetLocked(true)
		// A third invite, still unused, with 3 uses.
		code := h.invite(t, invite.Options{Uses: 3})

		h2 := restartHost(t, h)

		// Both guests come back without anyone approving them.
		soon(t, 30*time.Second, "both guests back", func() bool {
			return once.State() == client.StateConnected && member.State() == client.StateConnected
		})
		if n := len(h2.srv.Pending()); n != 0 {
			t.Fatalf("%d waiting after restart", n)
		}
		if !h2.srv.Locked() {
			t.Fatal("lock lost")
		}
		// The unused invite still exists with its uses and works for a new guest
		// (the room is locked, so the lock must keep it out: unlock first).
		if len(h2.srv.Invites()) != 1 || h2.srv.Invites()[0].UsesLeft != 3 {
			t.Fatalf("invites %+v", h2.srv.Invites())
		}
		if c, ok := h2.srv.InviteCode(h2.srv.Invites()[0].ID); !ok || c != code {
			t.Fatal("invite code changed")
		}
		h2.srv.SetLocked(false)
		late := newPeer(t, "Late")
		if err := late.ConnectInvite(code); err != nil {
			t.Fatal(err)
		}
		waitPending(t, h2, 1)
	})
}

func TestHostRestartKeepsMutesBansPolicies(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		a := newPeer(t, "A")
		b := newPeer(t, "B")
		h.join(t, a, false)
		h.join(t, b, false)
		aID, bID := a.Status().UserID, b.Status().UserID
		if err := h.srv.SetServerMuted(aID, true); err != nil {
			t.Fatal(err)
		}
		if err := h.srv.Kick(bID); err != nil {
			t.Fatal(err)
		}
		h.srv.SetSharePolicy(SharePolicyHostOnly)
		h.srv.SetMusicPolicy(MusicPolicyNobody)
		h.srv.SetShareUploadLimit(900)

		h2 := restartHost(t, h)
		var muted bool
		soon(t, 30*time.Second, "A back and muted again", func() bool {
			for _, u := range h2.srv.Users() {
				if u.ID == aID {
					muted = u.ServerMuted
				}
			}
			return muted
		})
		if h2.srv.SharePolicy() != SharePolicyHostOnly || h2.srv.MusicPolicy() != MusicPolicyNobody || h2.srv.ShareUploadLimit() != 900 {
			t.Fatal("policies lost")
		}
		// The banned guest stays out: its session never comes back.
		advance(600 * time.Millisecond)
		for _, u := range h2.srv.Users() {
			if u.ID == bID {
				t.Fatal("banned user is back")
			}
		}
	})
}

func TestHandoffTellsClientsToWait(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		g := newPeer(t, "G")
		h.join(t, g, true)
		h.cli.Close()
		h.srv.Handoff()
		// The client notices the silence after its silence timeout and then waits.
		soon(t, 10*time.Second, "restart notice", func() bool { return g.Status().HostRestarting })
		// Not ended by a Bye, and still waiting after the normal give-up time (2 min)...
		advance(2*time.Minute + 10*time.Second)
		if st := g.Status(); st.State == client.StateEnded {
			t.Fatalf("gave up despite the notice: %v", st.Reason)
		}
		// ... but only for as long as the notice allows (180 s at most).
		advanceUntil(t, proto.MaxHostRestartSeconds*time.Second, time.Second, "the wait for the host to end", func() bool { return g.Status().State == client.StateEnded })
		if r := g.Status().Reason; r != client.ReasonUnreachable {
			t.Fatalf("ended with %v, want unreachable", r)
		}
	})
}

func TestNormalStopStillEndsClients(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		g := newPeer(t, "G")
		h.join(t, g, true)
		h.srv.Stop()
		waitEnded(t, g.Session, client.ReasonHostClosed)
	})
}

func TestRestoreIsBoundedAndSafe(t *testing.T) {
	big := make([][32]byte, maxResumeKeys+50)
	for i := range big {
		big[i][0], big[i][1] = byte(i), byte(i>>8)
		big[i][2] = 1
	}
	banned := big[0]
	st := &ResumeState{Admitted: big, Banned: [][32]byte{banned}, SharePolicy: 77, Invites: []invite.State{{Code: "garbage"}}}
	h := newHostResume(t, st)
	h.srv.mu.RLock()
	defer h.srv.mu.RUnlock()
	if len(h.srv.admittedRun) > maxResumeKeys {
		t.Fatal("unbounded")
	}
	if _, ok := h.srv.admittedRun[banned]; ok {
		t.Fatal("banned key admitted")
	}
	if h.srv.sh.policy != SharePolicyEveryone {
		t.Fatal("invalid policy taken")
	}
	_ = proto.Version
}

func newHostResume(t *testing.T, st *ResumeState) *host {
	t.Helper()
	ident := kp(t)
	srv, err := startServer(t, Config{Identity: ident, Listen4: "127.0.0.1:0", DisableIPv6: true, Timings: srvTimings(), Resume: st})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Stop)
	return &host{srv: srv}
}
