package server

import (
	"net/netip"
	"testing"
	"testing/synctest"
	"time"

	"squadvoice/internal/client"
	"squadvoice/internal/memnet"
)

// TestHandshakeInBubble runs the real server and two real clients over the
// in-memory network inside a synctest bubble, with the product's default
// timings: no real socket, no wall-clock wait.
func TestHandshakeInBubble(t *testing.T) {
	realStart := time.Now()
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		net := memnet.New(1)
		guestNet := net.Host(netip.MustParseAddr("10.0.0.2"))
		var lastGuestDatagram time.Time
		net.Observe(func(d memnet.Datagram) {
			if d.From.Addr() == guestNet.IP() && !d.Dropped {
				lastGuestDatagram = d.At
			}
		})

		product := func(tm *Timings) { *tm = Timings{} }
		h := newHost(t, hostOpts{
			nw: net, listen: "10.0.0.1:7788", tm: product,
			cliTm: func(tm *client.Timings) { *tm = client.Timings{} },
		})
		g := newPeerNet(t, "Guest", kp(t), func(tm *client.Timings) { *tm = client.Timings{} }, guestNet)
		h.join(t, g, false)
		if h.srv.tm.SilenceTimeout != 10*time.Second {
			t.Fatalf("not the product timings: %+v", h.srv.tm)
		}
		hostUID, guestUID := uint8(h.hostUID.Load()), g.Status().UserID

		// Voice both ways.
		opus := make([]byte, 60)
		for i := 0; i < 20; i++ {
			if err := g.SendVoice(uint16(i), 0, opus); err != nil {
				t.Fatal(err)
			}
			if err := h.cli.SendVoice(uint16(i), 0, opus); err != nil {
				t.Fatal(err)
			}
			time.Sleep(20 * time.Millisecond)
		}
		synctest.Wait()
		if n := h.voiceFrom(guestUID); n == 0 {
			t.Fatal("the host's client heard nothing from the guest")
		}
		if n := g.got(hostUID); n == 0 {
			t.Fatal("the guest heard nothing from the host")
		}
		if len(h.srv.Users()) != 2 {
			t.Fatalf("users: %+v", h.srv.Users())
		}

		// The guest goes silent: its socket closes without a goodbye.
		g.CloseWithoutBye()
		silentSince := lastGuestDatagram
		for len(h.srv.Users()) != 1 {
			time.Sleep(10 * time.Millisecond)
			if time.Since(silentSince) > time.Minute {
				t.Fatal("the server never expired the silent guest")
			}
		}
		gone := time.Now().Sub(silentSince)
		// Expiry is checked every Tick, and fires when the silence is longer than the timeout.
		if gone < h.srv.tm.SilenceTimeout || gone > h.srv.tm.SilenceTimeout+h.srv.tm.Tick+10*time.Millisecond {
			t.Fatalf("guest expired %v after its last datagram, want %v (+ at most one %v tick)", gone, h.srv.tm.SilenceTimeout, h.srv.tm.Tick)
		}
		t.Logf("expired %v after the last datagram (timeout %v, tick %v); virtual test time %v", gone, h.srv.tm.SilenceTimeout, h.srv.tm.Tick, time.Since(start))
	})
	if d := time.Since(realStart); d > time.Second {
		t.Fatalf("took %v of real time", d)
	}
}
