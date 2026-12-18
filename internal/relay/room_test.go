package relay_test

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"squadvoice/internal/e2e"
	"squadvoice/internal/invite"
	"squadvoice/internal/proto"
	"squadvoice/internal/relay/relaytest"
	"squadvoice/internal/relayctl"
	"squadvoice/internal/relaywire"
)

// ---------------------------------------------------------------- owner only

// Control messages that do not come from the owner's session are dropped: no
// effect, and no answer.
func TestOwnerControlFromAMemberIsDropped(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newRig(t, relaytest.Options{})
		m, victim := relaytest.NewDevice(t), relaytest.NewDevice(t)
		g.pushRegistry(1, relaytest.Entry(m, "M", true), relaytest.Entry(victim, "V", true))
		mc, vc := g.member(m), g.member(victim)
		inv := g.invite(invOpts())
		w := relaytest.NewDevice(t)
		wc, err := g.r.DialInvite(w, inv)
		if err != nil {
			t.Fatal(err)
		}
		waitID := g.waitWaiting(1)[0].ID

		mc.SetRaw(func(pl []byte) {})
		// count anything the relay's control layer answers: the Controller consumes
		// acks, so watch with a second controller sharing the connection
		mc.Controller().OnChange(func() {})
		forged := relayctl.New(mc.SendPayload)
		forged.RetryEvery, forged.Timeout = 40*time.Millisecond, 120*time.Millisecond
		ctx := context.Background()
		victimUID := vc.UserID()
		var secret [32]byte
		secret[5] = 1
		pass, _ := g.owner.Pass(t, w)
		attempts := []struct {
			name string
			f    func() error
		}{
			{"kick", func() error { return forged.Kick(ctx, victimUID) }},
			{"server mute", func() error { return forged.ServerMute(ctx, victimUID, true) }},
			{"stop share", func() error { return forged.StopShare(ctx, victimUID) }},
			{"stop music", func() error { return forged.StopMusic(ctx, victimUID) }},
			{"register", func() error { return forged.RegisterInvite(ctx, secret, time.Hour, 5) }},
			{"allow", func() error { return forged.Allow(ctx, waitID) }},
			{"allow once", func() error { return forged.AllowOnce(ctx, waitID, pass) }},
			{"deny", func() error { return forged.Deny(ctx, waitID) }},
			{"revoke", func() error { return forged.RevokeInvite(ctx, inv.ID) }},
			{"registry", func() error { return forged.PushRegistry(ctx, g.owner.Registry(t, 9, relaytest.Entry(m, "M", true))) }},
			{"rules", func() error {
				return forged.PushRules(ctx, g.owner.Rules(t, 9, e2e.PolicyNobody, e2e.PolicyNobody, 0, true))
			}},
			{"sync", func() error { return forged.Sync(ctx) }},
		}
		for _, a := range attempts {
			// the relay never answers: the Controller times out (virtual time)
			start := time.Now()
			if err := a.f(); err != relayctl.ErrNoAnswer {
				t.Errorf("%s: %v (want no answer)", a.name, err)
			}
			if d := time.Since(start); d != forged.Timeout {
				t.Errorf("%s: gave up after %v, want exactly the controller timeout %v", a.name, d, forged.Timeout)
			}
		}
		// a claim message from a session that is not a claim session
		mc.SendPayload(relaywire.AppendClaim(nil, relaywire.Claim{Seq: 1, Room: [8]byte{1}, Ed25519: [32]byte{1}}))
		synctest.Wait()

		info := g.r.Srv().RelayInfo()
		if info.Members != 3 || info.Waiting != 1 || info.Invites != 1 || info.RegistryVersion != 1 || info.RulesVersion != 0 {
			t.Fatalf("a member changed the relay: %+v", info)
		}
		select {
		case <-vc.Done():
			t.Fatal("the victim was disconnected by a member's message")
		default:
		}
		if o, _ := g.r.Srv().RelayOwner(); o.X25519 != g.owner.Key.Public {
			t.Fatal("owner changed")
		}
		// the waiting person is still waiting and the owner can still decide
		if err := g.oc.Controller().Deny(ctx, waitID); err != nil {
			t.Fatal(err)
		}
		_ = wc
	})
}

// The owner's messages work only on the owner's own, admitted session: another
// device that holds an invite or a registry entry is no owner.
func TestOwnerKeyIsWhatMakesTheOwner(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newRig(t, relaytest.Options{})
		ctx := context.Background()
		// a different device, same relay, even one in the registry
		d := relaytest.NewDevice(t)
		g.pushRegistry(1, relaytest.Entry(d, "D", true))
		dc := g.member(d)
		c := relayctl.New(dc.SendPayload)
		c.RetryEvery, c.Timeout = 50*time.Millisecond, 300*time.Millisecond
		if err := c.Sync(ctx); err != relayctl.ErrNoAnswer {
			t.Fatalf("sync from a member: %v", err)
		}
		// the owner is answered
		if err := g.oc.Controller().Sync(ctx); err != nil {
			t.Fatal(err)
		}
	})
}

// -------------------------------------------------------------------- invites

