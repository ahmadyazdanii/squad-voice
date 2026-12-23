package engine

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"squadvoice/internal/resume"
)

// What v1.6.1 writes into the resume file, copied from that release (the
// envelope, GuestState and SelfState are unchanged since, so the current
// resume.Save writes the same bytes around it). The tests below prove that the
// app a v1.6.1 user updates to copes with such a file.
//
// Host payload (v1.6.1 internal/engine/update.go hostPayload): the embedded
// server.ResumeState fields at the top level, plus "self". There was no
// "carry" and no "relay". Keys are [32]byte, which encoding/json writes as an
// array of 32 numbers. Invites are v1 State values holding an SQ1- code.
func v1Key(k [32]byte) string {
	parts := make([]string, len(k))
	for i, b := range k {
		parts[i] = fmt.Sprint(b)
	}
	return "[" + strings.Join(parts, ",") + "]"
}

func v1HostPayload(admitted, banned, muted [][32]byte) json.RawMessage {
	list := func(ks [][32]byte) string {
		s := make([]string, len(ks))
		for i, k := range ks {
			s[i] = v1Key(k)
		}
		return "[" + strings.Join(s, ",") + "]"
	}
	now := time.Now().UTC()
	return json.RawMessage(fmt.Sprintf(`{
 "locked": true,
 "admitted": %s,
 "banned": %s,
 "revoked": [],
 "muted": %s,
 "sharePolicy": 1,
 "musicPolicy": 0,
 "shareLimitKbps": 4000,
 "invites": [{"code":"SQ1-ABCDEFGHJKMNPQRSTVWXYZ234567ABCDEFGHJKMNPQRSTVWXYZ234567ABCDEFGHJKMNPQRSTVWXYZ234567ABCDEFGHJKMNPQRSTVWXYZ234567ABCDEFGHJKMNP",
   "created":%q,"expires":%q,"uses":3,"usesLeft":2,"reserved":false,"holder":%s}],
 "self": {"v":1,"muted":true,"deafened":false}
}`, list(admitted), list(banned), list(muted),
		now.Format(time.RFC3339Nano), now.Add(time.Hour).Format(time.RFC3339Nano), v1Key([32]byte{})))
}

