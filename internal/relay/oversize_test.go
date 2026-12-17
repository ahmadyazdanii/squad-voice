package relay_test

import (
	"net"
	"testing"
	"time"

	"squadvoice/internal/relay/relaytest"
	"squadvoice/internal/relayctl"
)

// A stranger who finds the port of an owner's or member's relay session and
// sends datagrams bigger than its read buffer must not end the session or stop
// the relay's answers. On Windows such a datagram used to fail the read, and a
// failed read ended the session.
func TestOversizedDatagramsDoNotEndARelaySession(t *testing.T) {
	g := newRig(t, relaytest.Options{})
	flood := func(c *relayctl.Conn, size int) {
		s, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		b := make([]byte, size)
		b[0] = 0x10
		to := c.TestLocalAddr()
		start := time.Now()
		for n := 0; time.Since(start) < time.Second; {
			if want := int(time.Since(start).Seconds() * 2000); n < want {
				if _, err := s.WriteToUDPAddrPort(b, to); err != nil {
					t.Fatal(err)
				}
				n++
				continue
			}
			time.Sleep(time.Millisecond)
		}
	}
	for _, size := range []int{1501, 9000} {
		flood(g.oc, size)
		select {
		case <-g.oc.Done():
			t.Fatalf("size %d: the owner's session ended: %v", size, g.oc.Err())
		default:
		}
		// The relay still answers the owner: a control message is acknowledged.
		g.pushRules(uint32(size), 0, 0, 0, false)
	}
}