func TestInvitesNeedTheOwnerToBeConnected(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newRig(t, relaytest.Options{})
		inv := g.invite(invite.Options{Uses: 3})
		d := relaytest.NewDevice(t)

		g.ownerAway()
		if _, err := g.r.TryDialInvite(d, inv); err == nil {
			t.Fatal("an invite opened the waiting room while the owner was away")
		}
		g.ownerBack()
		c, err := g.r.DialInvite(d, inv)
		if err != nil {
			t.Fatalf("invite with the owner here: %v", err)
		}
		w := g.waitWaiting(1)
		if len(w) != 1 || w[0].UID != c.UserID() || w[0].Key != d.Key.Public {
			t.Fatalf("waiting list: %+v", w)
		}
		// nothing but the waiting status reaches a waiting person
		if code, _ := c.Status(); code == proto.StatusAdmitted {
			t.Fatal("admitted before the owner decided")
		}
		// the owner goes: the waiting person is sent away, and may not come back
		g.ownerAway()
		select {
		case <-c.Done():
		case <-time.After(3 * time.Second):
			t.Fatal("a waiting person is still waiting for an owner who left")
		}
		until(t, 3*time.Second, "waiting room empty", func() bool { return g.r.Srv().RelayInfo().Waiting == 0 })
	})
}

// An owner that goes quiet for a few seconds (a test machine under load pauses
// a program that long) is still the owner, and its invites are still answered:
// a relay that dropped it for the pause would ignore every invite until the owner
// is back, which a guest sees as a relay that does not answer. The harness gives
// its relay the product's silence timeout for this reason.
func TestQuietOwnerKeepsItsRoomAndItsInvites(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newRig(t, relaytest.Options{})
		g.ownerAway()
		cfg := g.r.DialConfig(g.owner.Device)
		cfg.PingEvery = time.Minute // the owner sends nothing of its own for a minute
		quiet, err := relayctl.Dial(context.Background(), cfg)
		if err != nil {
			t.Fatalf("dial owner: %v", err)
		}
		g.oc = quiet
		t.Cleanup(quiet.Abandon)
		until(t, time.Second, "owner here", func() bool { return g.r.Srv().RelayInfo().OwnerHere })
		// Quiet for just under the product's silence timeout (10 s): still the owner.
		time.Sleep(productSilence - time.Second)
		synctest.Wait()
		if !g.r.Srv().RelayInfo().OwnerHere {
			t.Fatalf("the relay dropped an owner that was quiet for %v", productSilence-time.Second)
		}
		guest := relaytest.NewDevice(t)
		c, err := g.r.DialInvite(guest, g.invite(invOpts()))
		if err != nil {
			t.Fatalf("invite dial: %v", err)
		}
		g.waitWaiting(1)
		c.Abandon()

		// The other side of the rule: the owner's last datagram was the invite; ten
		// seconds after it the relay gives it up.
		last := g.lastFrom(g.r.DeviceHost(g.owner.Device).IP())
		time.Sleep(last.Add(productSilence - time.Second).Sub(time.Now()))
		synctest.Wait()
		if !g.r.Srv().RelayInfo().OwnerHere {
			t.Fatal("the owner was dropped before the silence timeout")
		}
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if g.r.Srv().RelayInfo().OwnerHere {
			t.Fatalf("a silent owner is still here %v after its last datagram", time.Since(last))
		}
	})
}

func TestInviteUsesExpiryAndRevoke(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newRig(t, relaytest.Options{})
		ctx := context.Background()

		// one use: spent by an allow, so a second person is refused
		one := g.invite(invite.Options{Uses: 1})
		a, b := relaytest.NewDevice(t), relaytest.NewDevice(t)
		ac, err := g.r.DialInvite(a, one)
		if err != nil {
			t.Fatal(err)
		}
		w := g.waitWaiting(1)
		if err := g.oc.Controller().Allow(ctx, w[0].ID); err != nil {
			t.Fatal(err)
		}
		waitAdmitted(t, ac)
		if _, err := g.r.TryDialInvite(b, one); err == nil {
			t.Fatal("a used up invite was answered")
		}
		until(t, 3*time.Second, "invite gone from the list", func() bool {
			return len(g.oc.Controller().Snapshot().Invites) == 0 && g.oc.Controller().Snapshot().HaveInvites
		})

		// a deny spends the use as well
		two := g.invite(invite.Options{Uses: 1})
		dc, err := g.r.DialInvite(b, two)
		if err != nil {
			t.Fatal(err)
		}
		w = g.waitWaiting(1)
		if err := g.oc.Controller().Deny(ctx, w[0].ID); err != nil {
			t.Fatal(err)
		}
		select {
		case <-dc.Done():
		case <-time.After(3 * time.Second):
			t.Fatal("denied person not told")
		}
		if _, err := g.r.TryDialInvite(relaytest.NewDevice(t), two); err == nil {
			t.Fatal("a denied invite use was not spent")
		}

		// revoke: the invite stops working and a person waiting on it is sent away
		rev := g.invite(invite.Options{Uses: 5})
		rc, err := g.r.DialInvite(relaytest.NewDevice(t), rev)
		if err != nil {
			t.Fatal(err)
		}
		g.waitWaiting(1)
		if err := g.oc.Controller().RevokeInvite(ctx, rev.ID); err != nil {
			t.Fatal(err)
		}
		select {
		case <-rc.Done():
		case <-time.After(3 * time.Second):
			t.Fatal("a person waiting on a revoked invite stays")
		}
		if _, err := g.r.TryDialInvite(relaytest.NewDevice(t), rev); err == nil {
			t.Fatal("a revoked invite was answered")
		}
		if err := g.oc.Controller().RevokeInvite(ctx, rev.ID); err != relayctl.ErrNotFound {
			t.Fatalf("revoking again: %v", err)
		}

		// expiry: a one second invite
		short, err := relayctl.NewInvite(&g.r.Addr, g.owner.ID, g.owner.Room, invite.Options{Expiry: time.Second, Uses: 5})
		if err != nil {
			t.Fatal(err)
		}
		registered := time.Now()
		if err := g.oc.Controller().RegisterInvite(ctx, short.Secret, short.TTL, short.Uses); err != nil {
			t.Fatal(err)
		}
		time.Sleep(500 * time.Millisecond)
		sc, err := g.r.DialInvite(relaytest.NewDevice(t), short)
		if err != nil {
			t.Fatalf("an invite half way through its life was refused: %v", err)
		}
		sc.Abandon()
		time.Sleep(registered.Add(time.Second + 200*time.Millisecond).Sub(time.Now()))
		if _, err := g.r.TryDialInvite(relaytest.NewDevice(t), short); err == nil {
			t.Fatal("an expired invite was answered")
		}
	})
}

