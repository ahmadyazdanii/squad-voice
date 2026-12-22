package server

import (
	"errors"
	"net/netip"
	"sync"
	"testing"
	"time"

	"squadvoice/internal/client"
	"squadvoice/internal/proto"
)

func otherUID(h *host) uint8 {
	for _, u := range h.srv.Users() {
		if !u.Host {
			return u.ID
		}
	}
	return 0
}

// 1. A server-muted user cannot shed the mute by reconnecting.
func TestServerMuteSurvivesReconnect(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		a := newPeer(t, "Al")
		h.join(t, a, true)
		h.srv.SetServerMuted(otherUID(h), true)
		a.Close()
		until(t, "gone", func() bool { return len(h.srv.Users()) == 1 })
		b := newPeerKey(t, "Al", a.key)
		b.ConnectRoom(h.room())
		waitState(t, b, client.StateConnected)
		uid := b.Status().UserID
		sendFrames(t, b.Session, 10, 1)
		advance(100 * time.Millisecond)
		if h.voiceFrom(uid) != 0 {
			t.Fatal("reconnect lifted the server mute")
		}
		h.srv.SetServerMuted(uid, false)
		sendFrames(t, b.Session, 10, 100)
		until(t, "unmuted voice", func() bool { return h.voiceFrom(uid) >= 5 })
	})
}

// 2. Approval is re-checked at confirmation.
func TestStaleApprovalIsRejectedAtConfirm(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		key := kp(t)
		rc := h.rawMember(t, key, uint64(time.Now().UnixMilli()))
		if !rc.tryHandshake() {
			t.Fatal("handshake")
		}
		if err := h.srv.RemoveMember(key.Public); err != nil {
			t.Fatal(err)
		}
		rc.send(proto.AppendPing(nil, proto.Ping{}))
		if got := rc.drain(300 * time.Millisecond); len(got) != 0 {
			t.Fatalf("removed member got replies: %v", got)
		}
		if len(h.srv.Users()) != 1 || len(h.srv.Pending()) != 0 {
			t.Fatal("removed member was admitted or queued")
		}
		h.srv.mu.RLock()
		_, run := h.srv.admittedRun[key.Public]
		h.srv.mu.RUnlock()
		if run {
			t.Fatal("admittedRun re-added")
		}

		// same for a ban that lands between handshake and confirmation
		k2 := kp(t)
		r2 := h.rawMember(t, k2, uint64(time.Now().UnixMilli()))
		if !r2.tryHandshake() {
			t.Fatal("handshake")
		}
		h.srv.mu.Lock()
		h.srv.banned[k2.Public] = struct{}{}
		h.srv.mu.Unlock()
		r2.send(proto.AppendPing(nil, proto.Ping{}))
		if got := r2.drain(300 * time.Millisecond); len(got) != 0 || len(h.srv.Users()) != 1 {
			t.Fatalf("banned key admitted: %v", got)
		}
	})
}

// 3. Control packets are rate limited and only admitted users force rosters.
func TestControlFloodIsLimited(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		rc := h.rawInvite(t, "Eve") // stays in the waiting room
		if !rc.tryHandshake() {
			t.Fatal("handshake")
		}
		base := h.srv.rosterSends.Load()
		for i := 0; i < 300; i++ {
			rc.send(proto.AppendPing(nil, proto.Ping{State: byte(i & 3)}))
		}
		got := rc.drain(300 * time.Millisecond)
		if got[proto.MsgPong] > 25 {
			t.Fatalf("%d pongs for a 300-ping flood", got[proto.MsgPong])
		}
		if n := h.srv.rosterSends.Load() - base; n > 6 {
			t.Fatalf("waiting client forced %d rosters", n)
		}
		// forced rosters are coalesced, and the last change still goes out
		base = h.srv.rosterSends.Load()
		end := time.Now().Add(300 * time.Millisecond)
		for time.Now().Before(end) {
			h.srv.kickMaintenance()
			advance(time.Millisecond)
		}
		if n := h.srv.rosterSends.Load() - base; n > 8 {
			t.Fatalf("%d rosters in 300ms", n)
		}
	})
}