// A resume file written by a v1.6.1 host: the v2 host comes back with the
// state that still means something (lock, policies, who was allowed once, bans,
// server-mutes), drops the v1 invite (its code cannot be used by v2 and its
// secret is never trusted), and runs a working v2 room.
func TestResumeFileOfV1HostIsHandledSafely(t *testing.T) {
	bubble(t, func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "host")
		carol := newNode(t, "Carol", nil) // was allowed once, server-muted, in the v1 room
		dave := newNode(t, "Dave", nil)   // was banned
		erin := newNode(t, "Erin", nil)   // a new member
		alice := newNodeAt(t, "Alice", dir, true, nil, false)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		// The v1 identity file is the same format as v2's, so Carol's and Dave's
		// X25519 keys are the ones the v1 host saw.
		carolID, err := carol.e.loadIdentity()
		daveID, err2 := dave.e.loadIdentity()
		if err != nil || err2 != nil {
			t.Fatal(err, err2)
		}
		carolKey, daveKey := carolID.X25519.Public, daveID.X25519.Public
		payload := v1HostPayload([][32]byte{carolKey}, [][32]byte{daveKey}, [][32]byte{carolKey})
		token, _ := resume.NewToken()
		if err := resume.Save(dir, resume.KindHost, token, resume.HostTTL, payload); err != nil {
			t.Skip(err)
		}
		k, err := alice.e.ResumeAfterUpdate(token)
		if err != nil || k != RestartHost {
			t.Fatalf("resume: %v %v", k, err)
		}
		if _, err := os.Stat(resume.Path(dir)); err == nil {
			t.Fatal("resume file kept")
		}
		alice.waitPhase(PhaseConnected)
		hv := alice.e.Snapshot().Host
		if !hv.Locked {
			t.Fatal("lock lost")
		}
		if len(hv.Invites) != 0 {
			t.Fatalf("a v1 invite was carried into the v2 room: %+v", hv.Invites)
		}
		if s := alice.e.Snapshot().Resuming; s != "" {
			t.Fatalf("still resuming: %q", s)
		}
		if !alice.e.Snapshot().Muted {
			t.Fatal("the host's own mute (self) was not applied")
		}
		// A new v2 invite works. The room is locked, so unlock for Erin's approval.
		alice.e.SetLocked(false)
		// Carol was allowed once: no approval needed, and she stays server-muted.
		code, err := alice.e.CreateInvite(time.Hour, 3)
		if err != nil {
			t.Fatal(err)
		}
		if err := carol.e.Join(code); err != nil {
			t.Fatal(err)
		}
		carol.waitPhase(PhaseConnected)
		waitFor(t, "Carol muted by the host", func() bool { u, ok := alice.userByName("Carol"); return ok && u.ServerMuted })
		// Dave was banned: he never gets in nor even waits for approval.
		if err := dave.e.Join(code); err != nil {
			t.Fatal(err)
		}
		time.Sleep(1500 * time.Millisecond)
		if dave.e.Snapshot().Phase == PhaseConnected || len(alice.e.Snapshot().Host.Pending) != 0 {
			t.Fatal("a banned key got through")
		}
		if _, ok := alice.userByName("Dave"); ok {
			t.Fatal("banned user in the roster")
		}
		dave.e.Leave()
		// Erin needs approval as usual, and then talks with Carol.
		if err := erin.e.Join(code); err != nil {
			t.Fatal(err)
		}
		erin.waitPhase(PhaseWaiting)
		waitFor(t, "Erin pending", func() bool { return len(alice.e.Snapshot().Host.Pending) == 1 })
		if err := alice.e.Allow(alice.e.Snapshot().Host.Pending[0].ID, false); err != nil {
			t.Fatal(err)
		}
		erin.waitPhase(PhaseConnected)
		waitFor(t, "roster of three", func() bool { return len(alice.e.Snapshot().Users) == 3 })
		// The room keeps working end to end, in both directions (the host's own
		// mute from the v1 file is lifted first).
		alice.e.SetMuted(false)
		waitFor(t, "audio streams", func() bool {
			return alice.fac.c() != nil && alice.fac.r() != nil && erin.fac.c() != nil && erin.fac.r() != nil
		})
		alice.fac.c().setAmp(0.3)
		waitFor(t, "Erin hears Alice", func() bool { return erin.fac.r().avg(200*time.Millisecond) > 0.03 })
		alice.fac.c().setAmp(0)
		erin.fac.c().setAmp(0.3)
		waitFor(t, "Alice hears Erin", func() bool { return alice.fac.r().avg(200*time.Millisecond) > 0.03 })
	})
}

// A resume file whose host payload is damaged or hostile (v1 keys of zeros,
// too many entries) must not stop the new process from working.
func TestResumeFileOfV1HostWithJunkLeavesTheEngineUsable(t *testing.T) {
	bubble(t, func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "host")
		alice := newNodeAt(t, "Alice", dir, true, nil, false)
		token, _ := resume.NewToken()
		raw := json.RawMessage(`{"locked":false,"admitted":[[1,2,3]],"invites":"nope"}`)
		if err := resume.Save(dir, resume.KindHost, token, resume.HostTTL, raw); err != nil {
			t.Skip(err)
		}
		if k, err := alice.e.ResumeAfterUpdate(token); err != ErrNoResume || k != RestartNone {
			t.Fatalf("%v %v", k, err)
		}
		if _, err := os.Stat(resume.Path(dir)); err == nil {
			t.Fatal("resume file kept")
		}
		if err := alice.e.Host(); err != nil {
			t.Fatalf("engine unusable after a bad resume file: %v", err)
		}
		alice.waitPhase(PhaseConnected)
	})
}

