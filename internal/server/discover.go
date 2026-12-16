package server

import (
	"context"
	"errors"
	"net/netip"
	"time"

	"squadvoice/internal/nat"
)

// PortMapPerm is what the user allowed about asking the router to open a port.
type PortMapPerm int

// Permissions. Nothing is ever sent to the router unless it is PermOn.
const (
	PermNotAsked PortMapPerm = iota
	PermOn
	PermOff
)

// PortMapState is the outcome of the port mapping (PCP, NAT-PMP, UPnP).
type PortMapState int

// Port mapping states.
const (
	PortMapOff PortMapState = iota
	PortMapNotAsked
	PortMapSearching
	PortMapMapped
	PortMapFailed
	PortMapLost
)

// NetworkStatus describes how the host can be reached.
type NetworkStatus struct {
	PortMap PortMapState
	// PortMapMethod is the protocol that opened the port (when mapped or
	// lost), PortMapError a short reason without addresses (when failed), and
	// PortMapWarn says the last renewal failed while the lease still holds.
	PortMapMethod nat.Method
	PortMapError  string
	PortMapWarn   bool
	PortMapAddr   netip.AddrPort // external address when mapped
	STUNAddr      netip.AddrPort // public address seen by a STUN server
	Listen        []netip.AddrPort
	Candidates    []netip.AddrPort // what new invites will contain
}

// Status returns a snapshot of the network status.
func (s *Server) Status() NetworkStatus {
	s.netMu.Lock()
	defer s.netMu.Unlock()
	st := s.netSt
	st.Listen = append([]netip.AddrPort(nil), st.Listen...)
	st.Candidates = append([]netip.AddrPort(nil), st.Candidates...)
	return st
}

var defaultSTUN = []string{"stun.l.google.com:19302", "stun.cloudflare.com:3478"}

type addrSources struct {
	manual, lan, vpn, v6, mapped, stun []netip.AddrPort
}

// publish changes the status and recomputes the candidates. The caller must
// hold s.srcMu (it guards s.src).
func (s *Server) publish(mutate func(*NetworkStatus)) {
	src := &s.src
	s.netMu.Lock()
	if mutate != nil {
		mutate(&s.netSt)
	}
	s.netSt.Candidates = nat.Prioritize(nat.Sources{
		STUN: src.stun, UPnP: src.mapped, Manual: src.manual, LAN: src.lan, VPN: src.vpn, IPv6: src.v6,
	})
	s.netMu.Unlock()
	s.notify()
}

func permState(p PortMapPerm) PortMapState {
	switch p {
	case PermOn:
		return PortMapSearching
	case PermOff:
		return PortMapOff
	}
	return PortMapNotAsked
}

// SetPortMapping changes the permission to ask the router for a port, while
// running and without touching the room. Off removes our mapping; on starts
// looking. It never blocks: the router is talked to in the background.
func (s *Server) SetPortMapping(p PortMapPerm) {
	if s.cfg.Candidates != nil || s.cfg.Relay != nil {
		return // address discovery is replaced (tests) or not wanted (relay)
	}
	s.pmMu.Lock()
	if s.pmClosed || s.pmSet && s.pmPerm == p {
		s.pmMu.Unlock()
		return
	}
	was := s.pmPerm
	s.pmPerm, s.pmSet = p, true
	prevCancel, prevDone := s.pmCancel, s.pmDone
	done := make(chan struct{})
	s.pmDone, s.pmCancel = done, nil
	var ctx context.Context
	if p == PermOn {
		ctx, s.pmCancel = context.WithCancel(context.Background())
	}
	s.wg.Add(1)
	s.pmMu.Unlock()

	if prevCancel != nil {
		prevCancel()
	}
	if p != PermOn {
		s.srcMu.Lock()
		s.src.mapped = nil
		s.publish(func(st *NetworkStatus) {
			st.PortMap, st.PortMapMethod, st.PortMapError, st.PortMapWarn, st.PortMapAddr = permState(p), "", "", false, netip.AddrPort{}
		})
		s.srcMu.Unlock()
	}
	go func() {
		defer s.wg.Done()
		defer close(done)
		if prevDone != nil {
			<-prevDone
		}
		switch {
		case p == PermOn:
			s.runPortMap(ctx)
		case p == PermOff && was == PermOn:
			// Withdrawn: a mapping left from an earlier run goes too.
			cctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			go func() {
				select {
				case <-s.done:
					cancel()
				case <-cctx.Done():
				}
			}()
			nat.CleanStale(cctx, s.cfg.NAT.Map)
		}
	}()
}

