//go:build smoke

package engine

import (
	"testing"
	"time"

	"squadvoice/internal/relay/relaytest"
	"squadvoice/internal/share"
)

// The smoke tests of the engine (docs/13-testing.md, tier 3): real sockets over
// loopback, the product's timings, fake audio. They prove that the engine works
// on the operating system's network; everything else is tested on virtual time.

// One host, one guest, voice both ways.
func TestSmokeVoice(t *testing.T) {
	a := newNode(t, "Alice", nil)
	b := newNode(t, "Bob", nil)
	room(t, a, b)
	hears(t, b, a, "Bob hears Alice")
	hears(t, a, b, "Alice hears Bob")
}

// A room on a relay: claim, host, invite, approve, talk.
func TestSmokeRelayRoom(t *testing.T) {
	r := newRelay(t, relaytest.Options{Product: true})
	host := newNode(t, "Alice", nil)
	bob := newNode(t, "Bob", nil)
	claimAndHost(t, r, host)
	joinRelay(t, host, bob, true)
	waitFor(t, "roster", func() bool { return len(host.e.Snapshot().Users) == 2 && len(bob.e.Snapshot().Users) == 2 })
	hears(t, bob, host, "Bob hears Alice")
	hears(t, host, bob, "Alice hears Bob")
}

// A screen share with the real H.264 codec, whose packets are the large ones.
func TestSmokeShare(t *testing.T) {
	requireVideo(t)
	alice := newShareNode(t, "Alice", nil)
	bob := newShareNode(t, "Bob", nil)
	room(t, alice, bob)
	waitCaps(t, bob)
	if err := bob.e.StartShare("s1", "auto", true); err != nil {
		t.Fatal(err)
	}
	bobID := alice.uid("Bob")
	if err := alice.e.Watch(bobID, true); err != nil {
		t.Fatal(err)
	}
	waitWithin(t, 30*time.Second, "pictures", func() bool {
		_, st, _ := alice.e.VideoFrame(bobID)
		return st.State == share.ViewerLive && st.Frames > 30
	})
}
