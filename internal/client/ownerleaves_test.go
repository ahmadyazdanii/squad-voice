package client

import (
	"testing"
	"time"

	"squadvoice/internal/e2e"
)

// Whoever is not verified by the owner's documents when the owner leaves loses
// what it was given in the owner's room, at once: its keys (nothing it sends is
// played) and its place as a watcher of a share.

func ownerRoomEntries(ann, bob, xan *labNode) []e2e.RegistryEntry {
	return []e2e.RegistryEntry{
		{Identity: ann.id, Name: "Ann", Flags: e2e.RegistryCanJoinWithoutOwner},
		{Identity: bob.id, Name: "Bob", Flags: e2e.RegistryCanJoinWithoutOwner},
		{Identity: xan.id, Name: "Xan", Flags: 0}, // needs the owner
	}
}

func TestMemberWhoNeedsTheOwnerIsNotPlayedAfterTheOwnerLeaves(t *testing.T) {
	Bubble(t, func(t *testing.T) {
		l, own, ann, bob, xan, docs := ownedLab(t)
		*docs = l.registryEntries(1, ownerRoomEntries(ann, bob, xan))
		l.talkAll("hosted", ann, bob, xan)
		l.until("the registry", 8*time.Second, func() bool { return ann.m.regVersionLocked() == 1 })
		key := xan.m.room_.Load().key
		l.leave(own)
		l.setOwner(0)
		l.run(500 * time.Millisecond)
		// A modified Xan goes on sealing with the key of the owner's list.
		s := e2e.NewSealer(key, xan.m.sign)
		for i := 0; i < 2000; i++ { // counters that were used already
			s.Seal(e2e.StreamVoice, nil, []byte("x"))
		}
		for i := 0; i < 5; i++ {
			sealed, err := s.SealPacket(e2e.StreamVoice, aadVoice(key.Epoch, uint16(1+i), 0), []byte("opus"))
			if err != nil {
				t.Fatal(err)
			}
			if ann.hear(xan.uid, key.Epoch, uint16(1+i), sealed) || bob.hear(xan.uid, key.Epoch, uint16(1+i), sealed) {
				t.Fatalf("somebody who may not be here without the owner is played (%d)", i)
			}
			l.run(100 * time.Millisecond)
		}
		if !ann.s.Away() {
			t.Fatal("Ann is not away")
		}
		l.talkAll("the members the registry holds", ann, bob)
	})
}

func TestWatcherWhoNeedsTheOwnerLosesTheShareKeyWhenTheOwnerLeaves(t *testing.T) {
	Bubble(t, func(t *testing.T) {
		l, own, ann, bob, xan, docs := ownedLab(t)
		*docs = l.registryEntries(1, ownerRoomEntries(ann, bob, xan))
		l.talkAll("hosted", ann, bob, xan)
		l.until("the registry", 8*time.Second, func() bool { return ann.m.regVersionLocked() == 1 })
		ann.m.startShare()
		l.until("Xan has the share key", 8*time.Second, func() bool {
			xan.m.watch(ann.uid, true)
			xan.m.mu.Lock()
			defer xan.m.mu.Unlock()
			w := xan.m.watching[ann.uid]
			return w != nil && w.keyed
		})
		k := ann.m.share_.Load().info
		l.leave(own)
		l.setOwner(0)
		l.until("Ann replaced the share key", 3*time.Second, func() bool {
			xan.m.watch(ann.uid, true)
			s := ann.m.share_.Load()
			return s != nil && s.info != k
		})
		// And Xan, who keeps asking, is not given the new one.
		l.run(2 * time.Second)
		ann.m.mu.Lock()
		_, still := ann.m.watchers[xan.uid]
		ann.m.mu.Unlock()
		if still {
			t.Fatal("Ann still holds the share key for a member the registry does not hold without the owner")
		}
	})
}