// pmRetry is how long to wait between searches after a mapping was lost.
const pmRetry = 2 * time.Minute

// failReason turns an error into a short sentence without addresses.
func failReason(err error) string {
	switch {
	case errors.Is(err, nat.ErrNoGateway), errors.Is(err, nat.ErrNoAnswer), errors.Is(err, nat.ErrNoDefaultGateway):
		return "The router did not answer."
	case errors.Is(err, context.DeadlineExceeded):
		return "The router took too long to answer."
	}
	if nat.IsRefusal(err) {
		return "The router refused."
	}
	return "The router did not allow it."
}

// runPortMap looks for the router, keeps one mapping alive and reports it. A
// lost mapping (the router restarted, or stopped answering for a whole lease)
// starts the search again.
func (s *Server) runPortMap(ctx context.Context) {
	port := s.addr4.Port()
	cfg := s.cfg.NAT.Map
	// locked runs f unless the permission was taken back. SetPortMapping cancels
	// ctx before it takes srcMu to publish "off", so a late report of this
	// goroutine can never replace that.
	locked := func(f func()) {
		s.srcMu.Lock()
		defer s.srcMu.Unlock()
		if ctx.Err() == nil {
			f()
		}
	}
	locked(func() {
		s.publish(func(st *NetworkStatus) {
			st.PortMap, st.PortMapMethod, st.PortMapError, st.PortMapWarn, st.PortMapAddr = PortMapSearching, "", "", false, netip.AddrPort{}
		})
	})
	nat.CleanStale(ctx, cfg)
	retry := s.cfg.NAT.RetryAfterLost
	if retry <= 0 {
		retry = pmRetry
	}
	var known netip.Addr // the router's address we reported last
	for first := true; ctx.Err() == nil; first = false {
		m, err := nat.MapUDP(ctx, port, cfg)
		if ctx.Err() != nil {
			if m != nil {
				m.Close()
			}
			return
		}
		if err != nil {
			s.log.Info("port mapping failed", "reason", failReason(err))
			if first {
				locked(func() {
					s.publish(func(st *NetworkStatus) { st.PortMap, st.PortMapError = PortMapFailed, failReason(err) })
				})
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(retry):
			}
			continue
		}
		s.log.Info("port mapped", "method", string(m.Method()))
		report := func() {
			ext := m.External()
			if m.Lost() {
				s.src.mapped = nil
				s.publish(func(st *NetworkStatus) {
					st.PortMap, st.PortMapMethod, st.PortMapWarn, st.PortMapAddr = PortMapLost, m.Method(), true, netip.AddrPort{}
				})
				return
			}
			if known.IsValid() && known != ext.Addr() && !s.cfg.NAT.DisableSTUN {
				// The home address changed, so what STUN saw is out of date too.
				s.src.stun = nil
				s.netMu.Lock()
				s.netSt.STUNAddr = netip.AddrPort{}
				s.netMu.Unlock()
				s.wg.Add(1) // we are in the group ourselves, so it is not done yet
				go func() { defer s.wg.Done(); s.querySTUN(s.natCtx) }()
			}
			known = ext.Addr()
			s.src.mapped = []netip.AddrPort{ext}
			s.publish(func(st *NetworkStatus) {
				st.PortMap, st.PortMapMethod, st.PortMapError, st.PortMapWarn, st.PortMapAddr =
					PortMapMapped, m.Method(), "", m.Warning(), ext
			})
		}
		locked(report)
		for lost := false; !lost; {
			select {
			case <-ctx.Done():
				m.Close()
				return
			case <-m.Changed():
				locked(report)
				lost = m.Lost()
			}
		}
		m.Close() // and search again
	}
}

