package engine

import (
	"path/filepath"
	"testing"
	"time"
)

func userNamed(n *node, name string) (UserView, bool) { return n.userByName(name) }

// join brings guest g into host's room using a fresh invite.
func admit(t *testing.T, host, g *node) {
	t.Helper()
	code, err := host.e.CreateInvite(time.Hour, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.e.Join(code); err != nil {
		t.Fatal(err)
	}
	// A device already admitted in this run is let straight in; a new one waits.
	waitFor(t, "waiting or connected", func() bool {
		if g.e.Snapshot().Phase == PhaseConnected {
			return true
		}
		if p := host.e.Snapshot().Host.Pending; len(p) == 1 {
			_ = host.e.Allow(p[0].ID, false)
		}
		return false
	})
	g.waitPhase(PhaseConnected)
	waitFor(t, "roster", func() bool { return len(host.e.Snapshot().Users) == 2 && len(g.e.Snapshot().Users) == 2 })
}

func setPrefs(t *testing.T, n *node, other string, pct int, muted bool) {
	t.Helper()
	waitFor(t, "user visible", func() bool { _, ok := n.userByName(other); return ok })
	u, _ := n.userByName(other)
	n.e.SetUserVolume(u.ID, pct)
	n.e.SetUserMuted(u.ID, muted)
}

func wantPrefs(t *testing.T, label string, n *node, other string, pct int, muted bool) {
	t.Helper()
	waitFor(t, label, func() bool {
		u, ok := n.userByName(other)
		return ok && u.VolumePct == pct && u.LocalMuted == muted
	})
}

// TestUserPrefsSurviveRejoinAndRestart checks per-user volume and local mute,
// as host and as guest, across leave/rejoin and a full restart of both apps.
func TestUserPrefsSurviveRejoinAndRestart(t *testing.T) {
	hd, gd := filepath.Join(t.TempDir(), "host"), filepath.Join(t.TempDir(), "guest")
	h := newNodeAt(t, "Hosty", hd, true, nil, false)
	g := newNodeAt(t, "Guesty", gd, true, nil, false)
	if err := h.e.Host(); err != nil {
		t.Fatal(err)
	}
	h.waitPhase(PhaseConnected)
	admit(t, h, g)
	setPrefs(t, g, "Hosty", 50, true)    // guest's view of the host
	setPrefs(t, h, "Guesty", 150, false) // host's view of the guest

	// Leave and rejoin.
	g.e.Leave()
	waitFor(t, "guest gone", func() bool { return len(h.e.Snapshot().Users) == 1 })
	admit(t, h, g)
	wantPrefs(t, "guest prefs after rejoin", g, "Hosty", 50, true)
	wantPrefs(t, "host prefs after rejoin", h, "Guesty", 150, false)

	// Restart both apps: close, flush, reopen from disk.
	g.e.Close()
	h.e.Close()
	g.cfg.Close()
	h.cfg.Close()
	h2 := newNodeAt(t, "Hosty", hd, true, nil, false)
	g2 := newNodeAt(t, "Guesty", gd, true, nil, false)
	if err := h2.e.Host(); err != nil {
		t.Fatal(err)
	}
	h2.waitPhase(PhaseConnected)
	admit(t, h2, g2)
	wantPrefs(t, "guest prefs after restart", g2, "Hosty", 50, true)
	wantPrefs(t, "host prefs after restart", h2, "Guesty", 150, false)
}

// A preference set for a user who is in the roster but has no playback state
// yet (the roster is ahead of reconcileRemotes) is stored by name and applied
// when the remote appears.
func TestPrefSetBeforeRemoteExistsIsKept(t *testing.T) {
	h := newNode(t, "Hosty", nil)
	g := newNode(t, "Guesty", nil)
	room(t, h, g)
	u := UserView{ID: g.uid("Hosty")}
	// Put g back into the state "roster known, remote not created yet".
	g.e.rmu.Lock()
	if g.e.remotes[u.ID].Swap(nil) != nil {
		g.e.nRemote--
	}
	g.e.rmu.Unlock()
	g.e.SetUserVolume(u.ID, 60)
	g.e.SetUserMuted(u.ID, true)
	sess := g.e.cur.Load()
	st := sess.Status()
	g.e.reconcileRemotes(sess, st.Roster, int(st.UserID), g.e.hostKeyForTest())
	wantPrefs(t, "prefs applied when the remote appears", g, "Hosty", 60, true)
}

// A notification from a session that has ended must not recreate playback
// state after the room was cleared.
func TestStaleReconcileAfterLeaveCreatesNothing(t *testing.T) {
	h := newNode(t, "Hosty", nil)
	g := newNode(t, "Guesty", nil)
	room(t, h, g)
	sess := g.e.cur.Load()
	st := sess.Status()
	hk := g.e.hostKeyForTest()
	g.e.Leave()
	g.e.reconcileRemotes(sess, st.Roster, int(st.UserID), hk)
	g.e.rmu.Lock()
	n := g.e.nRemote
	g.e.rmu.Unlock()
	if n != 0 {
		t.Fatalf("%d remotes created by a stale notification", n)
	}
}
