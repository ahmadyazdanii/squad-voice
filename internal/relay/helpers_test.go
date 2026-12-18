package relay_test

import (
	"context"
	"io"
	"log/slog"
	"math/rand"
	"net/netip"
	"testing"
	"time"

	"squadvoice/internal/e2e"
	"squadvoice/internal/invite"
	"squadvoice/internal/relay/relaytest"
	"squadvoice/internal/relayctl"
	"squadvoice/internal/relaywire"
)

type rig struct {
	t     *testing.T
	r     *relaytest.Relay
	owner *relaytest.Owner
	oc    *relayctl.Conn // the owner's session (nil while away)
	ctx   context.Context
}

// newRig starts a relay and claims it.
func newRig(t *testing.T, o relaytest.Options) *rig {
	t.Helper()
	r := relaytest.New(t, o)
	owner := relaytest.NewOwner(t)
	g := &rig{t: t, r: r, owner: owner, ctx: context.Background()}
	g.oc = r.Claim(owner)
	return g
}

// ownerAway disconnects the owner with a goodbye.
func (g *rig) ownerAway() {
	g.t.Helper()
	g.oc.Close()
	g.oc = nil
	// Longer than the relay's silence timeout: a goodbye that does not arrive
	// leaves the owner until the relay gives up on it.
	relaytest.Eventually(g.t, 12*time.Second, "owner away", func() bool { return !g.r.Srv().RelayInfo().OwnerHere })
}

// ownerBack reconnects the owner.
func (g *rig) ownerBack() {
	g.t.Helper()
	g.oc = g.r.DialOwner(g.owner)
	relaytest.Eventually(g.t, 5*time.Second, "owner here", func() bool { return g.r.Srv().RelayInfo().OwnerHere })
}

func (g *rig) pushRegistry(version uint32, entries ...e2e.RegistryEntry) {
	g.t.Helper()
	if err := g.oc.Controller().PushRegistry(g.ctx, g.owner.Registry(g.t, version, entries...)); err != nil {
		g.t.Fatalf("push registry %d: %v", version, err)
	}
}

func (g *rig) pushRules(version uint32, share, music e2e.Policy, limit uint32, locked bool) {
	g.t.Helper()
	if err := g.oc.Controller().PushRules(g.ctx, g.owner.Rules(g.t, version, share, music, limit, locked)); err != nil {
		g.t.Fatalf("push rules %d: %v", version, err)
	}
}

// member connects a registry member and waits until it is in the room.
func (g *rig) member(d *relaytest.Device) *relayctl.Conn {
	g.t.Helper()
	c, err := g.r.DialMember(d)
	if err != nil {
		g.t.Fatalf("member refused: %v", err)
	}
	waitAdmitted(g.t, c)
	return c
}

func waitAdmitted(t *testing.T, c *relayctl.Conn) {
	t.Helper()
	relaytest.Eventually(t, 5*time.Second, "admitted", func() bool { a, _ := c.Admitted(); return a })
}

// refused asserts that the relay does not answer a device in member mode.
func (g *rig) refused(d *relaytest.Device) {
	g.t.Helper()
	if c, err := g.r.TryDial(d); err == nil {
		c.Abandon()
		g.t.Fatal("the relay answered a device it must refuse")
	}
}

// invite makes and registers an invite.
func (g *rig) invite(opts invite.Options) *relayctl.Invite {
	g.t.Helper()
	a := g.r.Addr
	inv, err := g.oc.Controller().CreateInvite(g.ctx, &a, g.owner.ID, g.owner.Room, opts)
	if err != nil {
		g.t.Fatalf("create invite: %v", err)
	}
	return inv
}

// waitWaiting waits until the owner has been told about n waiting people.
func (g *rig) waitWaiting(n int) []relaywire.WaitingEntry {
	g.t.Helper()
	var w []relaywire.WaitingEntry
	relaytest.Eventually(g.t, 5*time.Second, "waiting list", func() bool {
		s := g.oc.Controller().Snapshot()
		w = s.Waiting
		return s.HaveWaiting && len(w) == n
	})
	return w
}

// joinOnce brings a guest in with an invite and allows it once.
func (g *rig) joinOnce(d *relaytest.Device) (*relayctl.Conn, e2e.PassID) {
	g.t.Helper()
	inv := g.invite(invite.Options{})
	c, err := g.r.DialInvite(d, inv)
	if err != nil {
		g.t.Fatalf("invite dial: %v", err)
	}
	w := g.waitWaiting(1)
	pass, id := g.owner.Pass(g.t, d)
	if err := g.oc.Controller().AllowOnce(g.ctx, w[0].ID, pass); err != nil {
		g.t.Fatalf("allow once: %v", err)
	}
	waitAdmitted(g.t, c)
	return c, id
}

// joinRemember brings a person in with an invite and remembers them.
func (g *rig) joinRemember(d *relaytest.Device, version uint32, others ...e2e.RegistryEntry) *relayctl.Conn {
	g.t.Helper()
	inv := g.invite(invite.Options{})
	c, err := g.r.DialInvite(d, inv)
	if err != nil {
		g.t.Fatalf("invite dial: %v", err)
	}
	w := g.waitWaiting(1)
	if err := g.oc.Controller().Allow(g.ctx, w[0].ID); err != nil {
		g.t.Fatalf("allow: %v", err)
	}
	g.pushRegistry(version, append(others, relaytest.Entry(d, "Member", true))...)
	waitAdmitted(g.t, c)
	return c
}

func invOpts() invite.Options { return invite.Options{} }

func newRand(seed int64) *rand.Rand { return rand.New(rand.NewSource(seed)) }

type netipAddr = netip.Addr

func mustAddr(s string) netip.Addr { return netip.MustParseAddr(s) }

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func slogTo(w io.Writer) *slog.Logger { return slog.New(slog.NewTextHandler(w, nil)) }
