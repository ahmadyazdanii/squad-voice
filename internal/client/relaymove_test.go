package client_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"net/netip"
	"slices"
	"sync"
	"testing"
	"time"

	"squadvoice/internal/client"
	"squadvoice/internal/e2e"
	"squadvoice/internal/invite"
	"squadvoice/internal/proto"
	"squadvoice/internal/relaywire"
)

func relayAddr(t *testing.T) []byte {
	t.Helper()
	k, _ := proto.GenerateKeypair()
	a := relaywire.Address{Key: k.Public, Candidates: []netip.AddrPort{netip.MustParseAddrPort("203.0.113.9:7788")}}
	raw, err := a.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// The owner's session hands its members a signed RelayMove; they accept a
// newer version only, from the owner only.
func TestRelayMoveReachesMembersAndOnlyTheNewestCounts(t *testing.T) {
	client.Bubble(t, func(t *testing.T) {
		r := newRoom(t)
		box := r
		var mu sync.Mutex
		var got []uint32
		sign := r.hostSign
		_, bobSign, _ := ed25519.GenerateKey(rand.Reader)
		bob := newNode(t, "Bob", key(t), bobSign, func(c *client.Config) {
			c.OnRelayMove = func(m *e2e.RelayMove, _ []byte) {
				mu.Lock()
				got = append(got, m.Version)
				mu.Unlock()
			}
		})
		code, _, err := r.srv.CreateInvite(invite.Options{})
		if err != nil {
			t.Fatal(err)
		}
		if err := bob.s.ConnectInvite(code); err != nil {
			t.Fatal(err)
		}
		r.allow(bob, true)
		mk := func(version uint32, priv ed25519.PrivateKey, room e2e.RoomID) []byte {
			b, err := (&e2e.RelayMove{Room: room, Version: version, Address: relayAddr(t)}).Sign(priv)
			if err != nil {
				t.Fatal(err)
			}
			return b
		}
		seen := func(v uint32) bool {
			mu.Lock()
			defer mu.Unlock()
			for _, g := range got {
				if g == v {
					return true
				}
			}
			return false
		}
		// a move signed by someone else, or for another room: never reported
		other, evilSign := e2e.RoomID{9}, func() ed25519.PrivateKey { _, k, _ := ed25519.GenerateKey(rand.Reader); return k }()
		box.setMove(mk(50, evilSign, r.roomID))
		time.Sleep(1200 * time.Millisecond)
		box.setMove(mk(51, sign, other))
		time.Sleep(1200 * time.Millisecond)
		if seen(50) || seen(51) {
			t.Fatalf("a forged move was accepted: %v", got)
		}
		// the real one
		box.setMove(mk(3, sign, r.roomID))
		t0 := time.Now()
		eventually(t, "the move arrives", func() bool { return seen(3) })
		// The host's session polls for a move on its pump tick (40 ms).
		if d := time.Since(t0); d > 40*time.Millisecond {
			t.Fatalf("the move arrived after %v", d)
		}
		// an older one (a replay) and a repeat are refused, a newer one is taken
		box.setMove(mk(2, sign, r.roomID))
		time.Sleep(1200 * time.Millisecond)
		if seen(2) {
			t.Fatal("an older move was accepted")
		}
		box.setMove(mk(4, sign, r.roomID))
		eventually(t, "the newer move arrives", func() bool { return seen(4) })
		mu.Lock()
		n3 := 0
		for _, g := range got {
			if g == 3 {
				n3++
			}
		}
		mu.Unlock()
		if n3 != 1 {
			t.Fatalf("the same move was reported %d times", n3)
		}
		mu.Lock()
		defer mu.Unlock()
		if !slices.Equal(got, []uint32{3, 4}) {
			t.Fatalf("moves reported: %v, want 3 then 4", got)
		}
	})
}
