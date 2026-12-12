package udpsock

import (
	"net"
	"net/netip"
	"testing"
	"time"
)

// An ICMP port-unreachable (provoked by sending to a closed port) must not
// break later reads on the socket.
func TestReadSurvivesICMPUnreachable(t *testing.T) {
	loop := netip.MustParseAddrPort("127.0.0.1:0")
	s, err := Listen("udp4", loop)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	dead, _ := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	deadAddr := dead.LocalAddr().(*net.UDPAddr).AddrPort()
	dead.Close()

	for i := 0; i < 5; i++ {
		s.WriteToUDPAddrPort([]byte("x"), deadAddr)
	}
	time.Sleep(slow(100 * time.Millisecond)) // let the ICMP error arrive

	peer, _ := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	defer peer.Close()
	peer.WriteToUDPAddrPort([]byte("hello"), s.LocalAddr().(*net.UDPAddr).AddrPort())
	s.SetReadDeadline(time.Now().Add(slow(2 * time.Second)))
	buf := make([]byte, 100)
	n, _, err := s.ReadFromUDPAddrPort(buf)
	if err != nil || string(buf[:n]) != "hello" {
		t.Fatalf("read after ICMP error: %v %q", err, buf[:n])
	}
}