func TestInviteLimits(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newRig(t, relaytest.Options{})
		ctx := context.Background()
		var secrets [][32]byte
		for i := 0; i < 40; i++ {
			var s [32]byte
			s[0], s[1] = byte(i+1), 0x55
			err := g.oc.Controller().RegisterInvite(ctx, s, time.Hour, 1)
			if i < 32 && err != nil {
				t.Fatalf("invite %d: %v", i, err)
			}
			if i >= 32 && err != relayctl.ErrFull {
				t.Fatalf("invite %d over the limit: %v", i, err)
			}
			secrets = append(secrets, s)
		}
		// registering one again is harmless and keeps its uses
		if err := g.oc.Controller().RegisterInvite(ctx, secrets[0], time.Hour, 1); err != nil {
			t.Fatalf("again: %v", err)
		}
		// bad parameters are refused before they reach the relay
		var s [32]byte
		s[0] = 99
		for _, bad := range []struct {
			ttl  time.Duration
			uses int
		}{{0, 1}, {25 * time.Hour, 1}, {time.Hour, 0}, {time.Hour, 16}} {
			if err := g.oc.Controller().RegisterInvite(ctx, s, bad.ttl, bad.uses); err != relayctl.ErrRejected {
				t.Fatalf("%+v: %v", bad, err)
			}
		}
	})
}

// ------------------------------------------------------------------- registry

func TestRegistryRemembersMembersWhileTheOwnerIsAway(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newRig(t, relaytest.Options{})
		on, off, stranger := relaytest.NewDevice(t), relaytest.NewDevice(t), relaytest.NewDevice(t)
		g.pushRegistry(1, relaytest.Entry(on, "On", true), relaytest.Entry(off, "Off", false))

		// with the owner here both get in
		onc, offc := g.member(on), g.member(off)
		g.ownerAway()
		// the one that needs the owner is sent away at once, the other stays
		select {
		case <-offc.Done():
		case <-time.After(3 * time.Second):
			t.Fatal("a member who needs the owner stays while the owner is away")
		}
		// well past the relay's ticks, with the member's pings going on
		time.Sleep(productSilence + time.Second)
		if done(onc.Done()) {
			t.Fatal("a member who may join without the owner was sent away")
		}
		g.refused(off)
		g.refused(stranger)
		// the one that may join without the owner can come back
		onc.Close()
		g.member(on)
		// the owner comes back: the other member may join again
		g.ownerBack()
		g.member(off)
	})
}

func TestRegistryRemovalIsImmediateAndRollbackIsRefused(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newRig(t, relaytest.Options{})
		ctx := context.Background()
		a, b := relaytest.NewDevice(t), relaytest.NewDevice(t)
		g.pushRegistry(5, relaytest.Entry(a, "A", true), relaytest.Entry(b, "B", true))
		ac, bc := g.member(a), g.member(b)

		// version 4 and 5 are not newer than 5: refused, nothing changes
		for _, v := range []uint32{4, 5, 0} {
			if err := g.oc.Controller().PushRegistry(ctx, g.owner.Registry(t, v, relaytest.Entry(a, "A", true))); err != relayctl.ErrRejected {
				t.Fatalf("version %d: %v", v, err)
			}
		}
		if g.r.Srv().RelayInfo().RegistryVersion != 5 {
			t.Fatal("the registry version moved")
		}
		// a registry signed by someone else, for another room, or damaged
		other := relaytest.NewOwner(t)
		forged := &e2e.Registry{Room: g.owner.Room, Version: 9, Owner: g.owner.ID, Entries: []e2e.RegistryEntry{relaytest.Entry(a, "A", true)}}
		if _, err := forged.Sign(other.Sign); err == nil {
			t.Fatal("test setup: signing with the wrong key must fail")
		}
		otherSigned := other.Registry(t, 9, relaytest.Entry(a, "A", true)) // its own owner and room
		good := g.owner.Registry(t, 9, relaytest.Entry(a, "A", true))
		damaged := append([]byte(nil), good...)
		damaged[len(damaged)-3] ^= 1
		otherRoom := &relaytest.Owner{Device: g.owner.Device, Room: e2e.RoomID{9, 9, 9, 9, 9, 9, 9, 9}}
		for name, doc := range map[string][]byte{"other owner": otherSigned, "damaged": damaged, "other room": otherRoom.Registry(t, 9, relaytest.Entry(a, "A", true)),
			"truncated": good[:len(good)-1], "junk": []byte("junk")} {
			if err := g.oc.Controller().PushRegistry(ctx, doc); err != relayctl.ErrRejected {
				t.Fatalf("%s: %v", name, err)
			}
		}
		if g.r.Srv().RelayInfo().RegistryVersion != 5 {
			t.Fatal("the registry version moved")
		}

		// removing b: disconnected at once, refused afterwards, a stays
		g.pushRegistry(6, relaytest.Entry(a, "A", true))
		select {
		case <-bc.Done():
			if err := bc.Err(); err == nil {
				t.Fatal("no reason for the removal")
			}
		case <-time.After(2 * time.Second):
			t.Fatal("the removed member is still connected")
		}
		g.refused(b)
		select {
		case <-ac.Done():
			t.Fatal("a was disconnected")
		default:
		}
		// the same registry again is harmless, an older one is still refused
		if err := g.oc.Controller().PushRegistry(ctx, g.owner.Registry(t, 6, relaytest.Entry(a, "A", true))); err != nil {
			t.Fatalf("a retransmission was refused: %v", err)
		}
		if err := g.oc.Controller().PushRegistry(ctx, g.owner.Registry(t, 5, relaytest.Entry(a, "A", true), relaytest.Entry(b, "B", true))); err != relayctl.ErrRejected {
			t.Fatalf("rollback: %v", err)
		}
		g.refused(b)
	})
}

