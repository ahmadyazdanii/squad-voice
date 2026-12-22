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
	Bubble(t, func(t *testing.T) {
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
		held := time.Now() // within one lab tick of when the registry came
		l.until("Ann works as if the owner were away", 2*withheldWait, func() bool { return ann.s.Away() })
		if got := time.Since(held); got != withheldWait {
			t.Fatalf("Ann switched %v after it held the newer registry, want %v", got, withheldWait)
		}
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
	})
}

// A removal that is not withheld changes nothing about the mode and has no gap:
// the owner's new list follows the registry at once. A member that changes its
// room key with the list seals with the new key at once, and the key reaches the
// others on the next pump (docs/11: "keys travel"), so for that one hop a
// listener may not open the speaker yet. That is not a gap: only a listener that
// still cannot open the speaker after keyTransit is.
func TestNormalRemovalDoesNotMakeAMemberAwayOrSilent(t *testing.T) {
	Bubble(t, func(t *testing.T) {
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
		const keyTransit = time.Second
		removed := false
		var deaf time.Time // since when Bob could not open Ann
		for time.Now().Before(end) {
			l.run(20 * time.Millisecond)
			if ann.s.Away() {
				t.Fatal("Ann switched to away mode although the owner's list followed")
			}
			if ann.m.regVersionLocked() == 2 && memberByUID(ann.m.rosterOrEmpty(), xan.uid) == nil {
				removed = true
			}
			if removed {
				if l.canHear(bob, ann) {
					deaf = time.Time{}
				} else if deaf.IsZero() {
					deaf = time.Now()
				} else if time.Since(deaf) > keyTransit {
					t.Fatal("a gap in what Bob hears of Ann after the removal")
				}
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
	})
}

// A person who is still in the newest registry is still a member, also when a
// guest pass it held before it was remembered has ended: that is no sign of a
// withheld list. Without a place in the registry the same ended pass is one.
func TestEndedPassOfARememberedMemberIsNoWithheldList(t *testing.T) {
	Bubble(t, func(t *testing.T) {
		l, _, ann, bob, xan, docs := ownedLab(t)
		*docs = l.registry(1, ann, bob, xan)
		l.talkAll("hosted", ann, bob, xan)
		ann.m.mu.Lock()
		defer ann.m.mu.Unlock()
		ann.m.rl.withheld = time.Time{}
		ann.m.peers[xan.uid].ap.pass = &e2e.GuestPass{ID: e2e.PassID{1}, Issue: 1, Guest: xan.id, Name: "Xan"}
		with := &e2e.Registry{MinPass: 2, Entries: []e2e.RegistryEntry{{Identity: bob.id, Name: "Bob"}, {Identity: xan.id, Name: "Xan"}}}
		ann.m.noteWithheldLocked(with, with, time.Now())
		if !ann.m.rl.withheld.IsZero() {
			t.Fatal("a remembered member whose old pass ended counts as removed")
		}
		without := &e2e.Registry{MinPass: 2, Entries: with.Entries[:1]}
		ann.m.noteWithheldLocked(without, without, time.Now())
		if ann.m.rl.withheld.IsZero() {
			t.Fatal("a guest whose pass ended does not count as removed")
		}
	})
}
