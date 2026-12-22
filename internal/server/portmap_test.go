package server

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/huin/goupnp/soap"

	"squadvoice/internal/members"
	"squadvoice/internal/nat"
)

// A router in memory. Nothing here touches a real network.
type memIGD struct {
	mu    sync.Mutex
	maps  map[uint16]memEntry
	down  bool
	calls atomic.Int32
}

type memEntry struct {
	internal uint16
	client   string
}

func (m *memIGD) AddPortMappingCtx(_ context.Context, _ string, ext uint16, _ string, internal uint16, client string, _ bool, _ string, _ uint32) error {
	m.calls.Add(1)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.down {
		return errors.New("router is restarting")
	}
	m.maps[ext] = memEntry{internal, client}
	return nil
}

func (m *memIGD) DeletePortMappingCtx(_ context.Context, _ string, ext uint16, _ string) error {
	m.calls.Add(1)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.down {
		return errors.New("router is restarting")
	}
	delete(m.maps, ext)
	return nil
}

func (m *memIGD) GetExternalIPAddressCtx(context.Context) (string, error) {
	m.calls.Add(1)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.down {
		return "", errors.New("router is restarting")
	}
	return "203.0.113.7", nil
}

func (m *memIGD) GetSpecificPortMappingEntryCtx(_ context.Context, _ string, ext uint16, _ string) (uint16, string, bool, string, uint32, error) {
	m.calls.Add(1)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.down {
		return 0, "", false, "", 0, errors.New("router is restarting")
	}
	e, ok := m.maps[ext]
	if !ok {
		f := &soap.SOAPFaultError{}
		f.Detail.UPnPError.Errorcode = 714
		return 0, "", false, "", 0, f
	}
	return e.internal, e.client, true, "", 3600, nil
}

func (m *memIGD) has(ext uint16) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.maps[ext]
	return ok
}

func (m *memIGD) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.maps)
}

// pmRig is a router for the port mapping tests. In a bubble test the router has
// no default gateway for PCP and NAT-PMP (nat opens real sockets for those, which
// a bubble cannot host), so only UPnP, through the fake IGD, maps. The smoke
// variant of the same tests (portmap_smoke_test.go) puts a silent UDP "gateway" on
// loopback, so PCP and NAT-PMP are really tried and fail over.
type pmRig struct {
	igd      *memIGD
	searches atomic.Int32
	gwCalls  atomic.Int32
	udp      *net.UDPConn // real runs only: a silent "gateway" that counts what arrives
	udpPkts  atomic.Int32
	cfg      nat.MapConfig
}

func newPMRig(t *testing.T) *pmRig {
	r := &pmRig{igd: &memIGD{maps: map[uint16]memEntry{}}}
	gateway := func() (nat.Gateway, error) {
		r.gwCalls.Add(1)
		return nat.Gateway{}, nat.ErrNoDefaultGateway
	}
	if labOf(t) == nil {
		c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			t.Fatal(err)
		}
		r.udp = c
		t.Cleanup(func() { c.Close() })
		go func() {
			b := make([]byte, 2000)
			for {
				if _, _, err := c.ReadFromUDPAddrPort(b); err != nil {
					return
				}
				r.udpPkts.Add(1)
			}
		}()
		ap := c.LocalAddr().(*net.UDPAddr).AddrPort()
		gateway = func() (nat.Gateway, error) {
			r.gwCalls.Add(1)
			return nat.Gateway{Addr: ap.Addr(), Port: ap.Port(), Local: netip.MustParseAddr("127.0.0.1")}, nil
		}
	}
	client := nat.IGDClient{IGD: r.igd, Local: netip.MustParseAddr("127.0.0.1"), Key: "fake"}
	r.cfg = nat.MapConfig{
		StorePath:  filepath.Join(t.TempDir(), "portmap.json"),
		Gateway:    gateway,
		UPnPSearch: func(context.Context) []nat.IGDClient { r.searches.Add(1); return []nat.IGDClient{client} },
		LocalAddrs: func() []netip.Addr { return []netip.Addr{netip.MustParseAddr("127.0.0.1")} },
		Timing: nat.Timing{
			Lease:      time.Second,
			RenewAfter: func(time.Duration) time.Duration { return 30 * time.Millisecond },
			MinRenew:   time.Millisecond,
			Retries:    []time.Duration{20 * time.Millisecond},
			UDPFirst:   20 * time.Millisecond, UDPTries: 2,
			DiscoverTimeout: 300 * time.Millisecond, OpTimeout: 300 * time.Millisecond,
		},
	}
	return r
}

