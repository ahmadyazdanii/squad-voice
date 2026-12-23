package engine

import (
	"hash/fnv"
	"net/netip"
	"sync"
	"testing"
	"testing/cryptotest"
	"testing/synctest"
	"time"

	"squadvoice/internal/client"
	"squadvoice/internal/memnet"
	"squadvoice/internal/server"
)

// The bubble helpers of this package (docs/13-testing.md, tier 2).

// slowBubble is when a bubble test reports its real time. It never fails a
// test: how long one takes depends on the load of the machine.
const slowBubble = 5 * time.Second

// hostPort is the port every node's server listens on: each node has a host of
// its own, so one port serves them all, and a restarted host is found again.
const hostPort = 7788

// testNet is the in-memory network of one bubble test. Every data directory is a
// device with a host of its own, 10.0.2.1, 10.0.2.2, ..., so that a second node
// on the same directory (a restarted app) has the same address. Harness relays
// are on the network's default host 10.0.0.1.
type testNet struct {
	nw    *memnet.Network
	mu    sync.Mutex
	hosts map[string]netip.Addr
}

var testNets sync.Map // testing.TB -> *testNet

// netOf is the network of the bubble test t runs in; nil in a test that runs
// outside a bubble (a unit test, or one of real sockets).
func netOf(t testing.TB) *testNet {
	v, _ := testNets.Load(t)
	n, _ := v.(*testNet)
	return n
}

// bubble runs f inside a testing/synctest bubble with virtual time, on a seeded
// memnet network. The seed is the test's name; it also seeds crypto/rand, so
// that keys (which decide who opens a pairwise channel) are the same in every
// run. No test inside may call t.Parallel or t.Run.
func bubble(t *testing.T, f func(t *testing.T)) {
	t.Helper()
	h := fnv.New64a()
	h.Write([]byte(t.Name()))
	seed := h.Sum64()
	cryptotest.SetGlobalRandom(t, seed)
	start := time.Now()
	synctest.Test(t, func(t *testing.T) {
		testNets.Store(t, &testNet{nw: memnet.New(seed), hosts: map[string]netip.Addr{}})
		// Registered first, so it runs last: what the engines left behind with a
		// timer (the music watcher, a resume in progress) ends here, after Close.
		t.Cleanup(func() {
			time.Sleep(time.Second)
			testNets.Delete(t)
		})
		f(t)
	})
	if d := time.Since(start); d > slowBubble {
		t.Logf("took %v of real time: a busy machine, or a wait on real I/O", d)
	}
}

// addr is the address of the device with data directory dir.
func (n *testNet) addr(dir string) netip.Addr {
	n.mu.Lock()
	defer n.mu.Unlock()
	a, ok := n.hosts[dir]
	if !ok {
		a = netip.AddrFrom4([4]byte{10, 0, 2, byte(len(n.hosts) + 1)})
		n.hosts[dir] = a
	}
	return a
}

// options puts a node on the host of its data directory, with the product's
// timings.
func (n *testNet) options(dir string) func(*Options) {
	ip := n.addr(dir)
	h := n.nw.Host(ip)
	at := netip.AddrPortFrom(ip, hostPort)
	return func(o *Options) {
		o.ClientNetwork, o.ClientBind4 = h, "0.0.0.0:0"
		o.ServerHook = func(c *server.Config) {
			c.Network, c.Listen4, c.DisableIPv6 = h, at.String(), true
			c.Candidates = []netip.AddrPort{at}
			c.NAT = server.NATConfig{DisableSTUN: true}
		}
		o.ClientTimings = client.Timings{}
	}
}

// onMachineOf runs a guest on the same machine as host: it talks to host's
// server over loopback, as two copies of the app on one PC would. The invite
// then carries the loopback address (give it to the host as well).
func onMachineOf(t testing.TB, host string) func(*Options) {
	n := netOf(t)
	return func(o *Options) { o.ClientNetwork = n.nw.Host(n.addr(host)) }
}

// loopbackInvites makes a host's invites name the loopback address, for guests
// on the same machine (onMachineOf).
func loopbackInvites(o *Options) {
	prev := o.ServerHook
	o.ServerHook = func(c *server.Config) {
		prev(c)
		c.Candidates = []netip.AddrPort{netip.AddrPortFrom(netip.AddrFrom4([4]byte{127, 0, 0, 1}), hostPort)}
	}
}

// settled lets every goroutine of the bubble run until all are blocked; no
// virtual time passes. Outside a bubble it does nothing.
func settled(t testing.TB) {
	if netOf(t) != nil {
		synctest.Wait()
	}
}

// waitWithin is waitFor with a bound of its own, for what a timer of the product
// longer than waitFor's brings about. It returns how much time passed.
func waitWithin(t testing.TB, max time.Duration, what string, f func() bool) time.Duration {
	t.Helper()
	start := time.Now()
	for {
		settled(t)
		if f() {
			return time.Since(start)
		}
		if time.Since(start) >= max {
			t.Fatalf("timeout waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestVoiceInBubble: two engines with fake audio, a real server and real
// clients over the in-memory network, on virtual time.
func TestVoiceInBubble(t *testing.T) {
	bubble(t, func(t *testing.T) {
		a := newNode(t, "Alice", nil)
		b := newNode(t, "Bob", nil)
		room(t, a, b)
		a.fac.c().setAmp(0.3)
		waitFor(t, "B hears A", func() bool { return b.fac.r().avg(200*time.Millisecond) > 0.03 })
		if v := a.fac.r().avg(400 * time.Millisecond); v > 0.001 {
			t.Fatalf("A hears itself: %v", v)
		}
	})
}
