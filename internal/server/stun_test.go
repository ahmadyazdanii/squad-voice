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
	t.Parallel()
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
	srv, err := Start(Config{
		Identity: kp(t), HostSign: bytes32(1), Members: mem, Listen4: "127.0.0.1:0", DisableIPv6: true, Timings: srvTimings(),
		NAT: NATConfig{DisableUPnP: true, STUNServers: []string{fake.LocalAddr().String()}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Stop()
	eventually(t, 10*time.Second, "stun result", func() bool { return srv.Status().STUNAddr.IsValid() })
	st := srv.Status()
	if st.STUNAddr != public || len(st.Candidates) == 0 || st.Candidates[0] != public {
		t.Fatalf("status %+v", st)
	}
	if st.UPnP != UPnPDisabled {
		t.Fatal("upnp should be disabled")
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
}

func TestVPNSuspected(t *testing.T) {
	a, b := netip.MustParseAddrPort("203.0.113.1:7788"), netip.MustParseAddrPort("198.51.100.2:7788")
	cases := []struct {
		n    NetworkStatus
		want bool
	}{
		{NetworkStatus{UPnP: UPnPMapped, UPnPAddr: a, STUNAddr: b}, true},
		{NetworkStatus{UPnP: UPnPMapped, UPnPAddr: a, STUNAddr: netip.MustParseAddrPort("203.0.113.1:9999")}, false}, // same IP, other port
		{NetworkStatus{UPnP: UPnPMapped, UPnPAddr: a}, false},
		{NetworkStatus{UPnP: UPnPMapped, STUNAddr: b}, false},
		{NetworkStatus{UPnP: UPnPFailed, UPnPAddr: a, STUNAddr: b}, false},
		{NetworkStatus{}, false},
	}
	for i, c := range cases {
		if got := c.n.VPNSuspected(); got != c.want {
			t.Errorf("case %d: %v", i, got)
		}
	}
}
