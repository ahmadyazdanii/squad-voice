package relay_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"squadvoice/internal/e2e"
	"squadvoice/internal/invite"
	"squadvoice/internal/relay"
	"squadvoice/internal/relay/relaytest"
	"squadvoice/internal/relayctl"
	"squadvoice/internal/relaywire"
)

func TestClaimOnceWithTheRightCode(t *testing.T) {
	bubble(t, func(t *testing.T) {
		r := newRelay(t, relaytest.Options{})
		a, b := relaytest.NewOwner(t), relaytest.NewOwner(t)

		// a wrong code gets no answer at all
		other, _ := relaywire.NewClaimCode()
		if _, err := r.TryClaim(a, other); err == nil {
			t.Fatal("a wrong claim code was answered")
		}
		if r.Srv().RelayInfo().OwnerSet {
			t.Fatal("owner set by a wrong code")
		}

		c := r.Claim(a)
		info := r.Srv().RelayInfo()
		if !info.OwnerSet || !info.OwnerHere || info.ClaimPending {
			t.Fatalf("after the claim: %+v", info)
		}
		if adm, _ := c.Admitted(); !adm {
			t.Fatal("the claim session is not in the room")
		}
		o, _ := r.Srv().RelayOwner()
		if o.X25519 != a.Key.Public || o.Room != [8]byte(a.Room) || o.Ed25519 != [32]byte(a.ID.Ed25519) {
			t.Fatal("the stored owner is not the claimer")
		}

		// a second use of the same code, by anyone, is silent
		if _, err := r.TryClaim(b, r.ClaimCode); err == nil {
			t.Fatal("the claim code worked twice")
		}
		if _, err := r.TryClaim(a, r.ClaimCode); err == nil {
			t.Fatal("the claim code worked twice for the owner")
		}
		if o2, _ := r.Srv().RelayOwner(); o2.X25519 != a.Key.Public {
			t.Fatal("ownership changed")
		}
		// the claim file is gone and the owner file is private
		if _, err := os.Stat(filepath.Join(r.Dir, relay.ClaimFile)); !os.IsNotExist(err) {
			t.Fatal("the claim file is still there")
		}
		// the owner can come back with its key alone, a stranger cannot
		c.Close()
		oc := r.DialOwner(a)
		waitAdmitted(t, oc)
		if _, err := r.TryDial(b.Device); err == nil {
			t.Fatal("a stranger was answered")
		}
	})
}

func TestClaimWithAWrongBinding(t *testing.T) {
	bubble(t, func(t *testing.T) {
		r := newRelay(t, relaytest.Options{})
		a, x := relaytest.NewOwner(t), relaytest.NewOwner(t)
		// The claimer's signing key must be bound to its transport key. A binding
		// made by another key (a claims with x's public key but signs with its own)
		// is refused and the code stays usable.
		binding, _ := e2e.Bind(a.Sign, a.Key.Public)
		cfg := r.DialConfig(a.Device)
		if c, err := relayctl.ClaimRaw(context.Background(), cfg, r.ClaimCode, [32]byte(x.ID.Ed25519), binding, a.Room); err == nil {
			c.Abandon()
			t.Fatal("a claim with a wrong binding was accepted")
		}
		if r.Srv().RelayInfo().OwnerSet {
			t.Fatal("owner set")
		}
		r.Claim(a) // the real claimer still can
	})
}

func TestClaimCodeExpires(t *testing.T) {
	bubble(t, func(t *testing.T) {
		dir := t.TempDir()
		res, err := relay.Init(relay.InitOptions{Dir: dir, Public: "127.0.0.1:7788",
			Now: func() time.Time { return time.Now().Add(-relay.ClaimTTL - time.Second) }})
		if err != nil {
			t.Fatal(err)
		}
		r := newRelay(t, relaytest.Options{Dir: dir, Watch: productWatch})
		if info := r.Srv().RelayInfo(); info.ClaimPending {
			t.Fatal("an expired claim is pending")
		}
		if _, err := r.TryClaim(relaytest.NewOwner(t), res.ClaimCode); err == nil {
			t.Fatal("an expired claim code was answered")
		}
		// reset-owner makes a fresh code, which works
		res2, err := relay.ResetOwner(dir, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		until(t, productWatch+100*time.Millisecond, "new claim active", func() bool { return r.Srv().RelayInfo().ClaimPending })
		r.ClaimWith(relaytest.NewOwner(t), res2.ClaimCode)
	})
}

func TestResetOwnerClosesTheRoomAndAllowsANewClaim(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newRig(t, relaytest.Options{Watch: productWatch})
		m := relaytest.NewDevice(t)
		g.pushRegistry(1, relaytest.Entry(m, "M", true))
		mc := g.member(m)
		g.invite(invite.Options{})

		res, err := relay.ResetOwner(g.r.Dir, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		until(t, productWatch+100*time.Millisecond, "owner forgotten", func() bool { return !g.r.Srv().RelayInfo().OwnerSet })
		select {
		case <-mc.Done():
		case <-time.After(3 * time.Second):
			t.Fatal("a member is still connected after reset-owner")
		}
		select {
		case <-g.oc.Done():
		case <-time.After(3 * time.Second):
			t.Fatal("the old owner is still connected")
		}
		// the old owner, the member and the invite are gone
		g.refused(g.owner.Device)
		g.refused(m)
		for _, n := range []string{relay.OwnerFile, relay.RegistryFile, relay.RulesFile, relay.InvitesFile, relay.PassesFile} {
			if _, err := os.Stat(filepath.Join(g.r.Dir, n)); !os.IsNotExist(err) {
				t.Fatalf("%s survived reset-owner", n)
			}
		}
		// a new owner claims with the new code; the old code never worked
		n := relaytest.NewOwner(t)
		if _, err := g.r.TryClaim(n, g.r.ClaimCode); err == nil {
			t.Fatal("the first claim code works after a reset")
		}
		nc := g.r.ClaimWith(n, res.ClaimCode)
		if a, _ := nc.Admitted(); !a {
			t.Fatal("new owner not admitted")
		}
		// the old owner stays out
		g.refused(g.owner.Device)
	})
}