func TestLargeRegistryTravelsInChunks(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newRig(t, relaytest.Options{})
		var entries []e2e.RegistryEntry
		var devs []*relaytest.Device
		for i := 0; i < e2e.MaxRegistryEntries; i++ {
			d := relaytest.NewDevice(t)
			devs = append(devs, d)
			entries = append(entries, relaytest.Entry(d, "Aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", true))
		}
		doc := g.owner.Registry(t, 1, entries...)
		if len(doc) <= relaywire.MaxChunk {
			t.Fatalf("test needs a multi-datagram registry, got %d bytes", len(doc))
		}
		if err := g.oc.Controller().PushRegistry(context.Background(), doc); err != nil {
			t.Fatal(err)
		}
		g.ownerAway()
		g.member(devs[63])
		if got := g.r.Srv().RelayInfo().RegistryVersion; got != 1 {
			t.Fatalf("version %d", got)
		}
	})
}

// ----------------------------------------------------------------- guest pass

// productWindow is the forwarder's default reconnect window for a guest: after
// its session ended without a leave, a guest can come back without a new invite
// for this long.
const productWindow = 2 * time.Minute

func TestGuestStaysWhileTheOwnerLeavesAndEndsWhenTheGuestLeaves(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newRig(t, relaytest.Options{})
		guest := relaytest.NewDevice(t)
		gc, _ := g.joinOnce(guest)

		g.ownerAway()
		time.Sleep(3 * productSilence) // far longer than the silence timeout: the guest's pings keep it
		if done(gc.Done()) {
			t.Fatal("the guest was removed when the owner left")
		}
		// a network drop: coming back within the window works
		gc.Abandon()
		gc2, err := g.r.DialMember(guest)
		if err != nil {
			t.Fatalf("guest could not come back after a network drop: %v", err)
		}
		waitAdmitted(t, gc2)
		// a leave ends the pass for good
		gc2.Close()
		until(t, 3*time.Second, "guest gone", func() bool { return g.r.Srv().RelayInfo().Members == 0 })
		g.refused(guest)
		if g.r.Srv().RelayInfo().Passes != 0 {
			t.Fatal("pass still active")
		}
	})
}

// A guest whose session just stopped (no leave) may come back for the silence
// timeout plus the reconnect window, counted from its last datagram, and not after.
func TestGuestNotBackWithinTheWindowIsRefused(t *testing.T) {
	for _, c := range []struct {
		name  string
		after time.Duration // after the guest's last datagram
		back  bool
	}{
		{"just inside the window", productSilence + productWindow - 3*time.Second, true},
		{"just outside the window", productSilence + productWindow + 3*time.Second, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			bubble(t, func(t *testing.T) {
				g := newRig(t, relaytest.Options{})
				guest := relaytest.NewDevice(t)
				gc, _ := g.joinOnce(guest)
				g.ownerAway()
				gc.Abandon()
				last := g.lastFrom(g.r.DeviceHost(guest).IP())
				time.Sleep(last.Add(c.after).Sub(time.Now()))
				if c.back {
					waitAdmitted(t, mustMember(t, g, guest))
				} else {
					g.refused(guest)
				}
			})
		})
	}
}

func TestEndedPassCannotBeUsedAgainAndSurvivesARestart(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newRig(t, relaytest.Options{})
		guest := relaytest.NewDevice(t)
		inv := g.invite(invOpts())
		gc, err := g.r.DialInvite(guest, inv)
		if err != nil {
			t.Fatal(err)
		}
		w := g.waitWaiting(1)
		pass, _ := g.owner.Pass(t, guest)
		if err := g.oc.Controller().AllowOnce(context.Background(), w[0].ID, pass); err != nil {
			t.Fatal(err)
		}
		waitAdmitted(t, gc)
		gc.Close() // the guest leaves: the pass ends
		until(t, 3*time.Second, "pass ended", func() bool { return g.r.Srv().RelayInfo().Passes == 0 })

		reuse := func() error {
			inv2 := g.invite(invOpts())
			c, err := g.r.DialInvite(guest, inv2)
			if err != nil {
				return err
			}
			defer c.Abandon()
			w := g.waitWaiting(1)
			err = g.oc.Controller().AllowOnce(context.Background(), w[0].ID, pass)
			g.oc.Controller().Deny(context.Background(), w[0].ID)
			return err
		}
		if err := reuse(); err != relayctl.ErrRejected {
			t.Fatalf("an ended pass was accepted again: %v", err)
		}

		// restart the relay: the ended pass is still ended
		g.oc.Abandon()
		g.r.Restart()
		g.oc = g.r.DialOwner(g.owner)
		waitAdmitted(t, g.oc)
		if err := reuse(); err != relayctl.ErrRejected {
			t.Fatalf("an ended pass was accepted after a restart: %v", err)
		}
		g.refused(guest)
		// and a new pass for the same person is fine
		g.joinOnce(guest)
	})
}

