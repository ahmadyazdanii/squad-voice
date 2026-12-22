package server

import (
	"testing"
	"time"

	"squadvoice/internal/proto"
)

// These tests call expire(now) with explicit times on the real sessions of a
// real server. No virtual time passes (the maintenance goroutine never runs: a
// bubble clock only moves when the test sleeps), so the instant a session
// expires is checked to the nanosecond.

// expireAt runs one expiry round at the instant base+d.
func expireAt(h *host, base int64, d time.Duration) { h.srv.expire(time.Unix(0, base+int64(d))) }

func hasUser(h *host, uid uint8) bool {
	for _, u := range h.srv.Users() {
		if u.ID == uid {
			return true
		}
	}
	return false
}

func TestSilentSessionExpiresExactlyAfterTheTimeout(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		a := h.shareMember(t)
		a.halt() // no more datagrams from a
		settle()
		last := h.sessOf(t, a.uid).lastRecv.Load()
		to := h.srv.tm.SilenceTimeout
		// The host's own client pings all the time: pretend it just did.
		h.sessOf(t, uint8(h.hostUID.Load())).lastRecv.Store(last + int64(to) + 1)
		expireAt(h, last, to) // silent for exactly the timeout: not yet
		if !hasUser(h, a.uid) {
			t.Fatal("expired when the silence just equalled the timeout")
		}
		expireAt(h, last, to+1) // one nanosecond longer
		if hasUser(h, a.uid) {
			t.Fatal("still there after the silence exceeded the timeout")
		}
		if !hasUser(h, uint8(h.hostUID.Load())) {
			t.Fatal("the host's own session was dropped with it")
		}
	})
}

// A session that is working for the reader (a relay claim saving to disk) is not silent.
func TestBusySessionDoesNotExpire(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		a := h.shareMember(t)
		a.halt()
		settle()
		sc := h.sessOf(t, a.uid)
		last := sc.lastRecv.Load()
		sc.busy.Store(true)
		expireAt(h, last, 10*h.srv.tm.SilenceTimeout)
		if !hasUser(h, a.uid) {
			t.Fatal("a busy session expired")
		}
		sc.busy.Store(false)
		expireAt(h, last, 10*h.srv.tm.SilenceTimeout)
		if hasUser(h, a.uid) {
			t.Fatal("an idle silent session survived")
		}
	})
}

// A handshake nobody confirmed with a first datagram goes after UnconfirmedTTL.
func TestUnconfirmedSessionExpiresExactlyAfterTheTTL(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		rc := h.rawInvite(t, "z")
		if !rc.tryHandshake() {
			t.Fatal("handshake")
		}
		sc := h.srv.lookup(rc.ps.ID)
		if sc == nil || sc.confirmed.Load() {
			t.Fatal("expected an unconfirmed session")
		}
		ttl := h.srv.tm.UnconfirmedTTL
		expireAt(h, sc.created, ttl)
		if h.srv.lookup(rc.ps.ID) == nil {
			t.Fatal("expired at exactly the TTL")
		}
		expireAt(h, sc.created, ttl+1)
		if h.srv.lookup(rc.ps.ID) != nil {
			t.Fatal("still there after the TTL")
		}
	})
}

// Somebody who waits for a decision for WaitingTimeout is sent away, denied, while
// they keep pinging (a waiting client is not silent).
func TestWaitingClientIsSentAwayAfterTheWaitingTimeout(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		rc := h.rawInvite(t, "w")
		if !rc.tryHandshake() {
			t.Fatal("handshake")
		}
		rc.send(proto.AppendPing(nil, proto.Ping{}))
		settle()
		if len(h.srv.Pending()) != 1 {
			t.Fatal("not waiting")
		}
		sc := h.srv.lookup(rc.ps.ID)
		wait := h.srv.tm.WaitingTimeout
		// Pretend it pinged right now, so only the waiting rule can act.
		sc.lastRecv.Store(sc.waitSince + int64(10*wait))
		expireAt(h, sc.waitSince, wait)
		if len(h.srv.Pending()) != 1 {
			t.Fatal("sent away at exactly the waiting timeout")
		}
		expireAt(h, sc.waitSince, wait+1)
		if len(h.srv.Pending()) != 0 {
			t.Fatal("still waiting after the waiting timeout")
		}
		settle()
		denied := false
		for dg := rc.read(0); dg != nil; dg = rc.read(0) {
			if pl, _, err := rc.ps.Open(nil, dg); err == nil && len(pl) > 0 && pl[0] == proto.MsgBye {
				denied = true
			}
		}
		if !denied {
			t.Fatal("the waiting client was not told (Bye)")
		}
	})
}

// "Allow once": the admission of someone who vanished lasts ReconnectWindow, then lapses.
func TestAllowOnceLapsesExactlyAfterTheReconnectWindow(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		rc := h.rawInvite(t, "once")
		if !rc.tryHandshake() {
			t.Fatal("handshake")
		}
		rc.send(proto.AppendPing(nil, proto.Ping{}))
		pend := waitPending(t, h, 1)
		if err := h.srv.Allow(pend[0].ID, false); err != nil {
			t.Fatal(err)
		}
		settle()
		sc := h.srv.lookup(rc.ps.ID)
		last := sc.lastRecv.Load()
		h.sessOf(t, uint8(h.hostUID.Load())).lastRecv.Store(last + int64(h.srv.tm.SilenceTimeout) + 1)
		expireAt(h, last, h.srv.tm.SilenceTimeout+1) // vanishes: expires, remembered as departed
		if hasUser(h, rc.uid) {
			t.Fatal("silent guest still in the room")
		}
		admitted := func() bool {
			h.srv.mu.RLock()
			defer h.srv.mu.RUnlock()
			_, ok := h.srv.admittedRun[rc.key.Public]
			return ok
		}
		if !admitted() {
			t.Fatal("the admission ended with the connection")
		}
		departed := last + int64(h.srv.tm.SilenceTimeout) + 1 // expire stamps the departure with the time it is given
		w := h.srv.tm.ReconnectWindow
		expireAt(h, departed, w-1)
		if !admitted() {
			t.Fatal("the admission lapsed before the reconnect window was over")
		}
		expireAt(h, departed, w)
		if admitted() {
			t.Fatal("the admission outlived the reconnect window")
		}
	})
}
