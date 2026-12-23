package nat

import (
	"context"
	"net/netip"
	"testing"
	"testing/synctest"

	"squadvoice/internal/memnet"
)

// A datagram from the gateway's own address that is larger than any answer is
// dropped by the checks and does not end the exchange. (The read error Windows
// gave for one is the job of TestSmokeExchangeIgnoresOversizedDatagram.)
func TestExchangeIgnoresOversizedDatagram(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		host := memnet.New(1).Host(netip.MustParseAddr("10.0.0.1"))
		gw, err := host.Listen("udp4", netip.MustParseAddrPort("127.0.0.1:0"))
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
		ap := gw.LocalAddrPort()
		g := Gateway{Addr: ap.Addr(), Port: ap.Port(), Local: netip.MustParseAddr("127.0.0.1"), Network: host}
		got, err := exchange(context.Background(), g, (Timing{}).norm(), []byte{1}, func(b []byte) bool { return len(b) == 2 })
		if err != nil || len(got) != 2 {
			t.Fatalf("exchange: %v %v", got, err)
		}
	})
}