func TestPassForAnotherPersonIsRefused(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newRig(t, relaytest.Options{})
		ctx := context.Background()
		a, b := relaytest.NewDevice(t), relaytest.NewDevice(t)
		inv := g.invite(invOpts())
		ac, err := g.r.DialInvite(a, inv)
		if err != nil {
			t.Fatal(err)
		}
		defer ac.Abandon()
		w := g.waitWaiting(1)
		passForB, _ := g.owner.Pass(t, b)
		if err := g.oc.Controller().AllowOnce(ctx, w[0].ID, passForB); err != relayctl.ErrRejected {
			t.Fatalf("a pass for another key: %v", err)
		}
		// a pass signed by somebody else, or for another room
		x := relaytest.NewOwner(t)
		passX, _ := x.Pass(t, a)
		if err := g.oc.Controller().AllowOnce(ctx, w[0].ID, passX); err != relayctl.ErrRejected {
			t.Fatalf("a pass signed by another key: %v", err)
		}
		room := &relaytest.Owner{Device: g.owner.Device, Room: e2e.RoomID{7, 7, 7, 7, 7, 7, 7, 7}}
		passRoom, _ := room.Pass(t, a)
		if err := g.oc.Controller().AllowOnce(ctx, w[0].ID, passRoom); err != relayctl.ErrRejected {
			t.Fatalf("a pass for another room: %v", err)
		}
		if g.r.Srv().RelayInfo().Waiting != 1 {
			t.Fatal("the waiting person was admitted")
		}
		good, _ := g.owner.Pass(t, a)
		if err := g.oc.Controller().AllowOnce(ctx, w[0].ID, good); err != nil {
			t.Fatal(err)
		}
	})
}

// ---------------------------------------------------------------------- rules

// The relay enforces the rules without the owner, exactly as the local
// forwarder does.
func TestRulesAreEnforcedWhileTheOwnerIsAway(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newRig(t, relaytest.Options{})
		a, b := relaytest.NewDevice(t), relaytest.NewDevice(t)
		g.pushRegistry(1, relaytest.Entry(a, "A", true), relaytest.Entry(b, "B", true))
		g.pushRules(1, e2e.PolicyOwnerOnly, e2e.PolicyNobody, 3000, false)
		ac := g.member(a)
		g.ownerAway()

		srv := g.r.Srv()
		if srv.SharePolicy() != 1 || srv.MusicPolicy() != 2 || srv.ShareUploadLimit() != 3000 || srv.Locked() {
			t.Fatalf("rules not applied: share %v music %v limit %d", srv.SharePolicy(), srv.MusicPolicy(), srv.ShareUploadLimit())
		}
		var caps atomic.Value
		ac.SetRaw(func(pl []byte) {
			if pl[0] == proto.MsgCaps {
				if c, err := proto.ParseCaps(pl); err == nil {
					caps.Store(c)
				}
			}
		})
		// share is for the owner only, and the owner is away: nobody shares
		ac.SendPayload(proto.AppendShareState(nil, proto.ShareState{Flags: proto.ShareActive, Stream: 1, Width: 1280, Height: 720, FPS: 30}))
		// nobody plays music
		ac.SendPayload(proto.AppendMusicStateWire(nil, proto.MusicStateWire{Flags: proto.MusicActive, Epoch: 1, KeyEpoch: 1, Sealed: make([]byte, proto.SealedOverhead+3)}))
		time.Sleep(2 * time.Second) // past the relay's status interval: the member has been told its caps
		for _, u := range srv.Users() {
			if u.Sharing {
				t.Fatal("someone shares although only the owner may and the owner is away")
			}
		}
		if srv.MusicStatus().Active {
			t.Fatal("music plays although nobody may")
		}
		c, ok := caps.Load().(proto.Caps)
		if !ok {
			t.Fatal("the relay told the member nothing about what it may do")
		}
		if c.Bits&proto.CapMayShare != 0 {
			t.Fatal("the relay told a member it may share")
		}

		// the owner opens the share policy and locks the room: members share, new people cannot join
		g.ownerBack()
		g.pushRules(2, e2e.PolicyEveryone, e2e.PolicyNobody, 0, true)
		if srv.SharePolicy() != 0 || !srv.Locked() {
			t.Fatal("new rules not applied")
		}
		ac.SendPayload(proto.AppendShareState(nil, proto.ShareState{Flags: proto.ShareActive, Stream: 1, Width: 1280, Height: 720, FPS: 30}))
		until(t, 3*time.Second, "a member shares", func() bool {
			for _, u := range srv.Users() {
				if u.Sharing {
					return true
				}
			}
			return false
		})
		// locked: an invite does not get anyone in, a remembered member still can
		inv := g.invite(invOpts())
		lc, err := g.r.DialInvite(relaytest.NewDevice(t), inv)
		if err == nil {
			until(t, 3*time.Second, "locked status", func() bool { c, _ := lc.Status(); return c == proto.StatusLocked })
		}
		g.member(b)
		// the upload limit follows the rules
		g.pushRules(3, e2e.PolicyEveryone, e2e.PolicyEveryone, 1500, false)
		if srv.ShareUploadLimit() != 1500 || srv.Locked() || srv.MusicPolicy() != 0 {
			t.Fatal("rules 3 not applied")
		}
		// rules never go back and are verified
		if err := g.oc.Controller().PushRules(context.Background(), g.owner.Rules(t, 2, e2e.PolicyNobody, e2e.PolicyNobody, 0, true)); err != relayctl.ErrRejected {
			t.Fatalf("rules rollback: %v", err)
		}
		other := relaytest.NewOwner(t)
		if err := g.oc.Controller().PushRules(context.Background(), other.Rules(t, 9, e2e.PolicyNobody, e2e.PolicyNobody, 0, true)); err != relayctl.ErrRejected {
			t.Fatalf("rules of another owner: %v", err)
		}
		if srv.SharePolicy() != 0 {
			t.Fatal("refused rules were applied")
		}
	})
}