// discover runs in the background so that hosting never waits for a router.
func (s *Server) discover(ctx context.Context) {
	port := s.addr4.Port()
	if s.cfg.Candidates != nil {
		return
	}
	s.srcMu.Lock()
	if m := s.cfg.NAT.ManualAddr; m != "" {
		if ap, err := netip.ParseAddrPort(m); err == nil {
			s.src.manual = []netip.AddrPort{ap}
		} else if a, err := netip.ParseAddr(m); err == nil {
			s.src.manual = []netip.AddrPort{netip.AddrPortFrom(a, port)}
		}
	}
	s.src.lan, s.src.vpn, s.src.v6 = nat.Local(nat.SystemInterfaces(), port)
	s.publish(nil)
	s.srcMu.Unlock()
	s.querySTUN(ctx)
}

// querySTUN asks a STUN server which address the internet sees.
func (s *Server) querySTUN(ctx context.Context) {
	if !s.cfg.NAT.DisableSTUN {
		servers := s.cfg.NAT.STUNServers
		if len(servers) == 0 {
			servers = defaultSTUN
		}
		for _, srv := range servers {
			qctx, cancel := context.WithTimeout(ctx, 2*time.Second)
			to, err := nat.ResolveSTUN(qctx, srv)
			if err == nil {
				var pub netip.AddrPort
				if pub, err = s.stun.Query(qctx, to); err == nil {
					cancel()
					s.srcMu.Lock()
					s.src.stun = []netip.AddrPort{pub}
					s.publish(func(st *NetworkStatus) { st.STUNAddr = pub })
					s.srcMu.Unlock()
					return
				}
			}
			cancel()
			if ctx.Err() != nil {
				return
			}
		}
	}
}

// NATProblem says what is wrong with reaching this host from outside.
type NATProblem int

// Problems found by Problem.
const (
	NATOK NATProblem = iota
	// NATVPN: the router's external address is a public one, but not the one
	// the internet sees us at; traffic leaves through a VPN or a second NAT.
	NATVPN
	// NATCGNAT: the router's own external address is a private or shared one,
	// so the provider (or another router) shares one address between several
	// customers and nobody outside can reach the port.
	NATCGNAT
)

// externalPrivate reports an address that cannot be reached from the internet:
// private, shared address space (100.64.0.0/10, RFC 6598), loopback, link-local.
func externalPrivate(a netip.Addr) bool {
	a = a.Unmap()
	return a.IsPrivate() || a.IsLoopback() || a.IsLinkLocalUnicast() || a.IsUnspecified() ||
		netip.MustParsePrefix("100.64.0.0/10").Contains(a)
}

// Problem looks at the mapped address and what STUN sees. A private or shared
// router address is CGNAT whatever STUN says (a VPN does not change what the
// router reports); a public one that differs from the STUN address is a VPN
// (or a second NAT) and gets the VPN advice, which is the check that existed
// before (VPNSuspected).
func (n NetworkStatus) Problem() NATProblem {
	if n.PortMap != PortMapMapped || !n.PortMapAddr.IsValid() {
		return NATOK
	}
	switch {
	case externalPrivate(n.PortMapAddr.Addr()):
		return NATCGNAT
	case n.VPNSuspected():
		return NATVPN
	}
	return NATOK
}

// CGNATSuspected reports the NATCGNAT case.
func (n NetworkStatus) CGNATSuspected() bool { return n.Problem() == NATCGNAT }

// VPNSuspected reports that the router's external address differs from the
// address STUN sees: traffic leaves through a VPN (or a second NAT), so
// replies would come from an address the clients reject.
func (n NetworkStatus) VPNSuspected() bool {
	return n.PortMap == PortMapMapped && n.PortMapAddr.IsValid() && n.STUNAddr.IsValid() &&
		!externalPrivate(n.PortMapAddr.Addr()) &&
		n.PortMapAddr.Addr().Unmap() != n.STUNAddr.Addr().Unmap()
}