// 4. Allow undoes the member write when the waiting client vanished meanwhile.
func TestAllowRechecksAfterDiskWrite(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		rc := h.rawInvite(t, "Eve")
		if !rc.tryHandshake() {
			t.Fatal("handshake")
		}
		rc.send(proto.AppendPing(nil, proto.Ping{}))
		pend := waitPending(t, h, 1)
		// the pending entry disappears while the member write is in progress
		denied, proceed := make(chan struct{}), make(chan struct{})
		var once sync.Once
		h.mem.SetWriteHook(func() error { once.Do(func() { close(denied); <-proceed }); return nil })
		done := make(chan error, 1)
		go func() { done <- h.srv.Allow(pend[0].ID, true) }()
		<-denied
		h.srv.Deny(pend[0].ID)
		close(proceed)
		err := <-done
		if err != ErrNotFound {
			t.Fatalf("Allow returned %v for a vanished client", err)
		}
		if h.mem.Has(rc.key.Public) {
			t.Fatal("member write was not undone")
		}
	})
}

// 5. One key holds at most one unconfirmed session.
func TestOneUnconfirmedSessionPerKey(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		key := kp(t)
		ts := uint64(time.Now().UnixMilli())
		for i := 0; i < 8; i++ {
			rc := h.rawMember(t, key, ts+uint64(i))
			if !rc.tryHandshake() {
				t.Fatal("handshake", i)
			}
		}
		h.srv.mu.RLock()
		n := len(h.srv.sessions)
		h.srv.mu.RUnlock()
		if n != 2 { // host client + one unconfirmed
			t.Fatalf("%d sessions", n)
		}
		other := h.rawMember(t, kp(t), ts)
		if !other.tryHandshake() {
			t.Fatal("another key was locked out")
		}
	})
}

// 6. IPv6 sources are limited per /64.
func TestLimiterUsesIPv6Prefix(t *testing.T) {
	l := newLimiter()
	now := time.Now()
	ok := 0
	for i := 0; i < 40; i++ {
		a := netip.MustParseAddr("2001:db8:1:2::1").As16()
		a[15], a[14], a[8] = byte(i), byte(i*7), byte(i) // vary only the host bits
		if i%2 == 0 {
			a[15] = 0
		}
		a[8] = byte(i)
		if l.allow(netip.AddrFrom16(a), now) {
			ok++
		}
	}
	if ok != 10 {
		t.Fatalf("allowed %d from one /64, want 10", ok)
	}
	if !l.allow(netip.MustParseAddr("2001:db8:1:3::1"), now) {
		t.Fatal("different /64 should have its own bucket")
	}
}

func failWrites(h *host) func() {
	h.mem.SetWriteHook(func() error { return errors.New("disk full") })
	return func() { h.mem.SetWriteHook(nil) }
}

// Revocation must take effect even when the saved list cannot be updated.
func TestKickAndRemoveMemberSurviveWriteFailure(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		room := h.room()

		a := newPeer(t, "Al")
		h.join(t, a, true)
		ok := failWrites(h)
		if err := h.srv.Kick(otherUID(h)); !errors.Is(err, ErrNotPersisted) {
			t.Fatalf("Kick returned %v", err)
		}
		waitEnded(t, a.Session, client.ReasonKicked)
		if !h.mem.Has(a.key.Public) {
			t.Fatal("test setup: store should have rolled back")
		}
		b := newPeerKey(t, "Al", a.key)
		b.ConnectRoom(room)
		waitEnded(t, b.Session, client.ReasonUnreachable) // banned for the run
		ok()

		c := newPeer(t, "Cy")
		h.join(t, c, true)
		ok = failWrites(h)
		if err := h.srv.RemoveMember(c.key.Public); !errors.Is(err, ErrNotPersisted) {
			t.Fatalf("RemoveMember returned %v", err)
		}
		waitEnded(t, c.Session, client.ReasonKicked)
		d := newPeerKey(t, "Cy", c.key)
		d.ConnectRoom(room)
		waitEnded(t, d.Session, client.ReasonUnreachable) // not approved this run
		ok()
		if err := h.srv.RemoveMember(c.key.Public); err != nil {
			t.Fatal(err)
		}
		if h.mem.Has(c.key.Public) {
			t.Fatal("still remembered")
		}
	})
}

// The lock is re-checked at confirmation.
func TestLockAfterHandshakeIsHonoured(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		rc := h.rawInvite(t, "Eve")
		if !rc.tryHandshake() {
			t.Fatal("handshake")
		}
		h.srv.SetLocked(true)
		rc.send(proto.AppendPing(nil, proto.Ping{}))
		got := rc.drain(300 * time.Millisecond)
		if got[proto.MsgStatus] == 0 {
			t.Fatalf("no Locked status: %v", got)
		}
		if len(h.srv.Pending()) != 0 || len(h.srv.Users()) != 1 {
			t.Fatal("client got past the lock")
		}
	})
}