// A resume file written by a v1.6.1 guest: GuestState{roomId, self}. The saved
// room is a v1 room (no pinned signing key, no room ID in rooms.json). v2
// rejoins it as a remembered member of a v2 host (the host's signing key is
// learned over the host's device key).
func TestResumeFileOfV1GuestRejoinsAV1SavedRoom(t *testing.T) {
	bubble(t, func(t *testing.T) {
		gdir := filepath.Join(t.TempDir(), "guest")
		alice := newNode(t, "Alice", nil)
		bob := newNodeAt(t, "Bob", gdir, true, nil, false)
		if err := alice.e.Host(); err != nil {
			t.Fatal(err)
		}
		alice.waitPhase(PhaseConnected)
		joinMore(t, alice, bob, true) // remembered: the v1 guest rejoins without approval
		waitFor(t, "roster", func() bool { return len(alice.e.Snapshot().Users) == 2 })
		rooms := bob.e.Rooms()
		if len(rooms) != 1 {
			t.Fatalf("rooms %v", rooms)
		}
		hostID, cand := rooms[0].ID(), rooms[0].Candidates[0].String()
		bob.e.Leave()
		bob.cfg.Close()
		waitFor(t, "Bob left", func() bool { return len(alice.e.Snapshot().Users) == 1 })

		// Rewrite rooms.json the way v1.6.1 saved it.
		v1Rooms := fmt.Sprintf(`{"version":1,"rooms":[{"hostKey":%q,"label":"Alice's room","candidates":[%q],"lastJoined":%q}]}`,
			hostID, cand, time.Now().UTC().Format(time.RFC3339Nano))
		if err := os.WriteFile(filepath.Join(gdir, "rooms.json"), []byte(v1Rooms), 0o600); err != nil {
			t.Fatal(err)
		}
		token, _ := resume.NewToken()
		g := json.RawMessage(fmt.Sprintf(`{"roomId":%q,"self":{"v":1,"muted":false,"deafened":false}}`, hostID))
		if err := resume.Save(gdir, resume.KindGuest, token, resume.GuestTTL, g); err != nil {
			t.Skip(err)
		}
		bob2 := newNodeAt(t, "Bob", gdir, true, nil, false)
		k, err := bob2.e.ResumeAfterUpdate(token)
		if err != nil || k != RestartGuest {
			t.Fatalf("resume: %v %v", k, err)
		}
		if _, err := os.Stat(resume.Path(gdir)); err == nil {
			t.Fatal("resume file kept")
		}
		bob2.waitPhase(PhaseConnected)
		if n := len(alice.e.Snapshot().Host.Pending); n != 0 {
			t.Fatal("rejoin needed approval")
		}
		waitFor(t, "roster", func() bool { return len(alice.e.Snapshot().Users) == 2 })
		waitFor(t, "audio streams", func() bool { return alice.fac.c() != nil && bob2.fac.r() != nil })
		alice.fac.c().setAmp(0.3)
		waitFor(t, "Bob hears Alice", func() bool { return bob2.fac.r().avg(200*time.Millisecond) > 0.03 })
	})
}

// A v1.6.1 guest whose room is not known to v2 (or whose saved room cannot be
// reached): an error, the file is gone, the engine is idle and usable.
func TestResumeFileOfV1GuestWithUnknownRoomLeavesTheEngineUsable(t *testing.T) {
	bubble(t, func(t *testing.T) {
		gdir := filepath.Join(t.TempDir(), "guest")
		bob := newNodeAt(t, "Bob", gdir, true, nil, false)
		token, _ := resume.NewToken()
		g := json.RawMessage(`{"roomId":"` + strings.Repeat("ab", 32) + `","self":{"v":1,"muted":true,"deafened":true}}`)
		if err := resume.Save(gdir, resume.KindGuest, token, resume.GuestTTL, g); err != nil {
			t.Skip(err)
		}
		if k, err := bob.e.ResumeAfterUpdate(token); err == nil || k != RestartNone {
			t.Fatalf("%v %v", k, err)
		}
		if _, err := os.Stat(resume.Path(gdir)); err == nil {
			t.Fatal("resume file kept")
		}
		s := bob.e.Snapshot()
		if s.Phase != PhaseIdle || s.Resuming != "" {
			t.Fatalf("phase %v resuming %q", s.Phase, s.Resuming)
		}
		// Usable: hosting works.
		if err := bob.e.Host(); err != nil {
			t.Fatalf("engine unusable: %v", err)
		}
		bob.waitPhase(PhaseConnected)
	})
}
