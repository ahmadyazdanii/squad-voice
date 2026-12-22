package server

import (
	"testing"
	"time"

	"squadvoice/internal/invite"
	"squadvoice/internal/proto"
)

// The holder of one invite, in a locked room, sends Inits with fresh keys. Each
// is going to be rejected, but each holds an unconfirmed slot until it expires;
// with eight slots in all that used to keep out everybody else, a remembered
// member and the host's own client included. One invite now gets one rejected
// slot at a time, and approved people are not counted against the limit.
func TestRejectedInviteCannotFillTheTable(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{tm: func(tm *Timings) { tm.UnconfirmedTTL = 30 * time.Second }})
		inv, err := invite.Decode(h.invite(t, invite.Options{}))
		if err != nil {
			t.Fatal(err)
		}
		h.srv.SetLocked(true)
		came := 0
		for i := 0; i < 3*MaxUnconfirmed; i++ {
			c := newRaw(t, h.addr(), h.ident, kp(t), inv.Secret, proto.InitPayload{
				TimestampMs: uint64(time.Now().UnixMilli()), Mode: proto.ModeInvite, InviteID: inv.ID()})
			if c.tryHandshake() {
				came++
			}
		}
		if came != 1 {
			t.Fatalf("%d rejected sessions of one invite, want 1", came)
		}
		h.srv.mu.RLock()
		n := len(h.srv.sessions)
		h.srv.mu.RUnlock()
		if n != 2 { // the host's own client and the one rejected session
			t.Fatalf("%d sessions", n)
		}
		// A remembered member and the host's own client are not kept out.
		m := h.rawMember(t, kp(t), uint64(time.Now().UnixMilli()))
		if !m.tryHandshake() {
			t.Fatal("a remembered member was kept out")
		}
		host := newRaw(t, h.addr(), h.ident, h.hostKey, [32]byte{}, proto.InitPayload{TimestampMs: uint64(time.Now().UnixMilli()) + 1000, Mode: proto.ModeMember})
		if !host.tryHandshake() {
			t.Fatal("the host's own key was kept out")
		}
		// Another invite still gets its place.
		inv2, _ := invite.Decode(h.invite(t, invite.Options{}))
		c := newRaw(t, h.addr(), h.ident, kp(t), inv2.Secret, proto.InitPayload{
			TimestampMs: uint64(time.Now().UnixMilli()), Mode: proto.ModeInvite, InviteID: inv2.ID()})
		if !c.tryHandshake() {
			t.Fatal("another invite got no place")
		}
	})
}
