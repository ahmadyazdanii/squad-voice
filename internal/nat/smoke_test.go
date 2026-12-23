//go:build smoke

package nat

import (
	"context"
	"net"
	"net/netip"
	"testing"
	"time"
)

// A datagram from the gateway's own address that is larger than the read
// buffer used to fail the read (WSAEMSGSIZE on Windows) and with it the whole
// exchange. It is an ordinary datagram that the checks drop. Real sockets on
// loopback: only the operating system gives that error.
func TestSmokeExchangeIgnoresOversizedDatagram(t *testing.T) {
	gw, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer gw.Close()
	go func() {
		buf := make([]byte, 2000)
		for {
			_, from, err := gw.ReadFromUDPAddrPort(buf)
			if err != nil {
				return
			}
			gw.WriteToUDPAddrPort(make([]byte, 3000), from)
			gw.WriteToUDPAddrPort([]byte{0xAB, 0xCD}, from)
		}
	}()
	ap := gw.LocalAddr().(*net.UDPAddr).AddrPort()
	g := Gateway{Addr: ap.Addr(), Port: ap.Port(), Local: netip.MustParseAddr("127.0.0.1")}
	tm := (Timing{}).norm()
	tm.UDPFirst = 2 * time.Second // generous: a loaded machine answers late
	got, err := exchange(context.Background(), g, tm, []byte{1}, func(b []byte) bool { return len(b) == 2 })
	if err != nil || len(got) != 2 {
		t.Fatalf("exchange: %v %v", got, err)
	}
}
