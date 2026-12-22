package server

import (
	"crypto/ed25519"
	"net/netip"
	"sort"
	"strings"
	"testing"
	"time"

	"squadvoice/internal/client"
	"squadvoice/internal/invite"
	"squadvoice/internal/members"
	"squadvoice/internal/proto"
)

func sendFrames(t testing.TB, c *client.Session, n int, start uint16) {
	t.Helper()
	opus := make([]byte, 100)
	for i := 0; i < n; i++ {
		if err := c.SendVoice(start+uint16(i), 0, opus); err != nil {
			t.Fatal(err)
		}
		time.Sleep(12 * time.Millisecond) // stay under the 100 packets/s limit
	}
	settle()
}

func TestAdmissionAndVoice(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		a := newPeer(t, "Alice")
		if err := a.ConnectInvite(h.invite(t, invite.Options{})); err != nil {
			t.Fatal(err)
		}
		waitState(t, a, client.StateWaiting)
		pend := waitPending(t, h, 1)
		// The forwarder knows the key but not the name; the name and the safety
		// code come to the host in the join request, over the pairwise channel.
		if pend[0].Name != "" || pend[0].SafetyCode != "" || pend[0].Fingerprint != proto.Fingerprint(a.key.Public) {
			t.Fatalf("pending info %+v", pend[0])
		}
		soon(t, 5*time.Second, "join request at the host", func() bool { return len(h.cli.Joins()) == 1 })
		j := h.cli.Joins()[0]
		if j.Name != "Alice" || j.SafetyCode != a.SafetyCode() || len(a.SafetyCode()) != 9 || j.Identity.X25519 != a.key.Public {
			t.Fatalf("join %+v vs sas %q", j, a.SafetyCode())
		}
		// A waiting client is not in the roster, and cannot send or hear voice.
		if len(h.srv.Users()) != 1 || len(a.Roster()) != 0 {
			t.Fatal("waiting client visible")
		}
		if err := a.SendVoice(1, 0, make([]byte, 50)); err == nil {
			t.Fatal("waiting client may send voice")
		}
		sendFrames(t, h.cli, 10, 1)
		if a.got(1) != 0 && len(a.voice) != 0 {
			t.Fatal("waiting client heard voice")
		}

		if err := h.srv.Allow(pend[0].ID, false); err != nil {
			t.Fatal(err)
		}
		waitState(t, a, client.StateConnected)
		until(t, "rosters", func() bool { return len(a.Roster()) == 2 && len(h.cli.Roster()) == 2 })
		r := a.Roster()
		if r[0].Name != "Host" || r[0].Flags&proto.FlagHost == 0 || r[1].Name != "Alice" {
			t.Fatalf("roster %+v", r)
		}
		uid := a.Status().UserID

		sendFrames(t, h.cli, 20, 100)
		until(t, "alice hears host", func() bool { return a.got(r[0].ID) >= 20 })
		sendFrames(t, a.Session, 20, 1)
		until(t, "host hears alice", func() bool { return h.voiceFrom(uid) >= 20 })
		if h.voiceFrom(r[0].ID) != 0 {
			t.Fatal("host heard itself")
		}
		if lp, _ := a.DownLoss(); a.RTT() < 0 || lp != 0 {
			t.Fatal("stats", a.RTT(), lp)
		}

		// mute/deafen state reaches the roster; deafened users get no voice
		a.SetState(true, true)
		until(t, "flags", func() bool {
			for _, e := range h.cli.Roster() {
				if e.ID == uid && e.Flags&proto.FlagMuted != 0 && e.Flags&proto.FlagDeafened != 0 {
					return true
				}
			}
			return false
		})
		before := a.got(r[0].ID)
		sendFrames(t, h.cli, 10, 200)
		advance(100 * time.Millisecond)
		if a.got(r[0].ID) != before {
			t.Fatal("deafened user received voice")
		}
		a.SetState(false, false)

		// server mute drops the user's voice
		if err := h.srv.SetServerMuted(uid, true); err != nil {
			t.Fatal(err)
		}
		// The roster of the SetState above may have gone out at this very instant;
		// the next one then waits for minRosterGap (100 ms).
		settled(t, "server muted flag", func() bool {
			for _, e := range h.cli.Roster() {
				if e.ID == uid && e.Flags&proto.FlagServerMuted != 0 {
					return true
				}
			}
			return false
		})
		n := h.voiceFrom(uid)
		sendFrames(t, a.Session, 10, 500)
		advance(100 * time.Millisecond)
		if h.voiceFrom(uid) != n {
			t.Fatal("server-muted voice relayed")
		}
	})
}

