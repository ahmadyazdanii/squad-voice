package relay_test

import (
	"testing"
	"testing/synctest"
	"time"

	"squadvoice/internal/memnet"
	"squadvoice/internal/relay/relaytest"
)

// TestRoomStaysOpenWhenOwnerLeavesInBubble: the relay, the owner and a guest
// run over the in-memory network on virtual time, with the product's timers.
func TestRoomStaysOpenWhenOwnerLeavesInBubble(t *testing.T) {
	realStart := time.Now()
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		g := newRig(t, relaytest.Options{Net: memnet.New(1), Watch: time.Hour, StatusEvery: time.Hour}) // claim by the owner
		guest := relaytest.NewDevice(t)
		gc, _ := g.joinOnce(guest) // invite, approval, admission
		if m := g.r.Srv().RelayInfo().Members; m != 2 {
			t.Fatalf("members = %d, want owner and guest", m)
		}

		g.ownerAway()
		// Far longer than the product silence timeout: the guest's pings keep it.
		time.Sleep(90 * time.Second)
		select {
		case <-gc.Done():
			t.Fatal("the guest was removed when the owner left")
		default:
		}
		info := g.r.Srv().RelayInfo()
		if info.Members != 1 || info.OwnerHere {
			t.Fatalf("relay info after the owner left: %+v", info)
		}
		t.Logf("virtual time %v", time.Since(start))
	})
	if d := time.Since(realStart); d > time.Second {
		t.Fatalf("took %v of real time", d)
	}
}