func (r *pmRig) start(t *testing.T, perm PortMapPerm) *Server {
	t.Helper()
	mem, _ := members.Open("")
	srv, err := startServer(t, Config{
		Identity: kp(t), HostSign: bytes32(1), Members: mem, Listen4: "127.0.0.1:0", DisableIPv6: true, Timings: srvTimings(),
		NAT: NATConfig{DisableSTUN: true, PortMapping: perm, Map: r.cfg, RetryAfterLost: 100 * time.Millisecond},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Stop)
	return srv
}

func waitStatus(t *testing.T, srv *Server, what string, f func(NetworkStatus) bool) NetworkStatus {
	t.Helper()
	var st NetworkStatus
	advanceUntil(t, 10*time.Second, 10*time.Millisecond, what, func() bool { st = srv.Status(); return f(st) })
	return st
}

func TestPortMappingPermissionNotGivenSendsNothing(t *testing.T) {
	bubble(t, portMappingPermissionNotGivenSendsNothing)
}

func portMappingPermissionNotGivenSendsNothing(t *testing.T) {
	for _, perm := range []PortMapPerm{PermNotAsked, PermOff} {
		r := newPMRig(t)
		srv := r.start(t, perm)
		advance(300 * time.Millisecond)
		want := PortMapNotAsked
		if perm == PermOff {
			want = PortMapOff
		}
		if st := srv.Status(); st.PortMap != want {
			t.Fatalf("perm %v: state %v", perm, st.PortMap)
		}
		srv.Stop()
		if r.gwCalls.Load() != 0 || r.searches.Load() != 0 || r.udpPkts.Load() != 0 || r.igd.calls.Load() != 0 {
			t.Fatalf("perm %v: the router was contacted: gateway lookups %d, searches %d, packets %d, UPnP calls %d",
				perm, r.gwCalls.Load(), r.searches.Load(), r.udpPkts.Load(), r.igd.calls.Load())
		}
		if _, err := os.Stat(r.cfg.StorePath); err == nil {
			t.Fatal("portmap.json written")
		}
	}
}

func TestPortMappingSwitchOnAndOffWhileRunning(t *testing.T) {
	bubble(t, portMappingSwitchOnAndOffWhileRunning)
}

func portMappingSwitchOnAndOffWhileRunning(t *testing.T) {
	r := newPMRig(t)
	srv := r.start(t, PermNotAsked)
	port := srv.Addr().Port()
	// Another device already holds the same external port.
	r.igd.maps[port] = memEntry{internal: 4000, client: "192.0.2.50"}

	srv.SetPortMapping(PermOn)
	st := waitStatus(t, srv, "mapped", func(n NetworkStatus) bool { return n.PortMap == PortMapMapped })
	if st.PortMapMethod != nat.MethodUPnP { // the "gateway" is silent, so PCP and NAT-PMP fail over
		t.Fatal(st.PortMapMethod)
	}
	// The mapping uses another external port; invites must say so.
	want := netip.AddrPortFrom(netip.MustParseAddr("203.0.113.7"), port+1)
	if st.PortMapAddr != want {
		t.Fatalf("mapped %v, want %v", st.PortMapAddr, want)
	}
	found := false
	for _, c := range st.Candidates {
		found = found || c == want
	}
	if !found {
		t.Fatalf("candidates %v do not hold the mapped address", st.Candidates)
	}
	if m := r.igd.maps[port]; m.client != "192.0.2.50" {
		t.Fatal("the other device's mapping was overwritten")
	}

	srv.SetPortMapping(PermOff)
	st = waitStatus(t, srv, "off", func(n NetworkStatus) bool { return n.PortMap == PortMapOff })
	waitFor(t, "our mapping removed", func() bool { return !r.igd.has(port + 1) })
	if !r.igd.has(port) {
		t.Fatal("the other device's mapping was removed")
	}
	for _, c := range st.Candidates {
		if c == want {
			t.Fatal("the mapped address is still offered")
		}
	}
	// The record goes right after the router confirmed the delete. (The silent
	// gateway's PCP record stays on purpose: its request may have arrived.)
	waitFor(t, "record forgotten", func() bool {
		data, _ := os.ReadFile(r.cfg.StorePath)
		return !strings.Contains(string(data), "UPnP")
	})
	// Back on: maps again.
	srv.SetPortMapping(PermOn)
	waitStatus(t, srv, "mapped again", func(n NetworkStatus) bool { return n.PortMap == PortMapMapped })
}

func TestPortMappingStopRemovesIt(t *testing.T) { bubble(t, portMappingStopRemovesIt) }

func portMappingStopRemovesIt(t *testing.T) {
	r := newPMRig(t)
	srv := r.start(t, PermOn)
	st := waitStatus(t, srv, "mapped", func(n NetworkStatus) bool { return n.PortMap == PortMapMapped })
	if !r.igd.has(st.PortMapAddr.Port()) {
		t.Fatal("no mapping")
	}
	srv.Stop()
	if r.igd.count() != 0 {
		t.Fatal("mapping left after Stop")
	}
}

func TestPortMappingLostThenRepaired(t *testing.T) { bubble(t, portMappingLostThenRepaired) }

func portMappingLostThenRepaired(t *testing.T) {
	r := newPMRig(t)
	srv := r.start(t, PermOn)
	waitStatus(t, srv, "mapped", func(n NetworkStatus) bool { return n.PortMap == PortMapMapped })
	// The router restarts: it forgets the mapping and is unreachable for a while.
	r.igd.mu.Lock()
	r.igd.down = true
	r.igd.maps = map[uint16]memEntry{}
	r.igd.mu.Unlock()
	st := waitStatus(t, srv, "warning", func(n NetworkStatus) bool { return n.PortMapWarn })
	if st.PortMap != PortMapMapped {
		t.Fatalf("state %v", st.PortMap)
	}
	st = waitStatus(t, srv, "lost", func(n NetworkStatus) bool { return n.PortMap == PortMapLost })
	if st.PortMapAddr.IsValid() {
		t.Fatal("a lost mapping must not keep offering its address")
	}
	for _, c := range st.Candidates {
		if c.Addr().String() == "203.0.113.7" {
			t.Fatal("candidate of a lost mapping")
		}
	}
	r.igd.mu.Lock()
	r.igd.down = false
	r.igd.mu.Unlock()
	st = waitStatus(t, srv, "repaired", func(n NetworkStatus) bool { return n.PortMap == PortMapMapped })
	if st.PortMapWarn || !r.igd.has(st.PortMapAddr.Port()) {
		t.Fatal("not repaired", st)
	}
}

func TestPortMappingFailureHasAReasonWithoutAddresses(t *testing.T) {
	bubble(t, portMappingFailureHasAReasonWithoutAddresses)
}

func portMappingFailureHasAReasonWithoutAddresses(t *testing.T) {
	r := newPMRig(t)
	r.cfg.UPnPSearch = func(context.Context) []nat.IGDClient { return nil }
	r.cfg.Timing.UDPTries = 1
	srv := r.start(t, PermOn)
	st := waitStatus(t, srv, "failed", func(n NetworkStatus) bool { return n.PortMap == PortMapFailed })
	if st.PortMapError == "" {
		t.Fatal("no reason")
	}
	for _, bad := range []string{"127.0.0.1", ":", "http"} {
		if strings.Contains(st.PortMapError, bad) {
			t.Fatalf("reason %q holds %q", st.PortMapError, bad)
		}
	}
}

func TestPortMappingOffWithLeftoverRemovesIt(t *testing.T) {
	bubble(t, portMappingOffWithLeftoverRemovesIt)
}

func portMappingOffWithLeftoverRemovesIt(t *testing.T) {
	r := newPMRig(t)
	srv := r.start(t, PermOn)
	st := waitStatus(t, srv, "mapped", func(n NetworkStatus) bool { return n.PortMap == PortMapMapped })
	port := st.PortMapAddr.Port()
	// Simulate an earlier crash: the record stays, the mapping stays.
	data, _ := os.ReadFile(r.cfg.StorePath)
	srv.Stop()
	r.igd.mu.Lock()
	r.igd.maps[port] = memEntry{internal: port, client: "127.0.0.1"}
	r.igd.mu.Unlock()
	if err := os.WriteFile(r.cfg.StorePath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	// A new server starts with the permission off: nothing is sent.
	before := r.igd.calls.Load()
	srv2 := r.start(t, PermOff)
	advance(200 * time.Millisecond)
	if r.igd.calls.Load() != before || !r.igd.has(port) {
		t.Fatal("started with permission off and still talked to the router")
	}
	// Switching it off after it was on cleans the leftover.
	srv2.SetPortMapping(PermOn)
	waitStatus(t, srv2, "mapped", func(n NetworkStatus) bool { return n.PortMap == PortMapMapped })
	srv2.SetPortMapping(PermOff)
	waitStatus(t, srv2, "off", func(n NetworkStatus) bool { return n.PortMap == PortMapOff })
	waitFor(t, "clean", func() bool { return r.igd.count() == 0 })
}

func waitFor(t *testing.T, what string, f func() bool) {
	t.Helper()
	advanceUntil(t, 10*time.Second, 10*time.Millisecond, what, f)
}

// Taking the permission back wins over whatever the search reports at the same
// moment: the status must not go back to searching or mapped.
func TestPortMappingOffIsNotOverwrittenByALateReport(t *testing.T) {
	bubble(t, portMappingOffIsNotOverwrittenByALateReport)
}

func portMappingOffIsNotOverwrittenByALateReport(t *testing.T) {
	r := newPMRig(t)
	r.cfg.Gateway = func() (nat.Gateway, error) { return nat.Gateway{}, nat.ErrNoDefaultGateway }
	srv := r.start(t, PermOff)
	for i := range 300 {
		srv.SetPortMapping(PermOn)
		if i%3 != 0 {
			time.Sleep(time.Duration(i%30) * 50 * time.Microsecond)
		}
		srv.SetPortMapping(PermOff)
		srv.pmMu.Lock()
		done := srv.pmDone
		srv.pmMu.Unlock()
		<-done // the search has ended and said all it had to say
		if st := srv.Status(); st.PortMap != PortMapOff || st.PortMapAddr.IsValid() {
			t.Fatalf("round %d: off, but the status is %v (address kept: %v)", i, st.PortMap, st.PortMapAddr.IsValid())
		}
	}
}
