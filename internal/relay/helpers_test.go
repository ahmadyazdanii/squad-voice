package relay_test

import (
	"context"
	"io"
	"log/slog"
	"math/rand"
	"net/netip"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"squadvoice/internal/e2e"
	"squadvoice/internal/invite"
	"squadvoice/internal/memnet"
	"squadvoice/internal/relay/relaytest"
	"squadvoice/internal/relayctl"
	"squadvoice/internal/relaywire"
)

// bubble runs f in a synctest bubble: time is virtual, and every goroutine f starts
// belongs to it. Every test that talks to a relay runs in one (docs/13-testing.md).
func bubble(t *testing.T, f func(t *testing.T)) {
	t.Helper()
	synctest.Test(t, f)
}

// until lets virtual time pass, in steps of 10 ms, until cond holds, and returns
// how much of it passed. It fails the test when max has passed first. Before each
// look every goroutine of the bubble has settled (synctest.Wait), so cond sees
// the state after everything that can happen at that moment has happened.
func until(t testing.TB, max time.Duration, what string, cond func() bool) time.Duration {
	t.Helper()
	start := time.Now()
	for {
		synctest.Wait()
		if cond() {
			return time.Since(start)
		}
		if time.Since(start) >= max {
			t.Fatalf("%s: not after %v of virtual time", what, max)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// done reports whether c is closed, after everything that can happen now has.
func done(c <-chan struct{}) bool {
	synctest.Wait()
	select {
	case <-c:
		return true
	default:
		return false
	}
}

// wire records every datagram of an in-memory network, with the virtual time it
// was sent at, so that a test can count them exactly.
type wire struct {
	mu  sync.Mutex
	all []memnet.Datagram
}

func capture(nw *memnet.Network) *wire {
	w := &wire{}
	nw.Observe(func(d memnet.Datagram) {
		w.mu.Lock()
		w.all = append(w.all, d)
		w.mu.Unlock()
	})
	return w
}

// mark is a position in the record: ask for what came after it.
func (w *wire) mark() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.all)
}

// after returns the datagrams sent after mark that pass keep.
func (w *wire) after(mark int, keep func(memnet.Datagram) bool) []memnet.Datagram {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []memnet.Datagram
	for _, d := range w.all[mark:] {
		if keep(d) {
			out = append(out, d)
		}
	}
	return out
}

type rig struct {
	t     *testing.T
	r     *relaytest.Relay
	nw    *memnet.Network
	wire  *wire
	owner *relaytest.Owner
	oc    *relayctl.Conn // the owner's session (nil while away)
	ctx   context.Context
}

// newRelay starts an unclaimed relay on a seeded in-memory network (see newRig).
func newRelay(t *testing.T, o relaytest.Options) *relaytest.Relay {
	t.Helper()
	if o.Net == nil {
		o.Net = memnet.New(1)
	}
	return relaytest.New(t, o)
}

// productWatch and productStatus are the relay's default intervals for reading the
// claim file and writing the status file. Tests about reset-owner and the
// fail-closed rules use them; every other test keeps the disk work away with an hour.
const (
	productWatch  = time.Second
	productStatus = 2 * time.Second
)

// newRig starts a relay on a seeded in-memory network and claims it. Call it
// inside bubble. The relay and the devices run on the product's timings; the
// relay's claim-file watcher and status writer (disk I/O in real time) are set
// to an hour unless the test asks for others.
func newRig(t *testing.T, o relaytest.Options) *rig {
	t.Helper()
	if o.Net == nil {
		o.Net = memnet.New(1)
	}
	r := relaytest.New(t, o)
	owner := relaytest.NewOwner(t)
	g := &rig{t: t, r: r, nw: o.Net, wire: capture(o.Net), owner: owner, ctx: context.Background()}
	g.oc = r.Claim(owner)
	synctest.Wait()
	return g
}

// productSilence is the forwarder's default silence timeout: a session that sends
// nothing for this long is dropped. The harness runs relays on it over memnet.
const productSilence = 10 * time.Second

// lastFrom is the virtual time of the last datagram a host sent.
func (g *rig) lastFrom(ip netip.Addr) time.Time {
	g.wire.mu.Lock()
	defer g.wire.mu.Unlock()
	for i := len(g.wire.all) - 1; i >= 0; i-- {
		if d := g.wire.all[i]; d.From.Addr() == ip {
			return d.At
		}
	}
	g.t.Fatalf("host %v sent nothing", ip)
	return time.Time{}
}

// ownerAway disconnects the owner with a goodbye. The relay has dropped it by the
// time every goroutine has settled: a goodbye needs no timer.
func (g *rig) ownerAway() {
	g.t.Helper()
	g.oc.Close()
	g.oc = nil
	until(g.t, time.Second, "owner away", func() bool { return !g.r.Srv().RelayInfo().OwnerHere })
}

// ownerBack reconnects the owner.
func (g *rig) ownerBack() {
	g.t.Helper()
	g.oc = g.r.DialOwner(g.owner)
	until(g.t, time.Second, "owner here", func() bool { return g.r.Srv().RelayInfo().OwnerHere })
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
	until(t, time.Second, "admitted", func() bool { a, _ := c.Admitted(); return a })
}

// refused asserts that the relay does not answer a device in member mode.
func (g *rig) refused(d *relaytest.Device) {
	g.t.Helper()
	if c, err := g.r.TryDial(d); err == nil {
		c.Abandon()
		g.t.Fatal("the relay answered a device it must refuse")
	}
}

func mustMember(t *testing.T, g *rig, d *relaytest.Device) *relayctl.Conn {
	t.Helper()
	c, err := g.r.DialMember(d)
	if err != nil {
		t.Fatalf("member refused: %v", err)
	}
	return c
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
	until(g.t, time.Second, "waiting list", func() bool {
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

// settle is synctest.Wait: every goroutine of the bubble has settled.
func settle() { synctest.Wait() }
