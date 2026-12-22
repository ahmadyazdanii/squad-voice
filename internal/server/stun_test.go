package server

import (
	"encoding/binary"
	"net/netip"
	"testing"
	"time"

	"squadvoice/internal/members"
)

// The server must learn its public address over its own socket, and accept
// the response only from the queried address.
func TestSTUNOverServerSocket(t *testing.T) {
	bubble(t, func(t *testing.T) {
		fake := rawSocket(t)
		decoy := rawSocket(t)
		public := netip.MustParseAddrPort("203.0.113.9:5555")
		go func() {
			buf := make([]byte, 100)
			n, from, err := fake.ReadFromUDPAddrPort(buf)
			if err != nil || n != 20 {
				return
			}
			resp := func(addr netip.AddrPort) []byte {
				ip := addr.Addr().As4()
				port := addr.Port() ^ 0x2112
				for i, m := range []byte{0x21, 0x12, 0xA4, 0x42} {
					ip[i] ^= m
				}
				val := append([]byte{0, 1, byte(port >> 8), byte(port)}, ip[:]...)
				r := binary.BigEndian.AppendUint16(nil, 0x0101)
				r = binary.BigEndian.AppendUint16(r, uint16(4+len(val)))
				r = binary.BigEndian.AppendUint32(r, 0x2112A442)
				r = append(r, buf[8:20]...)
				r = binary.BigEndian.AppendUint16(r, 0x0020)
				r = binary.BigEndian.AppendUint16(r, uint16(len(val)))
				return append(r, val...)
			}
			// a forged answer from the wrong address comes first
			decoy.WriteToUDPAddrPort(resp(netip.MustParseAddrPort("198.51.100.66:1")), from)
			time.Sleep(50 * time.Millisecond)
			fake.WriteToUDPAddrPort(resp(public), from)
		}()
		mem, _ := members.Open("")
		srv, err := startServer(t, Config{
			Identity: kp(t), HostSign: bytes32(1), Members: mem, Listen4: "127.0.0.1:0", DisableIPv6: true, Timings: srvTimings(),
			NAT: NATConfig{STUNServers: []string{fake.addr.String()}},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer srv.Stop()
		settle() // the forged answer from the decoy has arrived, the real one has not been sent
		if srv.Status().STUNAddr.IsValid() {
			t.Fatalf("a forged answer from another address was accepted: %v", srv.Status().STUNAddr)
		}
		advanceUntil(t, 5*time.Second, 10*time.Millisecond, "stun result", func() bool { return srv.Status().STUNAddr.IsValid() })
		st := srv.Status()
		if st.STUNAddr != public || len(st.Candidates) == 0 || st.Candidates[0] != public {
			t.Fatalf("status %+v", st)
		}
		if st.PortMap != PortMapNotAsked {
			t.Fatal("port mapping should be not asked")
		}
		for _, c := range st.Candidates {
			if c.Addr().IsLoopback() || c.Addr().IsLinkLocalUnicast() || c.Addr().IsUnspecified() {
				t.Fatalf("bad candidate %v", c)
			}
		}
		if len(st.Candidates) > 8 {
			t.Fatal("too many candidates")
		}
		if _, _, err := srv.CreateInvite(invOpts()); err != nil {
			t.Fatal(err)
		}
	})
}

func TestVPNSuspected(t *testing.T) {
	a, b := netip.MustParseAddrPort("203.0.113.1:7788"), netip.MustParseAddrPort("198.51.100.2:7788")
	cases := []struct {
		n    NetworkStatus
		want bool
	}{
		{NetworkStatus{PortMap: PortMapMapped, PortMapAddr: a, STUNAddr: b}, true},
		{NetworkStatus{PortMap: PortMapMapped, PortMapAddr: a, STUNAddr: netip.MustParseAddrPort("203.0.113.1:9999")}, false}, // same IP, other port
		{NetworkStatus{PortMap: PortMapMapped, PortMapAddr: a}, false},
		{NetworkStatus{PortMap: PortMapMapped, STUNAddr: b}, false},
		{NetworkStatus{PortMap: PortMapFailed, PortMapAddr: a, STUNAddr: b}, false},
		{NetworkStatus{}, false},
	}
	for i, c := range cases {
		if got := c.n.VPNSuspected(); got != c.want {
			t.Errorf("case %d: %v", i, got)
		}
	}
}

func TestNATProblem(t *testing.T) {
	ap := netip.MustParseAddrPort
	pub, other := ap("203.0.113.1:7788"), ap("198.51.100.2:7788")
	cases := []struct {
		name string
		n    NetworkStatus
		want NATProblem
	}{
		{"public, same as STUN", NetworkStatus{PortMap: PortMapMapped, PortMapAddr: pub, STUNAddr: ap("203.0.113.1:5")}, NATOK},
		{"public, STUN unknown", NetworkStatus{PortMap: PortMapMapped, PortMapAddr: pub}, NATOK},
		{"public, differs from STUN", NetworkStatus{PortMap: PortMapMapped, PortMapAddr: pub, STUNAddr: other}, NATVPN},
		{"shared address space", NetworkStatus{PortMap: PortMapMapped, PortMapAddr: ap("100.64.1.2:7788"), STUNAddr: other}, NATCGNAT},
		{"shared address space, top of range", NetworkStatus{PortMap: PortMapMapped, PortMapAddr: ap("100.127.255.254:1")}, NATCGNAT},
		{"just outside shared space", NetworkStatus{PortMap: PortMapMapped, PortMapAddr: ap("100.128.0.1:1")}, NATOK},
		{"private 10/8", NetworkStatus{PortMap: PortMapMapped, PortMapAddr: ap("10.1.2.3:1"), STUNAddr: other}, NATCGNAT},
		{"private 192.168, no STUN", NetworkStatus{PortMap: PortMapMapped, PortMapAddr: ap("192.168.0.9:1")}, NATCGNAT},
		{"private 172.16", NetworkStatus{PortMap: PortMapMapped, PortMapAddr: ap("172.20.0.9:1"), STUNAddr: pub}, NATCGNAT},
		{"link-local", NetworkStatus{PortMap: PortMapMapped, PortMapAddr: ap("169.254.1.1:1")}, NATCGNAT},
		{"not mapped", NetworkStatus{PortMap: PortMapFailed, PortMapAddr: ap("10.1.2.3:1")}, NATOK},
		{"lost", NetworkStatus{PortMap: PortMapLost, PortMapAddr: pub, STUNAddr: other}, NATOK},
		{"nothing", NetworkStatus{}, NATOK},
	}
	for _, c := range cases {
		if got := c.n.Problem(); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
		if got := c.n.CGNATSuspected(); got != (c.want == NATCGNAT) {
			t.Errorf("%s: CGNATSuspected %v", c.name, got)
		}
	}
}
