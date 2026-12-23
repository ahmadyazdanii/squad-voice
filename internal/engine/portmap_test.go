package engine

import (
	"context"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"squadvoice/internal/config"
	"squadvoice/internal/nat"
	"squadvoice/internal/server"
)

// pmNode hosts with address discovery switched on again (the usual test setup
// replaces it), but with fake router access that only counts what it is asked.
func pmNode(t *testing.T, tweak func(*config.Settings)) (*node, *atomic.Int32) {
	t.Helper()
	var asked atomic.Int32
	dir := filepath.Join(t.TempDir(), "n")
	n := newNodeAt(t, "Ada", dir, false, tweak, false, func(o *Options) {
		orig := o.ServerHook
		o.ServerHook = func(c *server.Config) {
			perm, store := c.NAT.PortMapping, c.NAT.Map.StorePath
			orig(c)
			c.Candidates = nil
			c.NAT = server.NATConfig{DisableSTUN: true, PortMapping: perm, Map: nat.MapConfig{
				StorePath:  store,
				Gateway:    func() (nat.Gateway, error) { asked.Add(1); return nat.Gateway{}, nat.ErrNoDefaultGateway },
				UPnPSearch: func(context.Context) []nat.IGDClient { asked.Add(1); return nil },
				Timing:     nat.Timing{DiscoverTimeout: 100 * time.Millisecond},
			}}
		}
	})
	return n, &asked
}

func netState(n *node) server.PortMapState {
	h := n.e.Snapshot().Host
	if h == nil {
		return -1
	}
	return h.Network.PortMap
}

func TestPortMappingNotAskedSendsNothingAndNeverBlocksHosting(t *testing.T) {
	bubble(t, func(t *testing.T) {
		n, asked := pmNode(t, nil)
		if err := n.e.Host(); err != nil { // not asked: hosting starts without a question
			t.Fatal(err)
		}
		n.waitPhase(PhaseConnected)
		time.Sleep(300 * time.Millisecond)
		if netState(n) != server.PortMapNotAsked || asked.Load() != 0 {
			t.Fatalf("state %v, asked %d", netState(n), asked.Load())
		}
	})
}

func TestPortMappingChangesWhileHosting(t *testing.T) {
	bubble(t, func(t *testing.T) {
		n, asked := pmNode(t, nil)
		if err := n.e.Host(); err != nil {
			t.Fatal(err)
		}
		n.waitPhase(PhaseConnected)
		n.e.SetPortMapping(config.PortMappingOn)
		if n.cfg.Get().PortMapping != "on" {
			t.Fatal("not stored")
		}
		waitFor(t, "failed (the fake router answers nothing)", func() bool { return netState(n) == server.PortMapFailed })
		if asked.Load() == 0 {
			t.Fatal("permission on, but the router was not asked")
		}
		if n.e.Snapshot().Phase != PhaseConnected {
			t.Fatal("the room was interrupted")
		}
		n.e.SetPortMapping(config.PortMappingOff)
		waitFor(t, "off", func() bool { return netState(n) == server.PortMapOff })
		if n.cfg.Get().PortMapping != "off" {
			t.Fatal("not stored")
		}
		if n.e.Snapshot().Phase != PhaseConnected {
			t.Fatal("the room was interrupted")
		}
	})
}

func TestPortMappingOffSendsNothing(t *testing.T) {
	bubble(t, func(t *testing.T) {
		n, asked := pmNode(t, func(s *config.Settings) { s.PortMapping = config.PortMappingOff })
		if err := n.e.Host(); err != nil {
			t.Fatal(err)
		}
		n.waitPhase(PhaseConnected)
		time.Sleep(200 * time.Millisecond)
		if netState(n) != server.PortMapOff || asked.Load() != 0 {
			t.Fatalf("state %v, asked %d", netState(n), asked.Load())
		}
	})
}

func TestRandomPortIsChosenOnceAndRestored(t *testing.T) {
	n := newNode(t, "Ada", nil)
	n.e.SetRandomPort(true)
	p := n.cfg.Get().Port
	if p < config.RandomPortMin || p > config.RandomPortMax || !n.cfg.Get().RandomPort {
		t.Fatal(p)
	}
	n.e.SetRandomPort(true)
	if n.cfg.Get().Port != p {
		t.Fatal("chosen again")
	}
	n.e.SetRandomPort(false)
	if g := n.cfg.Get(); g.Port != config.DefaultPort || g.RandomPort {
		t.Fatal(g.Port)
	}
}