// Kick, server mute, stop share and stop music work from the owner.
func TestOwnerModeration(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newRig(t, relaytest.Options{})
		ctx := context.Background()
		a, b := relaytest.NewDevice(t), relaytest.NewDevice(t)
		g.pushRegistry(1, relaytest.Entry(a, "A", true), relaytest.Entry(b, "B", true))
		ac, bc := g.member(a), g.member(b)
		srv := g.r.Srv()

		// server mute shows in the member list the owner gets
		if err := g.oc.Controller().ServerMute(ctx, ac.UserID(), true); err != nil {
			t.Fatal(err)
		}
		until(t, 3*time.Second, "mute reported", func() bool {
			for _, m := range g.oc.Controller().Snapshot().Members {
				if m.UID == ac.UserID() && m.Flags&relaywire.MemberServerMute != 0 {
					return true
				}
			}
			return false
		})
		if err := g.oc.Controller().ServerMute(ctx, ac.UserID(), false); err != nil {
			t.Fatal(err)
		}
		// stop share and music of a sharer
		bc.SendPayload(proto.AppendShareState(nil, proto.ShareState{Flags: proto.ShareActive, Stream: 1, Width: 640, Height: 360, FPS: 15}))
		until(t, 3*time.Second, "sharing", func() bool {
			for _, u := range srv.Users() {
				if u.Sharing {
					return true
				}
			}
			return false
		})
		if err := g.oc.Controller().StopShare(ctx, bc.UserID()); err != nil {
			t.Fatal(err)
		}
		until(t, 3*time.Second, "share stopped", func() bool {
			for _, u := range srv.Users() {
				if u.Sharing {
					return false
				}
			}
			return true
		})
		if err := g.oc.Controller().StopMusic(ctx, bc.UserID()); err != nil {
			t.Fatal(err)
		}
		// unknown users and the owner itself
		if err := g.oc.Controller().Kick(ctx, 200); err != relayctl.ErrNotFound {
			t.Fatalf("kick unknown: %v", err)
		}
		if err := g.oc.Controller().Kick(ctx, g.oc.UserID()); err != relayctl.ErrRejected {
			t.Fatalf("kick the owner: %v", err)
		}
		if err := g.oc.Controller().ServerMute(ctx, g.oc.UserID(), true); err != relayctl.ErrRejected {
			t.Fatalf("mute the owner: %v", err)
		}
		// kick: gone, and banned even though still in the registry
		if err := g.oc.Controller().Kick(ctx, bc.UserID()); err != nil {
			t.Fatal(err)
		}
		select {
		case <-bc.Done():
		case <-time.After(2 * time.Second):
			t.Fatal("kicked member still connected")
		}
		g.refused(b)
	})
}

// ---------------------------------------------------------------------- limits

func TestMaxMembersKeepsAPlaceForTheOwner(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newRig(t, relaytest.Options{MaxMembers: 3})
		devs := []*relaytest.Device{relaytest.NewDevice(t), relaytest.NewDevice(t), relaytest.NewDevice(t)}
		g.pushRegistry(1, relaytest.Entry(devs[0], "A", true), relaytest.Entry(devs[1], "B", true), relaytest.Entry(devs[2], "C", true))
		g.ownerAway()
		g.member(devs[0])
		g.member(devs[1])
		// the third place is the owner's
		c, err := g.r.TryDial(devs[2])
		if err == nil {
			until(t, 3*time.Second, "full status", func() bool { s, _ := c.Status(); return s == proto.StatusFull })
		}
		g.ownerBack()
		if info := g.r.Srv().RelayInfo(); info.Members != 3 || info.MaxMembers != 3 {
			t.Fatalf("%+v", info)
		}
	})
}

func TestWaitingPersonsPairwiseTrafficIsBounded(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newRig(t, relaytest.Options{})
		var got atomic.Int32
		g.oc.SetRaw(func(pl []byte) {
			if pl[0] == proto.MsgPairS2C {
				got.Add(1)
			}
		})
		d := relaytest.NewDevice(t)
		inv := g.invite(invOpts())
		c, err := g.r.DialInvite(d, inv)
		if err != nil {
			t.Fatal(err)
		}
		g.waitWaiting(1)
		owner := g.oc.UserID()
		for i := 0; i < 1500; i++ {
			c.SendPayload(proto.AppendPairC2S(nil, owner, make([]byte, 200)))
			if i%20 == 0 {
				time.Sleep(10 * time.Millisecond) // 1500 datagrams in 750 ms of virtual time
			}
		}
		synctest.Wait()
		if n := got.Load(); n == 0 || n > 256 {
			t.Fatalf("the owner received %d pairwise datagrams from a waiting person (limit 256)", n)
		}
	})
}

func TestGracefulStopTellsEveryone(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newRig(t, relaytest.Options{})
		m := relaytest.NewDevice(t)
		g.pushRegistry(1, relaytest.Entry(m, "M", true))
		mc := g.member(m)
		g.r.Stop()
		for _, c := range []*relayctl.Conn{mc, g.oc} {
			select {
			case <-c.Done():
				if c.Err() != relayctl.ErrEnded {
					t.Fatalf("ended with %v, want a goodbye from the relay", c.Err())
				}
			case <-time.After(2 * time.Second):
				t.Fatal("a session got no goodbye")
			}
		}
	})
}