func TestDenyConsumesInviteAndEnds(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		code := h.invite(t, invite.Options{})
		a := newPeer(t, "Mallory")
		a.ConnectInvite(code)
		pend := waitPending(t, h, 1)
		if err := h.srv.Deny(pend[0].ID); err != nil {
			t.Fatal(err)
		}
		waitEnded(t, a.Session, client.ReasonDenied)
		if len(h.srv.Pending()) != 0 || len(h.srv.Invites()) != 0 {
			t.Fatal("state left behind", h.srv.Invites())
		}
		b := newPeer(t, "Bob")
		b.ConnectInvite(code)
		waitEnded(t, b.Session, client.ReasonUnreachable)
		if h.srv.Deny(12345) == nil || h.srv.Allow(12345, false) == nil {
			t.Fatal("unknown pending id accepted")
		}
	})
}

func TestInviteFailures(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		// revoked
		code, info, _ := h.srv.CreateInvite(invite.Options{})
		h.srv.RevokeInvite(info.ID)
		a := newPeer(t, "A")
		a.ConnectInvite(code)
		waitEnded(t, a.Session, client.ReasonUnreachable)
		// used up
		code = h.invite(t, invite.Options{})
		b := newPeer(t, "B")
		h.join2(t, b, code, false)
		c := newPeer(t, "C")
		c.ConnectInvite(code)
		waitEnded(t, c.Session, client.ReasonUnreachable)
		// garbage invites never start a session
		d := newPeer(t, "D")
		if d.ConnectInvite("SQ1-NOPE") == nil {
			t.Fatal("garbage invite accepted")
		}
	})
}

func (h *host) join2(t *testing.T, p *peer, code string, remember bool) {
	t.Helper()
	if err := p.ConnectInvite(code); err != nil {
		t.Fatal(err)
	}
	pend := waitPending(t, h, 1)
	if err := h.srv.Allow(pend[0].ID, remember); err != nil {
		t.Fatal(err)
	}
	waitState(t, p, client.StateConnected)
}

func TestInviteExpiry(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		code := h.invite(t, invite.Options{Expiry: 200 * time.Millisecond})
		advance(300 * time.Millisecond)
		a := newPeer(t, "A")
		a.ConnectInvite(code)
		waitEnded(t, a.Session, client.ReasonUnreachable)
	})
}

