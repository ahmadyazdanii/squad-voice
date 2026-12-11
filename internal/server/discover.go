package server

import (
	"context"
	"net/netip"
	"sync"
	"time"

	"squadvoice/internal/nat"
)

// UPnPState is the outcome of the UPnP port mapping attempt.
type UPnPState int

// UPnP states.
const (
	UPnPDisabled UPnPState = iota
	UPnPSearching
	UPnPMapped
	UPnPFailed
)

// NetworkStatus describes how the host can be reached.
type NetworkStatus struct {
	UPnP       UPnPState
	UPnPError  string
	UPnPAddr   netip.AddrPort // external address when mapped
	STUNAddr   netip.AddrPort // public address seen by a STUN server
	Listen     []netip.AddrPort
	Candidates []netip.AddrPort // what new invites will contain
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
	manual, lan, vpn, v6, upnp, stun []netip.AddrPort
}

func (s *Server) publish(src *addrSources, mutate func(*NetworkStatus)) {
	s.netMu.Lock()
	if mutate != nil {
		mutate(&s.netSt)
	}
	s.netSt.Candidates = nat.Prioritize(nat.Sources{
		STUN: src.stun, UPnP: src.upnp, Manual: src.manual, LAN: src.lan, VPN: src.vpn, IPv6: src.v6,
	})
	s.netMu.Unlock()
	s.notify()
}

// discover runs in the background so that hosting never waits for a router.
func (s *Server) discover(ctx context.Context) {
	port := s.addr4.Port()
	src := &addrSources{}
	var srcMu sync.Mutex // guards src; netMu guards the published status

	if s.cfg.Candidates != nil {
		return
	}
	if m := s.cfg.NAT.ManualAddr; m != "" {
		if ap, err := netip.ParseAddrPort(m); err == nil {
			src.manual = []netip.AddrPort{ap}
		} else if a, err := netip.ParseAddr(m); err == nil {
			src.manual = []netip.AddrPort{netip.AddrPortFrom(a, port)}
		}
	}
	src.lan, src.vpn, src.v6 = nat.Local(nat.SystemInterfaces(), port)
	s.publish(src, func(st *NetworkStatus) {
		if !s.cfg.NAT.DisableUPnP {
			st.UPnP = UPnPSearching
		}
	})

	var wg sync.WaitGroup
	if !s.cfg.NAT.DisableUPnP {
		wg.Add(1)
		go func() {
			defer wg.Done()
			m, err := nat.MapUDP(ctx, port, "SquadVoice")
			srcMu.Lock()
			defer srcMu.Unlock()
			if err != nil {
				s.log.Info("upnp mapping failed", "err", err)
				s.publish(src, func(st *NetworkStatus) { st.UPnP, st.UPnPError = UPnPFailed, err.Error() })
				return
			}
			ext := netip.AddrPortFrom(m.ExternalIP, m.ExternalPort)
			s.netMu.Lock()
			s.mapper = m
			s.netMu.Unlock()
			src.upnp = []netip.AddrPort{ext}
			s.publish(src, func(st *NetworkStatus) { st.UPnP, st.UPnPAddr = UPnPMapped, ext })
		}()
	}
	if !s.cfg.NAT.DisableSTUN {
		wg.Add(1)
		go func() {
			defer wg.Done()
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
						srcMu.Lock()
						src.stun = []netip.AddrPort{pub}
						s.publish(src, func(st *NetworkStatus) { st.STUNAddr = pub })
						srcMu.Unlock()
						return
					}
				}
				cancel()
				if ctx.Err() != nil {
					return
				}
			}
		}()
	}
	wg.Wait()
}

// VPNSuspected reports that the router's external address differs from the
// address STUN sees: traffic leaves through a VPN (or a second NAT), so
// replies would come from an address the clients reject.
func (n NetworkStatus) VPNSuspected() bool {
	return n.UPnP == UPnPMapped && n.UPnPAddr.IsValid() && n.STUNAddr.IsValid() &&
		n.UPnPAddr.Addr().Unmap() != n.STUNAddr.Addr().Unmap()
}
