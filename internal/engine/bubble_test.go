package engine

import (
	"net/netip"
	"testing"
	"testing/synctest"
	"time"

	"squadvoice/internal/client"
	"squadvoice/internal/memnet"
	"squadvoice/internal/server"
)

// memNode puts a node on host ip of an in-memory network, with the product's
// timings. The host's server listens on 10.0.0.1:7788.
func memNode(nw *memnet.Network, ip string) func(*Options) {
	h := nw.Host(netip.MustParseAddr(ip))
	return func(o *Options) {
		o.ClientNetwork, o.ClientBind4 = h, "0.0.0.0:0"
		o.ClientTimings = client.Timings{}
		o.ServerHook = func(c *server.Config) {
			c.Network, c.Listen4, c.DisableIPv6 = h, "10.0.0.1:7788", true
			c.Candidates = []netip.AddrPort{netip.MustParseAddrPort("10.0.0.1:7788")}
			c.NAT = server.NATConfig{DisableSTUN: true}
			c.Timings = server.Timings{}
		}
	}
}

// TestVoiceInBubble: two engines with fake audio, a real server and real
// clients over the in-memory network, on virtual time.
func TestVoiceInBubble(t *testing.T) {
	realStart := time.Now()
	synctest.Test(t, func(t *testing.T) {
		nw := memnet.New(1)
		a := newNodeAt(t, "Alice", t.TempDir(), false, nil, false, memNode(nw, "10.0.0.1"))
		b := newNodeAt(t, "Bob", t.TempDir(), false, nil, false, memNode(nw, "10.0.0.2"))
		room(t, a, b)
		a.fac.c().setAmp(0.3)
		waitFor(t, "B hears A", func() bool { return b.fac.r().avg(200*time.Millisecond) > 0.03 })
		if v := a.fac.r().avg(400 * time.Millisecond); v > 0.001 {
			t.Fatalf("A hears itself: %v", v)
		}
		a.e.Close()
		b.e.Close()
	})
	if d := time.Since(realStart); d > time.Second {
		t.Fatalf("took %v of real time", d)
	}
}