func TestRememberAndRejoinByRoom(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		rooms, _ := client.OpenRoomStore("")
		key := kp(t)
		a := newPeerKey(t, "Alice", key)
		a2 := newClient(t, client.Config{Key: key, Name: "Alice", Timings: cliTimings(), Bind4: "127.0.0.1:0", Rooms: rooms, Label: "Squad"})
		t.Cleanup(a2.Close)
		if err := a2.ConnectInvite(h.invite(t, invite.Options{})); err != nil {
			t.Fatal(err)
		}
		pend := waitPending(t, h, 1)
		if err := h.srv.Allow(pend[0].ID, true); err != nil {
			t.Fatal(err)
		}
		waitState(t, a2, client.StateConnected)
		if !h.mem.Has(key.Public) {
			t.Fatal("not remembered")
		}
		ms := h.srv.Members()
		if len(ms) != 1 || !ms[0].Online {
			t.Fatal(ms)
		}
		rl := rooms.List()
		if len(rl) != 1 || rl[0].Label != "Squad" || rl[0].HostKey != h.ident.Public {
			t.Fatal("room not saved", rl)
		}
		a2.Close()
		until(t, "alice gone", func() bool { return len(h.srv.Users()) == 1 })

		// rejoin by room, no invite, no approval
		b := newPeerKey(t, "Alice", key)
		_ = a
		if err := b.ConnectRoom(rl[0]); err != nil {
			t.Fatal(err)
		}
		waitState(t, b, client.StateConnected)
		if len(h.srv.Pending()) != 0 {
			t.Fatal("remembered member had to wait")
		}
		// a fresh invite for an approved device also works, and is not consumed
		c := newPeerKey(t, "Alice", key)
		b.Close()
		until(t, "b gone", func() bool { return len(h.srv.Users()) == 1 })
		code := h.invite(t, invite.Options{})
		if err := c.ConnectInvite(code); err != nil {
			t.Fatal(err)
		}
		waitState(t, c, client.StateConnected)
		if len(h.srv.Invites()) != 1 || h.srv.Invites()[0].UsesLeft != 1 {
			t.Fatal("invite consumed by an already approved device")
		}
		// removing the member disconnects it; it must use an invite again
		if err := h.srv.RemoveMember(key.Public); err != nil {
			t.Fatal(err)
		}
		waitEnded(t, c.Session, client.ReasonKicked)
		d := newPeerKey(t, "Alice", key)
		d.ConnectRoom(rl[0])
		waitEnded(t, d.Session, client.ReasonUnreachable)
	})
}

// Rebinds the old port after a restart, so it must not run in parallel with
// tests that bind ephemeral ports.
func TestAllowOnceSurvivesReconnectButNotRestart(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		key := kp(t)
		a := newPeerKey(t, "Al", key)
		h.join(t, a, false)
		room := h.room()
		a.CloseWithoutBye() // a network loss: the admission stays for the reconnect window
		silentGone(t, h, 1)
		b := newPeerKey(t, "Al", key)
		b.ConnectRoom(room)
		waitState(t, b, client.StateConnected)
		if h.mem.Has(key.Public) {
			t.Fatal("allow-once was remembered")
		}
		b.CloseWithoutBye()

		// after a restart an allow-once device needs a new invite
		h.srv.Stop()
		addr := h.addr()
		mem, _ := members.Open(h.memPath)
		srv2, err := startServer(t, Config{Identity: h.ident, HostSign: h.sign.Public().(ed25519.PublicKey), Room: h.roomID, HostClientKey: h.hostKey.Public, Members: mem, Tap: h.tapFn,
			Listen4: addr.String(), DisableIPv6: true, Candidates: []netip.AddrPort{addr}, Timings: srvTimings()})
		if err != nil {
			t.Fatal(err)
		}
		defer srv2.Stop()
		h.cur.Store(srv2) // the host's own client asks the running server about user IDs
		c := newPeerKey(t, "Al", key)
		c.ConnectRoom(room)
		waitEnded(t, c.Session, client.ReasonUnreachable)
	})
}

func TestLockKickBan(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		key := kp(t)
		a := newPeerKey(t, "Al", key)
		h.join(t, a, false)
		room := h.room()

		h.srv.SetLocked(true)
		if !h.srv.Locked() {
			t.Fatal()
		}
		// a stranger with a valid invite is turned away
		b := newPeer(t, "Bo")
		b.ConnectInvite(h.invite(t, invite.Options{}))
		waitEnded(t, b.Session, client.ReasonLocked)
		if len(h.srv.Pending()) != 0 {
			t.Fatal("locked room queued a stranger")
		}
		// an already admitted device may reconnect
		a.CloseWithoutBye()
		silentGone(t, h, 1)
		a2 := newPeerKey(t, "Al", key)
		a2.ConnectRoom(room)
		waitState(t, a2, client.StateConnected)
		h.srv.SetLocked(false)

		// kick: ended, banned even with a fresh invite
		var uid uint8
		for _, u := range h.srv.Users() {
			if !u.Host {
				uid = u.ID
			}
		}
		if err := h.srv.Kick(uid); err != nil {
			t.Fatal(err)
		}
		waitEnded(t, a2.Session, client.ReasonKicked)
		a3 := newPeerKey(t, "Al", key)
		a3.ConnectInvite(h.invite(t, invite.Options{}))
		waitEnded(t, a3.Session, client.ReasonUnreachable)
		if len(h.srv.Pending()) != 0 {
			t.Fatal("banned key reached the waiting room")
		}
		for _, u := range h.srv.Users() {
			if u.Host {
				if err := h.srv.Kick(u.ID); err != ErrIsHost {
					t.Fatal("host kickable")
				}
			}
		}
		if h.srv.Kick(200) == nil {
			t.Fatal("kicked nobody")
		}
	})
}

