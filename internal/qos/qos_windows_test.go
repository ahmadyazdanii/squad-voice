//go:build windows

package qos

import (
	"net/netip"
	"os"
	"syscall"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"

	"squadvoice/internal/udpsock"
)

// gatewayV4 returns the IPv4 default gateway of the first adapter that is up.
func gatewayV4() (netip.Addr, bool) {
	var size uint32 = 15000
	for try := 0; try < 3; try++ {
		buf := make([]byte, size)
		aa := (*windows.IpAdapterAddresses)(unsafe.Pointer(&buf[0]))
		err := windows.GetAdaptersAddresses(windows.AF_INET, windows.GAA_FLAG_INCLUDE_GATEWAYS, 0, aa, &size)
		if err == windows.ERROR_BUFFER_OVERFLOW {
			continue
		}
		if err != nil {
			return netip.Addr{}, false
		}
		for a := aa; a != nil; a = a.Next {
			if a.OperStatus != windows.IfOperStatusUp {
				continue
			}
			for g := a.FirstGatewayAddress; g != nil; g = g.Next {
				sa := g.Address.Sockaddr
				if sa == nil || sa.Addr.Family != windows.AF_INET {
					continue
				}
				ip := (*syscall.RawSockaddrInet4)(unsafe.Pointer(sa)).Addr
				return netip.AddrFrom4(ip), true
			}
		}
		break
	}
	return netip.Addr{}, false
}

// TestFlowAddRemoveSmoke adds and removes a voice flow for a real UDP socket
// towards the local gateway, without sending any traffic, and reports what
// Windows said. It needs the real network, so it only runs with
// SQUADVOICE_NET=1. qWave failing (service off, no policy, no gateway) is a
// result, not a test failure: the product treats it as "no marking".
func TestFlowAddRemoveSmoke(t *testing.T) {
	if os.Getenv("SQUADVOICE_NET") != "1" {
		t.Skip("set SQUADVOICE_NET=1 to run against the real network stack")
	}
	gw, ok := gatewayV4()
	if !ok {
		t.Skip("no IPv4 default gateway found")
	}
	conn, err := udpsock.Listen("udp4", netip.MustParseAddrPort("0.0.0.0:0"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	dest := netip.AddrPortFrom(gw, 7788)
	m := New()
	defer m.Close()
	f, err := m.Add(conn, dest)
	if err != nil {
		t.Logf("RESULT: QOSAddSocketToFlow to gateway %v failed: %v (win32 error %d)", gw, err, ErrorCode(err))
		return
	}
	t.Logf("RESULT: flow %d added for socket %v -> %v (voice, non-adaptive), no traffic sent", f.id, conn.LocalAddr(), f.Dest())
	f.Close()
	t.Logf("RESULT: flow %d removed", f.id)
	// a second add after removal works the same, and loopback is skipped
	if f2, err := m.Add(conn, dest); err != nil {
		t.Errorf("second add failed: %v", err)
	} else {
		f2.Close()
	}
	if _, err := m.Add(conn, netip.MustParseAddrPort("127.0.0.1:7788")); err != ErrSkipped {
		t.Errorf("loopback: %v", err)
	}
}

func TestSkip(t *testing.T) {
	for _, c := range []struct {
		a    string
		want bool
	}{{"127.0.0.1:1", true}, {"[::1]:1", true}, {"0.0.0.0:1", true}, {"[::ffff:127.0.0.1]:1", true}, {"192.168.1.5:1", false}, {"[2001:db8::1]:1", false}} {
		if got := Skip(netip.MustParseAddrPort(c.a)); got != c.want {
			t.Errorf("Skip(%s) = %v", c.a, got)
		}
	}
	if Skip(netip.AddrPort{}) != true {
		t.Error("zero address")
	}
}
