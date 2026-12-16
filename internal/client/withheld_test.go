package client

import (
	"testing"
	"time"

	"squadvoice/internal/e2e"
)

// A relay that withholds the owner's new member list from one member, while the
// newest registry (which reaches the member from the others) says that somebody
// in its list is gone: the member must not go on sealing with a key that person
// holds.
func TestWithheldMemberListEndsTheOldKeyAfterTwoSeconds(t *testing.T) {
	l, own, ann, bob, xan, docs := ownedLab(t)
	*docs = l.registry(1, ann, bob, xan)
	l.talkAll("hosted", ann, bob, xan)
	l.until("the registry", 8*time.Second, func() bool { return ann.m.regVersionLocked() == 1 })
	// The owner removes Xan; the relay drops everything the owner sends to Ann and
	// keeps Xan connected.
	l.filter = func(d labDatagram) []labDatagram {
		if d.from == 9 && d.to == 1 {
			return nil
		}
		return []labDatagram{d}
	}
	*docs = l.registry(2, ann, bob)
	own.m.hostCf.Vet = func(id e2e.PublicIdentity, _ string) bool { return !id.Equal(xan.id) }
	l.until("Bob has the new list", 8*time.Second, func() bool { return memberByUID(bob.m.rosterOrEmpty(), xan.uid) == nil })
	l.until("Ann holds the new registry", 8*time.Second, func() bool { return ann.m.regVersionLocked() == 2 })
	if ann.s.Away() {
		t.Fatal("Ann switched at once, without the wait")
	}
	l.until("Ann works as if the owner were away", 4*time.Second, func() bool { return ann.s.Away() })
	// From the switch on, what Xan holds opens nothing Ann seals.
	for i := 0; i < 50; i++ {
		if l.canHear(xan, ann) {
			t.Fatal("the removed member reads Ann after the wait")
		}
		l.run(20 * time.Millisecond)
	}
	// The owner's list, when it comes, takes over again.
	l.filter = nil
	l.until("the owner's list takes over", 8*time.Second, func() bool { return !ann.s.Away() })
	l.talkAll("hosted again", ann, bob)
}

// A removal that is not withheld changes nothing about the mode and has no gap:
// the owner's new list follows the registry at once.
func TestNormalRemovalDoesNotMakeAMemberAwayOrSilent(t *testing.T) {
	l, own, ann, bob, xan, docs := ownedLab(t)
	*docs = l.registry(1, ann, bob, xan)
	l.talkAll("hosted", ann, bob, xan)
	l.until("the registry", 8*time.Second, func() bool { return ann.m.regVersionLocked() == 1 })
	ann.m.mu.Lock()
	counter := ann.m.rl.counter
	ann.m.mu.Unlock()
	*docs = l.registry(2, ann, bob)
	own.m.hostCf.Vet = func(id e2e.PublicIdentity, _ string) bool { return !id.Equal(xan.id) }
	end := time.Now().Add(3500 * time.Millisecond) // longer than the wait
	removed := false
	for time.Now().Before(end) {
		l.run(20 * time.Millisecond)
		if ann.s.Away() {
			t.Fatal("Ann switched to away mode although the owner's list followed")
		}
		if ann.m.regVersionLocked() == 2 && memberByUID(ann.m.rosterOrEmpty(), xan.uid) == nil {
			removed = true
		}
		if removed && !l.canHear(bob, ann) {
			t.Fatal("a gap in what Bob hears of Ann after the removal")
		}
	}
	if !removed {
		t.Fatal("setup: Xan was never removed from Ann's list")
	}
	ann.m.mu.Lock()
	made := ann.m.rl.counter - counter
	ann.m.mu.Unlock()
	if made != 0 {
		t.Fatalf("Ann made %d away keys for a removal that was not withheld", made)
	}
	if l.canHear(xan, ann) {
		t.Fatal("the removed member reads Ann")
	}
}