// Random owner control traffic neither crashes the relay nor changes anything.
func TestOwnerControlTorture(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newRig(t, relaytest.Options{})
		m := relaytest.NewDevice(t)
		g.pushRegistry(1, relaytest.Entry(m, "M", true))
		g.pushRules(1, e2e.PolicyEveryone, e2e.PolicyEveryone, 0, false)
		mc := g.member(m)
		rng := newRand(5)
		for i := 0; i < 3000; i++ {
			b := make([]byte, 1+rng.Intn(120))
			rng.Read(b)
			b[0] = 0x20 + byte(rng.Intn(0x10))
			if i%3 == 0 && len(b) > 3 {
				b[1], b[2] = byte(i>>8), byte(i) // vary the sequence numbers
			}
			g.oc.SendPayload(b)
			if i%100 == 0 {
				time.Sleep(10 * time.Millisecond)
			}
		}
		synctest.Wait()
		info := g.r.Srv().RelayInfo()
		if !info.OwnerHere || info.RegistryVersion != 1 || info.RulesVersion != 1 || info.Members != 2 {
			t.Fatalf("state after the torture: %+v", info)
		}
		select {
		case <-mc.Done():
			t.Fatal("member disconnected")
		default:
		}
		if err := g.oc.Controller().Sync(context.Background()); err != nil {
			t.Fatalf("the relay stopped answering the owner: %v", err)
		}
	})
}

// A retransmitted control message (same sequence number) is answered again with
// the same result and not done twice.
func TestRetransmittedControlMessageIsNotRepeated(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newRig(t, relaytest.Options{})
		acks := make(chan relaywire.Ack, 16)
		g.oc.Controller().Observe(func(pl []byte) {
			if a, err := relaywire.ParseAck(pl); err == nil {
				acks <- a
			}
		})
		inv := g.invite(invOpts())
		d := relaytest.NewDevice(t)
		c, err := g.r.DialInvite(d, inv)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Abandon()
		w := g.waitWaiting(1)
		for len(acks) > 0 {
			<-acks
		}
		msg := relaywire.AppendDecide(nil, relaywire.Decide{Seq: 4242, WaitID: w[0].ID, Decision: relaywire.DecideRemember})
		for i := 0; i < 3; i++ {
			if err := g.oc.SendPayload(msg); err != nil {
				t.Fatal(err)
			}
		}
		for i := 0; i < 3; i++ {
			select {
			case a := <-acks:
				if a.Seq != 4242 || a.Code != relaywire.AckOK {
					t.Fatalf("answer %d: %+v (a repeat must give the first result)", i, a)
				}
			case <-time.After(3 * time.Second):
				t.Fatalf("answer %d missing", i)
			}
		}
		// a new sequence number for the same person is a new request: nobody waits any more
		g.oc.SendPayload(relaywire.AppendDecide(nil, relaywire.Decide{Seq: 4243, WaitID: w[0].ID, Decision: relaywire.DecideRemember}))
		select {
		case a := <-acks:
			if a.Seq != 4243 || a.Code != relaywire.AckNotFound {
				t.Fatalf("%+v", a)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("no answer")
		}
		// a malformed message from the owner is answered as refused (it has a sequence number) and changes nothing
		g.oc.SendPayload([]byte{relaywire.MsgKick, 0x12, 0x34, 0})
		select {
		case a := <-acks:
			if a.Seq != 0x1234 || a.Code != relaywire.AckRejected {
				t.Fatalf("%+v", a)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("no answer to a malformed message")
		}
	})
}

// The session that claimed the relay goes on as the owner's. The claim message
// has a small limit of its own; it must not shrink the owner's: right after a
// claim the app sends its documents and invites at once.
func TestOwnerMessagesRightAfterTheClaimAreAllAnswered(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newRig(t, relaytest.Options{})
		const n = 40
		acks := make(chan relaywire.Ack, 4*n)
		g.oc.Controller().Observe(func(pl []byte) {
			if a, err := relaywire.ParseAck(pl); err == nil {
				acks <- a
			}
		})
		for i := 0; i < n; i++ {
			if err := g.oc.SendPayload(relaywire.AppendSync(nil, relaywire.Sync{Seq: uint16(5000 + i)})); err != nil {
				t.Fatal(err)
			}
		}
		got := map[uint16]bool{}
		for dl := time.After(5 * time.Second); len(got) < n; {
			select {
			case a := <-acks:
				if a.Seq >= 5000 && a.Seq < 5000+n {
					got[a.Seq] = true
				}
			case <-dl:
				t.Fatalf("only %d of %d owner messages were answered", len(got), n)
			}
		}
	})
}

func TestOwnerReconnectReplacesItsSession(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newRig(t, relaytest.Options{})
		m := relaytest.NewDevice(t)
		g.pushRegistry(1, relaytest.Entry(m, "M", true))
		mc := g.member(m)
		oc2 := g.r.DialOwner(g.owner)
		waitAdmitted(t, oc2)
		old := g.oc.Controller()
		old.RetryEvery, old.Timeout = 50*time.Millisecond, 300*time.Millisecond
		if err := old.Sync(context.Background()); err != relayctl.ErrNoAnswer {
			t.Fatalf("the replaced owner session is still answered: %v", err)
		}
		if err := oc2.Controller().Sync(context.Background()); err != nil {
			t.Fatal(err)
		}
		if !g.r.Srv().RelayInfo().OwnerHere {
			t.Fatal("owner not here")
		}
		select {
		case <-mc.Done():
			t.Fatal("a member left when the owner reconnected")
		default:
		}
	})
}

