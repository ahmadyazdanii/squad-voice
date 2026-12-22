package client

import (
	"testing"
	"time"
)

// After the host's program restarted, user IDs are handed out again in the order
// people come back: the host can get the ID another member had. What belongs to
// that member (its channel, its identity) must not be taken for the host's, or
// this member never opens a channel to the host and waits for a member list for
// ever. In a local room and in a room on a relay.
func TestHostUnderAnotherMembersOldUserID(t *testing.T) {
	Bubble(t, func(t *testing.T) {
		for _, relay := range []bool{false, true} {
			l, _, ann, bob, xan, docs := ownedLab(t)
			*docs = l.registry(1, ann, bob, xan)
			l.talkAll("hosted", ann, bob, xan)
			ann.m.mu.Lock()
			ann.m.relay = relay
			if k, ok := ann.m.peers[bob.uid].channelKey(); !ok || k != bob.id.X25519 {
				ann.m.mu.Unlock()
				t.Fatal("setup: no channel to Bob")
			}
			ann.m.mu.Unlock()
			ann.m.onStatus(bob.uid) // the host has Bob's old ID now
			ann.m.mu.Lock()
			p := ann.m.peers[bob.uid]
			if p == nil || p.ch != nil {
				ann.m.mu.Unlock()
				t.Fatalf("relay %v: Bob's channel is kept as the host's", relay)
			}
			ann.m.pumpPeerLocked(p, time.Now())
			if p.init == nil {
				ann.m.mu.Unlock()
				t.Fatalf("relay %v: no channel to the host is opened", relay)
			}
			ann.m.mu.Unlock()
		}
	})
}
