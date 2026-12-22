//go:build smoke

package server

import (
	"testing"
	"time"

	"squadvoice/internal/client"
	"squadvoice/internal/proto"
)

// Real-socket smoke tests (go test -tags smoke ./internal/server; CI runs them in
// their own job, never in parallel). They prove what memnet cannot: the operating
// system's UDP stack under the real server and client with the product's
// timings (loopback, socket buffers, the real clock). Waits are real and
// generous; nothing here asserts a time.

// A guest joins by invite, is admitted, and voice goes both ways over real
// loopback sockets.
func TestSmokeHandshakeAdmissionAndVoice(t *testing.T) {
	h := newHost(t, hostOpts{})
	a := newPeer(t, "Alice")
	h.join(t, a, false)
	uid, hostUID := a.Status().UserID, h.cli.Status().UserID

	opus := make([]byte, 100)
	for i := 0; i < 30; i++ {
		if err := a.SendVoice(uint16(i), 0, opus); err != nil {
			t.Fatal(err)
		}
		if err := h.cli.SendVoice(uint16(i), 0, opus); err != nil {
			t.Fatal(err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	eventuallyReal(t, "the host hears Alice", func() bool { return h.voiceFrom(uid) >= 25 })
	eventuallyReal(t, "Alice hears the host", func() bool { return a.got(hostUID) >= 25 })
	if a.State() != client.StateConnected {
		t.Fatal("session dropped")
	}
}

// A leaving guest is removed at once, and the room still works for the next.
func TestSmokeLeaveAndRejoin(t *testing.T) {
	h := newHost(t, hostOpts{})
	a := newPeer(t, "Alice")
	h.join(t, a, true)
	a.Close()
	eventuallyReal(t, "Alice gone", func() bool { return len(h.srv.Users()) == 1 })
	b := newPeerKey(t, "Alice", a.key)
	if err := b.ConnectRoom(h.room()); err != nil {
		t.Fatal(err)
	}
	eventuallyReal(t, "Alice back by room, without approval", func() bool { return b.State() == client.StateConnected })
	if len(h.srv.Pending()) != 0 {
		t.Fatal("a remembered member waited")
	}
	_ = proto.Version
}
