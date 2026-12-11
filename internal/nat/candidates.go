package nat

import (
	"net"
	"net/netip"
	"strings"
)

// MaxCandidates is the invite limit.
const MaxCandidates = 8

// Iface is a network adapter reduced to what candidate selection needs.
type Iface struct {
	Name  string
	Up    bool
	Addrs []netip.Prefix
}

// SystemInterfaces lists the machine's adapters.
func SystemInterfaces() []Iface {
	nis, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var out []Iface
	for _, ni := range nis {
		f := Iface{Name: ni.Name, Up: ni.Flags&net.FlagUp != 0 && ni.Flags&net.FlagLoopback == 0}
		addrs, err := ni.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			if p, err := netip.ParsePrefix(a.String()); err == nil {
				f.Addrs = append(f.Addrs, p)
			}
		}
		out = append(out, f)
	}
	return out
}

var vpnNames = []string{"radmin", "hamachi", "tailscale", "zerotier"}
var virtualNames = []string{"vethernet", "vmware", "virtualbox", "vbox", "wsl", "docker", "hyper-v", "loopback", "pseudo", "teredo", "isatap", "6to4"}

func hasAny(name string, subs []string) bool {
	n := strings.ToLower(name)
	for _, s := range subs {
		if strings.Contains(n, s) {
			return true
		}
	}
	return false
}

// usable reports whether a is a candidate-worthy address: not loopback,
// link-local, unspecified, or multicast.
func usable(a netip.Addr) bool {
	return a.IsValid() && !a.IsLoopback() && !a.IsLinkLocalUnicast() && !a.IsLinkLocalMulticast() &&
		!a.IsUnspecified() && !a.IsMulticast() && a.Zone() == ""
}

var (
	radmin    = netip.MustParsePrefix("26.0.0.0/8")
	hamachi   = netip.MustParsePrefix("25.0.0.0/8")
	tailscale = netip.MustParsePrefix("100.64.0.0/10")
)

// Local returns LAN IPv4, VPN adapter, and global IPv6 addresses (in that
// priority order) paired with port.
func Local(ifaces []Iface, port uint16) (lan, vpn, v6 []netip.AddrPort) {
	for _, f := range ifaces {
		if !f.Up || hasAny(f.Name, virtualNames) {
			continue
		}
		isVPN := hasAny(f.Name, vpnNames)
		for _, p := range f.Addrs {
			a := p.Addr().Unmap()
			if !usable(a) {
				continue
			}
			ap := netip.AddrPortFrom(a, port)
			switch {
			case a.Is4() && (isVPN || radmin.Contains(a) || hamachi.Contains(a) || tailscale.Contains(a)):
				vpn = append(vpn, ap)
			case a.Is4():
				lan = append(lan, ap)
			case a.Is6() && isVPN && a.IsGlobalUnicast():
				vpn = append(vpn, ap)
			case a.Is6() && a.IsGlobalUnicast() && !a.IsPrivate():
				v6 = append(v6, ap)
			}
		}
	}
	return lan, vpn, v6
}

// Sources are the address groups in priority order.
type Sources struct {
	STUN   []netip.AddrPort
	UPnP   []netip.AddrPort
	Manual []netip.AddrPort
	LAN    []netip.AddrPort
	VPN    []netip.AddrPort
	IPv6   []netip.AddrPort
}

// Prioritize merges the groups in spec order, drops unusable and duplicate
// entries (4-in-6 forms are unmapped), and caps the result at MaxCandidates.
func Prioritize(s Sources) []netip.AddrPort {
	seen := map[netip.AddrPort]bool{}
	var out []netip.AddrPort
	for _, g := range [][]netip.AddrPort{s.STUN, s.UPnP, s.Manual, s.LAN, s.VPN, s.IPv6} {
		for _, ap := range g {
			ap = netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port())
			if !usable(ap.Addr()) || ap.Port() == 0 || seen[ap] {
				continue
			}
			seen[ap] = true
			out = append(out, ap)
			if len(out) == MaxCandidates {
				return out
			}
		}
	}
	return out
}
