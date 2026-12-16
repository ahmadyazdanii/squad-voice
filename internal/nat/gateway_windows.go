package nat

import (
	"net"
	"net/netip"
	"unsafe"

	"golang.org/x/sys/windows"
)

// SystemGateway finds the default gateway on Windows through the adapter list
// (iphlpapi). The local address is the one the system would use to reach the
// internet; finding it sends nothing (connecting a UDP socket only picks a
// route).
func SystemGateway() (Gateway, error) {
	local, err := outboundLocal()
	if err != nil {
		return Gateway{}, ErrNoDefaultGateway
	}
	size := uint32(15000)
	var buf []byte
	for range 3 {
		buf = make([]byte, size)
		err = windows.GetAdaptersAddresses(windows.AF_INET, windows.GAA_FLAG_INCLUDE_GATEWAYS|windows.GAA_FLAG_SKIP_ANYCAST|windows.GAA_FLAG_SKIP_MULTICAST|windows.GAA_FLAG_SKIP_DNS_SERVER,
			0, (*windows.IpAdapterAddresses)(unsafe.Pointer(&buf[0])), &size)
		if err != windows.ERROR_BUFFER_OVERFLOW {
			break
		}
	}
	if err != nil {
		return Gateway{}, err
	}
	for aa := (*windows.IpAdapterAddresses)(unsafe.Pointer(&buf[0])); aa != nil; aa = aa.Next {
		has := false
		for ua := aa.FirstUnicastAddress; ua != nil; ua = ua.Next {
			if ip, ok := sockaddrAddr(ua.Address); ok && ip == local {
				has = true
			}
		}
		if !has {
			continue
		}
		for ga := aa.FirstGatewayAddress; ga != nil; ga = ga.Next {
			if gw, ok := sockaddrAddr(ga.Address); ok && gw.Is4() {
				return Gateway{Addr: gw, Local: local}, nil
			}
		}
	}
	return Gateway{}, ErrNoDefaultGateway
}

func sockaddrAddr(sa windows.SocketAddress) (netip.Addr, bool) {
	if sa.Sockaddr == nil || sa.SockaddrLength < 8 {
		return netip.Addr{}, false
	}
	raw := (*windows.RawSockaddrAny)(unsafe.Pointer(sa.Sockaddr))
	if raw.Addr.Family != windows.AF_INET {
		return netip.Addr{}, false
	}
	p := (*windows.RawSockaddrInet4)(unsafe.Pointer(raw))
	return netip.AddrFrom4(p.Addr), true
}

func outboundLocal() (netip.Addr, error) {
	c, err := net.DialUDP("udp4", nil, &net.UDPAddr{IP: net.IPv4(192, 0, 2, 1), Port: 9})
	if err != nil {
		return netip.Addr{}, err
	}
	defer c.Close()
	ap, ok := netip.AddrFromSlice(c.LocalAddr().(*net.UDPAddr).IP)
	if !ok {
		return netip.Addr{}, ErrNoDefaultGateway
	}
	return ap.Unmap(), nil
}
