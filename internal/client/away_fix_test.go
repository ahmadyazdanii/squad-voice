package client

import (
	"testing"
	"time"

	"squadvoice/internal/e2e"
)

// hostedLab brings the nodes into a room that the owner (user 9, not a node)
// hosts: the owner's list names everybody, so every member is in hosted mode.
// Every node's registry is reg.
func hostedLab(t *testing.T, regFlags map[string]bool, names ...string) (*lab, []*labNode) {
	t.Helper()
	l := newLab(t)
	var ns []*labNode
	for i, n := range names {
		ns = append(ns, l.device(n, uint8(i+1), nil))
	}
	var es []e2e.RegistryEntry
	for _, n := range ns {
		f := e2e.RegistryCanJoinWithoutOwner
		if on, ok := regFlags[n.name]; ok && !on {
			f = 0
		}
		es = append(es, e2e.RegistryEntry{Identity: n.id, Name: n.name, Flags: f})
	}
	reg := l.registryEntries(1, es)
	l.setOwner(9)
	for _, n := range ns {
		n.m.rl.regTr.Accept(reg)
		n.m.rl.regSigned = reg
		l.join(n)
	}
	members := []e2e.Member{{UserID: 9, Identity: l.owner.id, Name: "Owner"}}
	for _, n := range ns {
		members = append(members, e2e.Member{UserID: n.uid, Identity: n.id, Name: n.name})
	}
	// ascending by user ID
	for i := 1; i < len(members); i++ {
		for j := i; j > 0 && members[j].UserID < members[j-1].UserID; j-- {
			members[j], members[j-1] = members[j-1], members[j]
		}
	}
	signed, err := (&e2e.Roster{Room: l.owner.room, Epoch: 1, Host: l.owner.id, Members: members}).Sign(l.owner.sign)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range ns {
		r, err := n.m.tracker.Load().Accept(signed)
		if err != nil {
			t.Fatal(err)
		}
		n.m.mu.Lock()
		n.m.offerRosterLocked(r, time.Now())
		n.m.mu.Unlock()
	}
	l.talkAll("hosted room", ns...)
	for _, n := range ns {
		if n.s.Away() {
			t.Fatalf("%s is away in a hosted room", n.name)
		}
	}
	return l, ns
}

// The only other member loses its place (the registry no longer holds it) while
// the forwarder keeps routing to it: the key it holds seals nothing any more.
func TestAwayLastPeerLosingVerificationGetsNoMoreOfTheOldKey(t *testing.T) {
	Bubble(t, func(t *testing.T) {
		l, ns := awayRoom(t, "Ann", "Bob")
		ann, bob := ns[0], ns[1]
		l.talkAll("both", ann, bob)
		old := ann.m.room_.Load().key.Epoch
		reg2 := l.registry(2, ann)
		ann.m.mu.Lock()
		ann.m.acceptRegistryLocked(reg2, time.Now())
		ann.m.mu.Unlock()
		l.until("Ann sealed with a new key", 3*time.Second, func() bool {
			rs := ann.m.room_.Load()
			return rs != nil && rs.key.Epoch != old
		})
		for i := 0; i < 30; i++ {
			if l.canHear(bob, ann) {
				t.Fatal("the removed member opened a packet sealed after the change")
			}
			l.run(5 * time.Millisecond)
		}
	})
}

// The owner leaves; the only other member has the switch off, or one of two has:
// what it holds does not open what is sealed after the transition.
func TestAwayOwnerLeavesAndAMemberWithTheSwitchOffReadsNothingMore(t *testing.T) {
	Bubble(t, func(t *testing.T) {
		for _, three := range []bool{false, true} {
			names := []string{"Ann", "Bob"}
			if three {
				names = append(names, "Cy")
			}
			l, ns := hostedLab(t, map[string]bool{"Bob": false}, names...)
			ann, bob := ns[0], ns[1]
			l.setOwner(0)
			l.step()
			l.step()
			for i := 0; i < 20; i++ {
				if l.canHear(bob, ann) {
					t.Fatalf("three=%v: a member with the switch off opened what Ann sealed after the owner left", three)
				}
				l.step()
			}
			if three {
				l.talkAll("the others", ann, ns[2])
			}
		}
	})
}

// The normal transition has no gap: everybody verified, nothing seals at once.
func TestAwayOwnerLeavesWithEverybodyVerifiedKeepsTheOldKeyForTheHold(t *testing.T) {
	Bubble(t, func(t *testing.T) {
		l, ns := hostedLab(t, nil, "Ann", "Bob")
		ann, bob := ns[0], ns[1]
		old := ann.m.room_.Load().key.Epoch
		l.setOwner(0)
		left := time.Now()
		l.step()
		l.step()
		if !l.canHear(bob, ann) {
			t.Fatal("Ann's packets stopped opening at the transition")
		}
		// The old key seals for the whole hold, and no longer (pumped every
		// millisecond, so that the switch is seen at its instant).
		for ann.m.room_.Load().key.Epoch == old && time.Since(left) < 2*awayHold {
			time.Sleep(time.Millisecond)
			l.step()
		}
		if got := time.Since(left); got != awayHold {
			t.Fatalf("the new key sealed %v after the owner left, want %v", got, awayHold)
		}
		l.talkAll("after the hold", ann, bob)
	})
}

// A forwarder that makes the room change faster than the hold cannot keep the
// old key sealing: it goes after a second at most.
func TestAwayHoldIsBounded(t *testing.T) {
	Bubble(t, func(t *testing.T) {
		l, ns := awayRoom(t, "Ann", "Bob")
		l.talkAll("keyed", ns...)
		m := ns[0].m
		t0 := time.Now()
		m.mu.Lock()
		first := m.room_.Load()
		switched := time.Duration(-1)
		for i := 0; i < 40 && switched < 0; i++ {
			now := t0.Add(time.Duration(i) * 100 * time.Millisecond) // a change every 100 ms
			k, _ := e2e.NewSenderKey(e2e.ClassRoom, m.nextAwayEpochLocked(), 0)
			m.installRoomLocked(k, 400*time.Millisecond, now)
			m.maybeSwitchKeyLocked(now)
			if m.room_.Load() != first {
				switched = now.Sub(t0)
			}
		}
		m.mu.Unlock()
		if switched != maxHold {
			t.Fatalf("the old key gave way %v after the first change, want %v", switched, maxHold)
		}
	})
}
