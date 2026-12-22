package client

import (
	"sort"
	"testing"
	"time"

	"squadvoice/internal/e2e"
)

// registryMin signs a registry whose MinPass is minPass and that lists no ended
// pass by ID.
func (l *lab) registryMin(version, minPass uint32, es []e2e.RegistryEntry) []byte {
	l.t.Helper()
	sort.Slice(es, func(i, j int) bool { return string(es[i].Identity.X25519[:]) < string(es[j].Identity.X25519[:]) })
	b, err := (&e2e.Registry{Room: l.owner.room, Version: version, Owner: l.owner.id, Entries: es, MinPass: minPass}).Sign(l.owner.sign)
	if err != nil {
		l.t.Fatal(err)
	}
	return b
}

// A registry whose minimum is above a guest's pass ends it for everybody without
// naming it: members that were there, one that joins later and one that
// restarted refuse it, the guest drops it, and it is never taken again.
func TestAwayPassBelowTheMinimumIsRefusedByEveryone(t *testing.T) {
	Bubble(t, func(t *testing.T) {
		l := newLab(t)
		ann, bob, dee := l.device("Ann", 1, nil), l.device("Bob", 2, nil), l.device("Dee", 4, nil)
		gus := l.device("Gus", 3, nil)
		pass, _ := l.passID(gus) // issue number 1
		reg1 := l.registry(1, ann, bob, dee)
		for _, n := range []*labNode{ann, bob, dee, gus} {
			n.m.rl.regTr.Accept(reg1)
			n.m.rl.regSigned = reg1
		}
		gus.m.takeMyPassLocked(pass)
		for _, n := range []*labNode{ann, bob, gus} {
			l.join(n)
		}
		l.setOwner(0)
		l.talkAll("with the guest", ann, bob, gus)

		reg2 := l.registryMin(2, 2, entriesOf(ann, bob, dee))
		ann.m.mu.Lock()
		ann.m.acceptRegistryLocked(reg2, time.Now())
		ann.m.mu.Unlock()
		l.until("Bob has the registry too", 8*time.Second, func() bool { return bob.m.regVersionLocked() == 2 })
		l.until("Ann and Bob dropped the guest", 8*time.Second, func() bool {
			_, a := ann.names()[3]
			_, b := bob.names()[3]
			return !a && !b
		})
		// the guest, which is not sent the registry any more (it is not verified), drops
		// its pass when it sees the registry
		gus.m.mu.Lock()
		gus.m.acceptRegistryLocked(reg2, time.Now())
		has := gus.m.rl.myPassInfo != nil
		gus.m.mu.Unlock()
		if has {
			t.Fatal("the guest kept a pass below the minimum")
		}
		nobodyHears(t, l, gus, ann, bob)
		if gus.m.takeMyPassLocked(pass) {
			t.Fatal("a pass below the minimum was taken again")
		}
		// a member that joins later learns the minimum from the others
		l.join(dee)
		l.until("Dee has version 2", 8*time.Second, func() bool { return dee.m.regVersionLocked() == 2 })
		l.run(500 * time.Millisecond)
		nobodyHears(t, l, gus, dee)
		// a member that restarted saved version 2 with its room
		l.leave(bob)
		bob2 := l.deviceKeys("Bob", 2, bob.x, bob.sign, bob.id, func(c *Config) { c.Registry = bob.m.rl.regSigned })
		l.join(bob2)
		l.talkAll("the restarted member", ann, bob2, dee)
		nobodyHears(t, l, gus, bob2)
		// a pass of a higher number lives
		gus2 := l.device("Gus", 5, nil)
		pass2, _ := l.passID(gus2) // issue number 2
		gus2.m.rl.regTr.Accept(reg2)
		if !gus2.m.takeMyPassLocked(pass2) {
			t.Fatal("a pass at the minimum was refused")
		}
	})
}

// The owner's own session refuses a guest that shows a pass below the minimum,
// and lists one that shows a pass at it.
func TestHostSessionRefusesAPassBelowTheMinimum(t *testing.T) {
	Bubble(t, func(t *testing.T) {
		for _, min := range []uint32{1, 2} {
			l := newLab(t)
			gus := l.device("Gus", 3, nil)
			pass, _ := l.passID(gus) // issue number 1
			regs := l.registryMin(2, min, nil)
			own := l.hostDevice(9, func() ([]byte, []byte) { return regs, nil }, nil)
			own.m.hostCf.Vet = func(e2e.PublicIdentity, string) bool { return false }
			l.join(own)
			l.join(gus)
			l.setOwner(9)
			gus.m.takeMyPassLocked(pass) // the guest holds the pass; its own copy of the registry is older
			listed := func() bool { return memberByUID(own.m.rosterOrEmpty(), gus.uid) != nil }
			if min == 1 {
				l.until("the guest with a living pass is listed", 8*time.Second, listed)
				continue
			}
			l.run(3 * time.Second)
			if listed() {
				t.Fatal("a guest with a pass below the minimum was listed")
			}
		}
	})
}