func TestKickForgetsRememberedMember(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		a := newPeer(t, "Al")
		h.join(t, a, true)
		var uid uint8
		for _, u := range h.srv.Users() {
			if !u.Host {
				uid = u.ID
			}
		}
		h.srv.Kick(uid)
		waitEnded(t, a.Session, client.ReasonKicked)
		if h.mem.Has(a.key.Public) || len(h.srv.Members()) != 0 {
			t.Fatal("kicked member still remembered")
		}
	})
}

func TestDuplicateNames(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		a, b, c := newPeer(t, "Sam"), newPeer(t, "sam"), newPeer(t, "Sam‮")
		a.ConnectInvite(h.invite(t, invite.Options{}))
		b.ConnectInvite(h.invite(t, invite.Options{}))
		pend := waitPending(t, h, 2)
		soon(t, 5*time.Second, "join requests", func() bool { return len(h.cli.Joins()) == 2 })
		for _, p := range pend {
			h.srv.Allow(p.ID, false)
		}
		c.ConnectInvite(h.invite(t, invite.Options{}))
		pend = waitPending(t, h, 1)
		soon(t, 5*time.Second, "join request", func() bool { return len(h.cli.Joins()) == 1 })
		if j := h.cli.Joins()[0]; j.Name != "Sam" {
			t.Fatal(j) // the control character is gone
		}
		h.srv.Allow(pend[0].ID, false)
		soon(t, 10*time.Second, "names", func() bool { return len(h.cli.Roster()) == 4 })
		var names []string
		for _, e := range h.cli.Roster() {
			names = append(names, strings.ToLower(e.Name))
		}
		sort.Strings(names)
		if strings.Join(names, ",") != "host,sam,sam (2),sam (3)" {
			t.Fatal(names)
		}
	})
}

func TestWaitingRoomLimitAndSingleInviteRace(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		var ps []*peer
		for i := 0; i < 5; i++ {
			p := newPeer(t, "p")
			p.ConnectInvite(h.invite(t, invite.Options{}))
			ps = append(ps, p)
		}
		soon(t, 10*time.Second, "full", func() bool {
			full := 0
			for _, p := range ps {
				if st := p.Status(); st.State == client.StateEnded && st.Reason == client.ReasonFull {
					full++
				}
			}
			return full == 1 && len(h.srv.Pending()) == 4
		})

		// one single-use invite, two devices at once: only one may wait on it
		h2 := newHost(t, hostOpts{})
		code := h2.invite(t, invite.Options{})
		x, y := newPeer(t, "x"), newPeer(t, "y")
		x.ConnectInvite(code)
		y.ConnectInvite(code)
		soon(t, 10*time.Second, "one waits, one fails", func() bool {
			return len(h2.srv.Pending()) == 1 &&
				(x.State() == client.StateEnded || y.State() == client.StateEnded)
		})
	})
}

func TestHostStopNotifiesClients(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		a := newPeer(t, "Al")
		h.join(t, a, false)
		h.srv.Stop()
		waitEnded(t, a.Session, client.ReasonHostClosed)
		waitEnded(t, h.cli, client.ReasonHostClosed)
	})
}

