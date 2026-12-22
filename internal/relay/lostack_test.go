package relay_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"squadvoice/internal/memnet"
	"squadvoice/internal/relay/relaytest"
	"squadvoice/internal/relayctl"
)

// The claim session says the claim again every 300 ms until it is answered. If
// the answer was lost, the next ask is answered again: the owner is not turned
// away, and nothing changes in the relay.
//
// The link from the relay to the owner passes the first datagram the relay sends
// (the handshake Response) and then drops everything for 1.5 s of virtual time.
func TestClaimSurvivesALostAnswer(t *testing.T) {
	bubble(t, func(t *testing.T) {
		r := newRelay(t, relaytest.Options{})
		o := relaytest.NewOwner(t)
		nw := r.Opts.Net
		relayIP, ownerIP := r.Run.Addr.Addr(), r.DeviceHost(o.Device).IP()
		const blackout = 1500 * time.Millisecond

		var mu sync.Mutex // datagrams are sent, and so observed, by several goroutines
		var first time.Time
		var toOwner, droppedToOwner, claimsFromOwner int
		nw.Observe(func(d memnet.Datagram) {
			mu.Lock()
			defer mu.Unlock()
			switch {
			case d.From.Addr() == relayIP && d.To.Addr() == ownerIP:
				toOwner++
				if d.Dropped {
					droppedToOwner++
				}
				if first.IsZero() { // the Response: it passes, and the blackout starts after it
					first = d.At
					nw.SetLink(relayIP, ownerIP, memnet.Link{Blackout: true})
					time.AfterFunc(blackout, func() { nw.SetLink(relayIP, ownerIP, memnet.Link{}) })
				}
			case d.From.Addr() == ownerIP && d.To.Addr() == relayIP:
				claimsFromOwner++
			}
		})

		start := time.Now()
		c, err := relayctl.Claim(context.Background(), r.DialConfig(o.Device), r.ClaimCode, o.Sign, o.Room)
		if err != nil {
			t.Fatalf("claim with a lost answer: %v", err)
		}
		t.Cleanup(c.Abandon)
		took := time.Since(start)
		// answered by the first ask after the blackout: the asks come every 300 ms
		if took < blackout || took > blackout+300*time.Millisecond {
			t.Fatalf("the claim took %v of virtual time, want the blackout (%v) and at most one ask period more", took, blackout)
		}
		mu.Lock()
		defer mu.Unlock()
		// the relay answered every ask, also the ones whose answer was lost
		if droppedToOwner < 4 {
			t.Fatalf("only %d answers were lost (of %d sent): the relay did not answer the repeated asks", droppedToOwner, toOwner)
		}
		got, ok := r.Srv().RelayOwner()
		if !ok || got.X25519 != o.Key.Public || got.Ed25519 != [32]byte(o.ID.Ed25519) || got.Room != [8]byte(o.Room) {
			t.Fatal("the relay does not have this owner")
		}
		if info := r.Srv().RelayInfo(); !info.OwnerSet || info.Members != 1 {
			t.Fatalf("a repeated claim changed the relay: %+v", info)
		}
	})
}