// A person allowed with "Allow and remember" is admitted for the run only until
// the registry holds them; from then on the registry alone decides, so their
// switch "can join without the owner" counts when the owner leaves, whether the
// registry reached the relay before or after the decision.
func TestRememberedMemberIsAdmittedByTheRegistryAlone(t *testing.T) {
	bubble(t, func(t *testing.T) {
		for _, registryFirst := range []bool{true, false} {
			g := newRig(t, relaytest.Options{})
			d := relaytest.NewDevice(t)
			inv := g.invite(invOpts())
			c, err := g.r.DialInvite(d, inv)
			if err != nil {
				t.Fatal(err)
			}
			w := g.waitWaiting(1)
			if registryFirst {
				g.pushRegistry(1, relaytest.Entry(d, "Needs", false))
			}
			if err := g.oc.Controller().Allow(g.ctx, w[0].ID); err != nil {
				t.Fatal(err)
			}
			if !registryFirst {
				g.pushRegistry(1, relaytest.Entry(d, "Needs", false))
			}
			waitAdmitted(t, c)
			g.ownerAway()
			select {
			case <-c.Done():
			case <-time.After(3 * time.Second):
				t.Fatalf("registryFirst=%v: a remembered member who needs the owner stays while the owner is away", registryFirst)
			}
			g.refused(d)
		}
	})
}

// A registry that lists a guest pass as ended ends it on the relay: the guest
// that holds it is sent away at once and is refused afterwards, also after the
// relay restarts; a new pass for the same person works.
func TestRegistryEndsListedGuestPasses(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newRig(t, relaytest.Options{})
		guest := relaytest.NewDevice(t)
		gc, passID := g.joinOnce(guest)
		if g.r.Srv().RelayInfo().Passes != 1 {
			t.Fatal("no pass")
		}
		if err := g.oc.Controller().PushRegistry(g.ctx, g.owner.RegistryEnded(t, 1, []e2e.PassID{passID})); err != nil {
			t.Fatal(err)
		}
		select {
		case <-gc.Done():
		case <-time.After(3 * time.Second):
			t.Fatal("the guest of an ended pass stays")
		}
		if g.r.Srv().RelayInfo().Passes != 0 {
			t.Fatal("the pass is still active")
		}
		g.refused(guest)
		g.ownerAway()
		g.refused(guest)
		g.r.Restart()
		g.ownerBack()
		g.refused(guest)
		// allowed again with a new pass: fine
		gc2, id2 := g.joinOnce(guest)
		if id2 == passID {
			t.Fatal("same pass")
		}
		select {
		case <-gc2.Done():
			t.Fatal("the new pass was refused")
		case <-time.After(300 * time.Millisecond):
		}
	})
}

// A registry's MinPass ends every guest pass with a lower issue number, with no
// ID listed: the guest that holds one is sent away at once, a pass below it is
// refused when the owner decides on it, and this holds after the relay restarts
// (the ended IDs of long ago are not what keeps the pass dead).
func TestRegistryMinPassEndsEveryLowerPass(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newRig(t, relaytest.Options{})
		old, fresh := relaytest.NewDevice(t), relaytest.NewDevice(t)
		oldConn, _ := g.joinOnce(old)
		oldPass, _, oldIssue := g.owner.PassNumbered(t, old) // a second pass of the same person, issue number above the first
		freshConn, _ := g.joinOnce(fresh)
		if g.r.Srv().RelayInfo().Passes != 2 {
			t.Fatalf("passes: %d", g.r.Srv().RelayInfo().Passes)
		}
		// the owner's minimum is the number of the fresh guest's pass: the old guest's is lower
		freshIssue := oldIssue + 1
		if err := g.oc.Controller().PushRegistry(g.ctx, g.owner.RegistryWith(t, 1, freshIssue, nil)); err != nil {
			t.Fatal(err)
		}
		select {
		case <-oldConn.Done():
		case <-time.After(3 * time.Second):
			t.Fatal("the guest of a pass below the minimum stays")
		}
		select {
		case <-freshConn.Done():
			t.Fatal("the guest of a pass at the minimum was sent away")
		case <-time.After(300 * time.Millisecond):
		}
		if g.r.Srv().RelayInfo().Passes != 1 {
			t.Fatalf("passes after the minimum rose: %d", g.r.Srv().RelayInfo().Passes)
		}
		reuse := func() error {
			c, err := g.r.DialInvite(old, g.invite(invOpts()))
			if err != nil {
				return err
			}
			defer c.Abandon()
			w := g.waitWaiting(1)
			err = g.oc.Controller().AllowOnce(g.ctx, w[0].ID, oldPass)
			g.oc.Controller().Deny(g.ctx, w[0].ID)
			return err
		}
		if err := reuse(); err != relayctl.ErrRejected {
			t.Fatalf("a pass below the minimum was accepted: %v", err)
		}
		g.oc.Abandon()
		g.r.Restart()
		g.oc = g.r.DialOwner(g.owner)
		waitAdmitted(t, g.oc)
		if err := reuse(); err != relayctl.ErrRejected {
			t.Fatalf("a pass below the minimum was accepted after a restart: %v", err)
		}
		g.refused(old)
	})
}

// Chunks of documents that are never finished must not keep the transfer slots
// of the relay: the next document of a kind replaces what is left of an earlier
// one, so the owner can always push.
func TestUnfinishedTransfersDoNotBlockLaterOnes(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newRig(t, relaytest.Options{})
		for i := 0; i < 6; i++ {
			kind := byte(relaywire.DocRegistry)
			if i%2 == 1 {
				kind = relaywire.DocRules
			}
			// the first of three chunks, and nothing after it
			err := g.oc.SendPayload(relaywire.AppendPushDoc(nil, relaywire.PushDoc{
				Seq: uint16(50000 + i), Kind: kind, Xfer: byte(200 + i), Index: 0, Count: 3, Chunk: []byte{1, 2, 3}}))
			if err != nil {
				t.Fatal(err)
			}
		}
		synctest.Wait()
		g.pushRegistry(1)
		g.pushRules(1, 0, 0, 0, false)
	})
}
