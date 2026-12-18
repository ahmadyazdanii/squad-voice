package relay_test

import (
	"net/netip"
	"testing"
	"time"

	"squadvoice/internal/relay/relaytest"
)

// A stranger who finds the port of an owner's or member's relay session and
// sends datagrams bigger than its read buffer must not end the session or stop
// the relay's answers. On Windows such a datagram used to fail the read, and a
// failed read ended the session. (The operating system's side of this, with real
// sockets, is in smoke_test.go; here the session code is given the datagrams.)
func TestOversizedDatagramsDoNotEndARelaySession(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newRig(t, relaytest.Options{})
		p := newProbe(t, g, strangerHost)
		// the owner's session socket: its host and its port
		to := netip.AddrPortFrom(g.r.DeviceHost(g.owner.Device).IP(), g.oc.TestLocalAddr().Port())
		flood := func(size int) {
			b := make([]byte, size)
			b[0] = 0x10
			// 2000 datagrams in one second of virtual time
			for n := 0; n < 2000; n++ {
				if _, err := p.sock.WriteToUDPAddrPort(b, to); err != nil {
					t.Fatal(err)
				}
				if n%2 == 1 {
					time.Sleep(time.Millisecond)
				}
			}
		}
		for _, size := range []int{1501, 9000} {
			flood(size)
			if done(g.oc.Done()) {
				t.Fatalf("size %d: the owner's session ended: %v", size, g.oc.Err())
			}
			// The relay still answers the owner: a control message is acknowledged.
			g.pushRules(uint32(size), 0, 0, 0, false)
		}
	})
}