// Rebinds the old port after a restart, so it must not run in parallel with
// tests that bind ephemeral ports.
func TestReconnectAfterServerRestart(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		a := newPeer(t, "Al")
		h.join(t, a, true)
		addr := h.addr()
		h.srv.Abort() // crash: no Bye
		soon(t, 10*time.Second, "a reconnecting", func() bool { return a.State() == client.StateReconnecting })
		mem, _ := members.Open(h.memPath)
		srv2, err := startServer(t, Config{Identity: h.ident, HostSign: h.sign.Public().(ed25519.PublicKey), Room: h.roomID, HostClientKey: h.hostKey.Public, Members: mem, Tap: h.tapFn,
			Listen4: addr.String(), DisableIPv6: true, Candidates: []netip.AddrPort{addr}, Timings: srvTimings()})
		if err != nil {
			t.Fatal(err)
		}
		defer srv2.Stop()
		h.cur.Store(srv2) // the host's own client asks the running server about user IDs
		soon(t, 30*time.Second, "both reconnected", func() bool {
			return a.State() == client.StateConnected && h.cli.State() == client.StateConnected
		})
		h.hostUID.Store(uint32(h.cli.Status().UserID)) // the new server may have numbered them the other way round
		until(t, "both in roster", func() bool { return len(srv2.Users()) == 2 })
		if len(srv2.Pending()) != 0 {
			t.Fatal("remembered member waited after restart")
		}
		// voice flows again
		uid := a.Status().UserID
		sendFrames(t, a.Session, 10, 1)
		until(t, "voice after restart", func() bool { return h.voiceFrom(uid) >= 10 })
	})
}

// Rebinds the old port after a restart, so it must not run in parallel with
// tests that bind ephemeral ports.
func TestWaitingClientReconnectsWithInvite(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		a := newPeer(t, "Al")
		a.ConnectInvite(h.invite(t, invite.Options{}))
		waitState(t, a, client.StateWaiting)
		addr := h.addr()
		h.srv.Abort()
		soon(t, 10*time.Second, "reconnecting", func() bool { return a.State() == client.StateReconnecting })
		// a new server with the same identity but fresh state: the old invite is
		// gone with the restart, so the waiting client keeps retrying and ends
		mem, _ := members.Open("")
		srv2, err := startServer(t, Config{Identity: h.ident, HostSign: h.sign.Public().(ed25519.PublicKey), Room: h.roomID, HostClientKey: h.hostKey.Public, Members: mem, Tap: h.tapFn,
			Listen4: addr.String(), DisableIPv6: true, Candidates: []netip.AddrPort{addr}, Timings: srvTimings()})
		if err != nil {
			t.Fatal(err)
		}
		defer srv2.Stop()
		h.cur.Store(srv2) // the host's own client asks the running server about user IDs
		waitEnded(t, a.Session, client.ReasonUnreachable)
	})
}

// "Allow once" lasts until the person leaves: Leave ends it for good, a lost
// connection (or a leave for an update restart) does not, until the reconnect
// window is over.
func TestAllowOnceEndsOnLeave(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		key := kp(t)
		a := newPeerKey(t, "Al", key)
		h.join(t, a, false)
		room := h.room()
		a.Close() // Bye(leave)
		until(t, "gone", func() bool { return len(h.srv.Users()) == 1 })
		b := newPeerKey(t, "Al", key)
		b.ConnectRoom(room)
		waitEnded(t, b.Session, client.ReasonUnreachable)
		if len(h.srv.Pending()) != 0 {
			t.Fatal("a person who left was queued again without an invite")
		}
		// a new invite and a new approval bring the person back
		c := newPeerKey(t, "Al", key)
		h.join(t, c, false)
	})
}

func TestAllowOnceSurvivesRestartLeaveButLapses(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{tm: func(tm *Timings) { tm.ReconnectWindow = 700 * time.Millisecond }})
		key := kp(t)
		a := newPeerKey(t, "Al", key)
		h.join(t, a, false)
		room := h.room()
		a.CloseForUpdate()
		until(t, "gone", func() bool { return len(h.srv.Users()) == 1 })
		b := newPeerKey(t, "Al", key)
		b.ConnectRoom(room)
		waitState(t, b, client.StateConnected)
		b.CloseWithoutBye()
		silentGone(t, h, 1)
		advance(1200 * time.Millisecond) // the window is over
		c := newPeerKey(t, "Al", key)
		c.ConnectRoom(room)
		waitEnded(t, c.Session, client.ReasonUnreachable)
	})
}
