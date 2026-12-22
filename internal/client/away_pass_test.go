package client

import (
	"sync"
	"testing"
	"time"

	"squadvoice/internal/e2e"
)

func entriesOf(ns ...*labNode) []e2e.RegistryEntry {
	var es []e2e.RegistryEntry
	for _, n := range ns {
		es = append(es, e2e.RegistryEntry{Identity: n.id, Name: n.name, Flags: e2e.RegistryCanJoinWithoutOwner})
	}
	return es
}

// nobodyHears checks, for a while, that the forwarder's routing to a guest whose
// pass ended gives it nothing and brings nothing of it to the members.
func nobodyHears(t *testing.T, l *lab, guest *labNode, members ...*labNode) {
	t.Helper()
	for i := 0; i < 40; i++ {
		for _, m := range members {
			if l.canHear(guest, m) {
				t.Fatalf("the guest of an ended pass opened a packet of %s", m.name)
			}
			if l.canHear(m, guest) {
				t.Fatalf("%s played a guest whose pass ended", m.name)
			}
			if _, ok := m.names()[guest.uid]; ok {
				t.Fatalf("%s shows a guest whose pass ended", m.name)
			}
		}
		l.run(10 * time.Millisecond)
	}
}

// The owner ended a guest's pass (a kick) and the forwarder goes on routing to
// the guest, who shows its pass again: refused by the members that were there,
// by one that joins later, and by one that restarted.
func TestAwayEndedPassIsRefusedByEveryone(t *testing.T) {
	Bubble(t, func(t *testing.T) {
		l := newLab(t)
		ann, bob, dee := l.device("Ann", 1, nil), l.device("Bob", 2, nil), l.device("Dee", 4, nil)
		gus := l.device("Gus", 3, nil)
		pass, passID := l.passID(gus)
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

		reg2 := l.registryEnded(2, []e2e.PassID{passID}, entriesOf(ann, bob, dee))
		ann.m.mu.Lock()
		ann.m.acceptRegistryLocked(reg2, time.Now())
		ann.m.mu.Unlock()
		l.until("Bob has the registry too", 8*time.Second, func() bool { return bob.m.regVersionLocked() == 2 })
		l.until("Ann and Bob dropped the guest", 8*time.Second, func() bool {
			_, a := ann.names()[3]
			_, b := bob.names()[3]
			return !a && !b
		})
		nobodyHears(t, l, gus, ann, bob)
		l.talkAll("the members", ann, bob)

		// a member that joins later holds version 1 and learns the rest from the others
		l.join(dee)
		l.until("Dee has version 2", 8*time.Second, func() bool { return dee.m.regVersionLocked() == 2 })
		l.run(500 * time.Millisecond)
		nobodyHears(t, l, gus, dee)

		// a member that restarted: it saved version 2 with its room
		l.leave(bob)
		bob2 := l.deviceKeys("Bob", 2, bob.x, bob.sign, bob.id, func(c *Config) { c.Registry = bob.m.rl.regSigned })
		l.join(bob2)
		l.talkAll("the restarted member", ann, bob2, dee)
		nobodyHears(t, l, gus, bob2)
	})
}

// A guest that sees its pass listed as ended drops it.
func TestAwayGuestDropsAnEndedPass(t *testing.T) {
	Bubble(t, func(t *testing.T) {
		l, ns := awayRoom(t, "Ann")
		gus := l.device("Gus", 2, nil)
		pass, id := l.passID(gus)
		gus.m.takeMyPassLocked(pass)
		gus.m.mu.Lock()
		gus.m.acceptRegistryLocked(l.registryEnded(2, []e2e.PassID{id}, entriesOf(ns[0])), time.Now())
		has := gus.m.rl.myPassInfo != nil
		gus.m.mu.Unlock()
		if has {
			t.Fatal("the guest kept a pass that is listed as ended")
		}
		if gus.m.takeMyPassLocked(pass) {
			t.Fatal("an ended pass was taken again")
		}
	})
}

// The owner's own session: a guest that shows an ended pass is not put in the
// list even though the forwarder admits it, and one that shows a good pass is.
// A guest's PassEnd reaches the app only over the guest's own channel.
func TestHostSessionRefusesEndedPassesAndHearsPassEnds(t *testing.T) {
	Bubble(t, func(t *testing.T) {
		for _, ended := range []bool{false, true} {
			l := newLab(t)
			gus := l.device("Gus", 3, nil)
			pass, id := l.passID(gus)
			gus.m.takeMyPassLocked(pass)
			reg := l.registryEnded(1, nil, nil)
			if ended {
				reg = l.registryEnded(1, []e2e.PassID{id}, nil)
			}
			var mu sync.Mutex
			var ends []e2e.PassID
			host := l.hostDevice(9, func() ([]byte, []byte) { return reg, nil }, func(id e2e.PassID, dev [32]byte) {
				mu.Lock()
				ends = append(ends, id)
				mu.Unlock()
				if dev != gus.id.X25519 {
					t.Errorf("a PassEnd reported for the key of someone else")
				}
			})
			gus.m.rl.regTr.Accept(reg)
			l.join(host)
			l.join(gus)
			l.setOwner(9)
			if !ended {
				l.until("the guest with a good pass is listed", 8*time.Second, func() bool {
					_, ok := host.names()[3]
					return ok
				})
				// the guest says it leaves
				gus.m.sendPassEnd()
				l.until("the app hears it", 4*time.Second, func() bool { mu.Lock(); defer mu.Unlock(); return len(ends) > 0 })
				mu.Lock()
				if ends[0] != id {
					t.Fatal("wrong pass ID")
				}
				mu.Unlock()
				continue
			}
			l.run(2 * time.Second)
			if _, ok := host.names()[3]; ok {
				t.Fatal("the owner's session listed a guest that shows an ended pass")
			}
		}
	})
}
