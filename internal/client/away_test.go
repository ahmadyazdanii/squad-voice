package client

import (
	"bytes"
	"testing"
	"time"

	"squadvoice/internal/e2e"
)

// room builds an away room of named registry members (user IDs 1, 2, ...) that
// all hold registry version 1.
func awayRoom(t *testing.T, names ...string) (*lab, []*labNode) {
	t.Helper()
	l := newLab(t)
	var ns []*labNode
	for i, n := range names {
		ns = append(ns, l.device(n, uint8(i+1), nil))
	}
	reg := l.registry(1, ns...)
	for _, n := range ns {
		n.s.cfg.Registry = reg
		n.m.rl.regTr.Accept(reg)
		n.m.rl.regSigned = reg
	}
	for _, n := range ns {
		l.join(n)
	}
	l.setOwner(0)
	return l, ns
}

func TestAwayMembersFindEachOtherAndTalk(t *testing.T) {
	Bubble(t, func(t *testing.T) {
		l, ns := awayRoom(t, "Ann", "Bob", "Cy")
		l.talkAll("all hear all", ns...)
		for _, n := range ns {
			got := n.names()
			for _, o := range ns {
				if got[o.uid] != o.name {
					t.Fatalf("%s sees %q for user %d, want %q", n.name, got[o.uid], o.uid, o.name)
				}
			}
		}
		// every key is an away key with key ID 0, and the room key has a name of its own
		for _, n := range ns {
			rs := n.m.room_.Load()
			if rs == nil || !e2e.IsAwayEpoch(rs.key.Epoch) || rs.key.KeyID != 0 {
				t.Fatalf("%s seals with %+v", n.name, rs)
			}
		}
	})
}

// A guest is known by the pass the owner signed, and by nothing else.
func TestAwayGuestIsKnownByItsPass(t *testing.T) {
	Bubble(t, func(t *testing.T) {
		l, ns := awayRoom(t, "Ann", "Bob")
		g := l.device("Gus", 3, nil)
		pass := l.pass(g)
		g.s.cfg.Registry = ns[0].s.cfg.Registry
		g.m.rl.regTr.Accept(ns[0].s.cfg.Registry)
		g.m.takeMyPassLocked(pass)
		l.join(g)
		l.talkAll("the guest and the members hear each other", ns[0], ns[1], g)
		if got := ns[0].names()[3]; got != "Gus" {
			t.Fatalf("name of the guest: %q", got)
		}
		// without the pass the same device is nobody
		h := l.device("Hal", 4, nil)
		h.m.rl.regTr.Accept(ns[0].s.cfg.Registry)
		l.join(h)
		l.run(1500 * time.Millisecond)
		for _, n := range ns {
			if l.canHear(n, h) {
				t.Fatalf("%s heard a device that holds no pass", n.name)
			}
			if _, ok := n.names()[4]; ok {
				t.Fatalf("%s shows a device that holds no pass", n.name)
			}
		}
		if h.m.kr.Len() > 2 { // its own key, so that its own state opens (two while a replaced one is kept for 5 s)
			t.Fatal("a device without a pass was given keys")
		}
	})
}

// The forwarder invents a member, or is one: a device that no document of the
// owner names never gets a key and is never played.
func TestAwayInventedMemberGetsNothing(t *testing.T) {
	Bubble(t, func(t *testing.T) {
		l, ns := awayRoom(t, "Ann", "Bob", "Cy")
		evil := l.device("Mallory", 9, nil)
		evil.m.rl.regTr.Accept(ns[0].s.cfg.Registry) // it may even know the registry
		l.join(evil)
		l.talkAll("honest members", ns...)
		l.run(2 * time.Second)
		for _, n := range ns {
			if l.canHear(n, evil) {
				t.Fatalf("%s played the invented member", n.name)
			}
			if _, ok := n.names()[9]; ok {
				t.Fatalf("%s shows the invented member", n.name)
			}
			if l.canHear(evil, n) {
				t.Fatalf("the invented member heard %s", n.name)
			}
		}
		if evil.m.kr.Len() > 2 { // its own key, two while a replaced one is kept for 5 s
			t.Fatalf("the invented member holds %d keys", evil.m.kr.Len())
		}
		// it sends a key on its own channel anyway: not taken
		k, _ := e2e.NewSenderKey(e2e.ClassRoom, e2e.AwayEpoch(1), 0)
		msg, _ := e2e.MarshalSenderKey(9, k)
		for _, n := range ns {
			n.m.mu.Lock()
			p := n.m.peers[9]
			n.m.mu.Unlock()
			if p == nil {
				continue
			}
			before := n.m.kr.Len()
			n.m.mu.Lock()
			n.m.onPlainLocked(p, msg, time.Now())
			n.m.mu.Unlock()
			if n.m.kr.Len() != before {
				t.Fatal("a key of the invented member was stored")
			}
		}
	})
}

// A forwarder that swaps user IDs makes things fail; it never makes a member
// play one person as another.
func TestAwayUserIDSwapNeverMisattributes(t *testing.T) {
	Bubble(t, func(t *testing.T) {
		l, ns := awayRoom(t, "Ann", "Bob", "Cy")
		l.talkAll("before the swap", ns...)
		ann, bob, cy := ns[0], ns[1], ns[2]
		// Voice of Bob under Cy's user ID (the forwarder sets the sender ID): refused.
		epoch, seq, sealed, err := bob.say()
		if err != nil {
			t.Fatal(err)
		}
		if ann.hear(cy.uid, epoch, seq, sealed) {
			t.Fatal("a packet of Bob was played as Cy")
		}
		// A pairwise datagram that arrives under another user ID does not open on
		// that user's channel, and a key message on a channel names its own sender.
		k, _ := e2e.NewSenderKey(e2e.ClassRoom, e2e.AwayEpoch(99), 0)
		msg, _ := e2e.MarshalSenderKey(bob.uid, k) // names Bob
		cy.m.mu.Lock()
		pcy := cy.m.peers[ann.uid]
		cy.m.mu.Unlock()
		if pcy == nil {
			t.Fatal("no channel")
		}
		cy.m.mu.Lock()
		changed := cy.m.onPlainLocked(pcy, msg, time.Now()) // arrives on Ann's channel but names Bob
		cy.m.mu.Unlock()
		if changed {
			t.Fatal("a key that names another sender was taken")
		}
		// swapping the labels of all pairwise traffic between users 2 and 3 for a
		// while: the members that meet again afterwards still work out who is who
		l.filter = func(d labDatagram) []labDatagram {
			swap := func(u uint8) uint8 {
				switch u {
				case 2:
					return 3
				case 3:
					return 2
				}
				return u
			}
			return []labDatagram{{from: swap(d.from), to: swap(d.to), op: d.op}}
		}
		l.run(800 * time.Millisecond)
		l.filter = nil
		l.talkAll("after the swap ended", ns...)
		for _, n := range ns {
			got := n.names()
			for _, o := range ns {
				if got[o.uid] != o.name {
					t.Fatalf("%s sees %q for user %d, want %q", n.name, got[o.uid], o.uid, o.name)
				}
			}
		}
	})
}

// A document older than the one held, a forged one and one of another room are
// refused, from any sender.
func TestAwayDocumentsNeverGoBackOrForge(t *testing.T) {
	Bubble(t, func(t *testing.T) {
		l, ns := awayRoom(t, "Ann", "Bob", "Cy")
		reg2 := l.registry(2, ns[0], ns[1], ns[2])
		reg3 := l.registry(3, ns[0], ns[1])
		now := time.Now()
		m := ns[0].m
		m.mu.Lock()
		ok2 := m.acceptRegistryLocked(reg2, now)
		ok3 := m.acceptRegistryLocked(reg3, now)
		okOld := m.acceptRegistryLocked(l.registry(1, ns[0], ns[1], ns[2]), now)
		okSame := m.acceptRegistryLocked(reg3, now)
		m.mu.Unlock()
		if !ok2 || !ok3 || okOld || okSame {
			t.Fatalf("accepted: v2 %v v3 %v old %v repeat %v", ok2, ok3, okOld, okSame)
		}
		if m.regVersionLocked() != 3 {
			t.Fatalf("version %d", m.regVersionLocked())
		}
		// the registry signed by someone else (even with the owner's name in it)
		other := newLabOwner(t)
		forged, err := (&e2e.Registry{Room: l.owner.room, Version: 9, Owner: l.owner.id, Entries: nil}).Sign(other.sign)
		if err == nil {
			m.mu.Lock()
			got := m.acceptRegistryLocked(forged, now)
			m.mu.Unlock()
			if got {
				t.Fatal("forged registry accepted")
			}
		}
		forged2, _ := (&e2e.Registry{Room: other.room, Version: 9, Owner: other.id}).Sign(other.sign)
		m.mu.Lock()
		got := m.acceptRegistryLocked(forged2, now)
		m.mu.Unlock()
		if got {
			t.Fatal("registry of another owner accepted")
		}
		// bit flips of a valid newer registry
		reg4 := l.registry(4, ns[0], ns[1])
		for i := 0; i < len(reg4); i += 7 {
			bad := bytes.Clone(reg4)
			bad[i] ^= 1
			m.mu.Lock()
			got := m.acceptRegistryLocked(bad, now)
			m.mu.Unlock()
			if got {
				t.Fatalf("registry with a flipped bit %d accepted", i)
			}
		}
	})
}

// The owner removes a member in a newer registry; members that get it from
// another member stop sending keys to the removed one at once, and what they
// seal afterwards cannot be opened with what the removed member holds.
func TestAwayRemovedMemberReadsNothingAfterTheRekey(t *testing.T) {
	Bubble(t, func(t *testing.T) {
		l, ns := awayRoom(t, "Ann", "Bob", "Cy", "Xan")
		ann, bob, cy, xan := ns[0], ns[1], ns[2], ns[3]
		l.talkAll("everybody", ns...)
		// The owner signed version 2 without Xan; Cy met the owner and holds it.
		reg2 := l.registry(2, ann, bob, cy)
		cy.m.mu.Lock()
		cy.m.acceptRegistryLocked(reg2, time.Now())
		cy.m.mu.Unlock()
		// The forwarder keeps Xan in the room (a malicious or slow one): everybody
		// else learns the registry from Cy.
		l.until("Ann and Bob know version 2", 8*time.Second, func() bool {
			return ann.m.regVersionLocked() == 2 && bob.m.regVersionLocked() == 2
		})
		l.until("Ann sealed with a new key", 8*time.Second, func() bool {
			return ann.m.room_.Load() != nil && ann.m.rl.next == nil && ann.m.rl.sendSet != nil && !inSendSet(ann.m.rl.sendSet, xan.uid)
		})
		for i := 0; i < 50; i++ {
			for _, n := range []*labNode{ann, bob, cy} {
				if l.canHear(xan, n) {
					t.Fatalf("the removed member opened a packet of %s sealed after the removal", n.name)
				}
			}
			l.run(10 * time.Millisecond)
		}
		// and the others still hear each other
		l.talkAll("the others", ann, bob, cy)
		if _, ok := ann.names()[xan.uid]; ok {
			t.Fatal("the removed member is still shown")
		}
		// The forwarder replays everything it ever carried (the old registry among
		// it): nothing changes, and the removed member is still out.
		l.mu.Lock()
		old := append([]labDatagram(nil), l.seen...)
		l.mu.Unlock()
		for _, d := range old {
			l.inject(d.from, d.to, d.op)
		}
		l.run(500 * time.Millisecond)
		for _, n := range []*labNode{ann, bob, cy} {
			if n.m.regVersionLocked() != 2 {
				t.Fatalf("%s holds registry version %d after a replay", n.name, n.m.regVersionLocked())
			}
			if l.canHear(xan, n) {
				t.Fatalf("the removed member opened a packet of %s after a replay", n.name)
			}
		}
		l.talkAll("the others after the replay", ann, bob, cy)
	})
}

// A guest that leaves cannot come back to the members that saw it leave, even
// when the forwarder lets it in; a guest that only lost its connection can.
func TestAwayGuestPassEndsWhenTheGuestLeaves(t *testing.T) {
	Bubble(t, func(t *testing.T) {
		l, ns := awayRoom(t, "Ann", "Bob")
		g := l.device("Gus", 3, nil)
		g.m.rl.regTr.Accept(ns[0].s.cfg.Registry)
		g.m.takeMyPassLocked(l.pass(g))
		l.join(g)
		l.talkAll("with the guest", ns[0], ns[1], g)

		// a dropped connection: back within the window with a new user ID
		l.leave(g)
		l.until("guest gone", 4*time.Second, func() bool { _, ok := ns[0].names()[3]; return !ok })
		g.uid, g.gone = 7, false
		l.join(g)
		l.talkAll("the guest after a network drop", ns[0], ns[1], g)

		// a leave: the guest says so on its channels, then goes
		g.m.sendPassEnd()
		l.run(300 * time.Millisecond)
		l.leave(g)
		l.run(300 * time.Millisecond)
		g.uid, g.gone = 8, false
		l.join(g)
		l.run(2 * time.Second)
		for _, n := range ns {
			if l.canHear(n, g) {
				t.Fatalf("%s played a guest whose pass ended", n.name)
			}
			if _, ok := n.names()[8]; ok {
				t.Fatalf("%s shows a guest whose pass ended", n.name)
			}
		}
	})
}

// A guest that is gone for longer than the window loses its pass (the members do
// not hear a leave: a crash).
func TestAwayGuestPassEndsAfterTheWindow(t *testing.T) {
	Bubble(t, func(t *testing.T) {
		l, ns := awayRoom(t, "Ann", "Bob")
		g := l.device("Gus", 3, nil)
		g.m.rl.regTr.Accept(ns[0].s.cfg.Registry)
		g.m.takeMyPassLocked(l.pass(g))
		l.join(g)
		l.talkAll("with the guest", ns[0], ns[1], g)
		l.leave(g)
		left := time.Now()
		// The pass is still good when the window has passed exactly, and ended at the
		// next pump after it.
		l.runEvery(guestWindow, 40*time.Millisecond)
		for _, n := range ns {
			n.m.mu.Lock()
			waiting := len(n.m.rl.gone)
			n.m.mu.Unlock()
			if since := time.Since(left); since != guestWindow || waiting != 1 {
				t.Fatalf("%s: after %v %d passes wait for their guest, want 1", n.name, since, waiting)
			}
		}
		l.run(2 * labTick)
		for _, n := range ns {
			n.m.mu.Lock()
			waiting := len(n.m.rl.gone)
			n.m.mu.Unlock()
			if waiting != 0 {
				t.Fatalf("%s still waits for a guest gone longer than the window", n.name)
			}
		}
		g.uid, g.gone = 9, false
		l.join(g)
		l.run(2 * time.Second)
		if l.canHear(ns[0], g) || l.canHear(ns[1], g) {
			t.Fatal("a guest that was gone longer than the window was played")
		}
	})
}

// A member that was offline gets the newer registry from another member, with no
// owner, and then knows the person that joined meanwhile.
func TestAwayLateMemberGetsDocumentsFromAnotherMember(t *testing.T) {
	Bubble(t, func(t *testing.T) {
		l := newLab(t)
		ann, bob, cy, dee := l.device("Ann", 1, nil), l.device("Bob", 2, nil), l.device("Cy", 3, nil), l.device("Dee", 4, nil)
		reg1 := l.registry(1, ann, bob, cy)
		reg2 := l.registry(2, ann, bob, cy, dee) // the owner added Dee before it left
		for _, n := range []*labNode{ann, bob} {
			n.m.rl.regTr.Accept(reg2)
			n.m.rl.regSigned = reg2
		}
		rules := func() []byte {
			b, err := (&e2e.Rules{Room: l.owner.room, Version: 4, Owner: l.owner.id, Share: e2e.PolicyOwnerOnly}).Sign(l.owner.sign)
			if err != nil {
				t.Fatal(err)
			}
			return b
		}()
		ann.m.rl.rulesTr.Accept(rules)
		ann.m.rl.rulesSigned = rules
		// Cy was offline: it holds version 1 and knows nobody called Dee
		cy.m.rl.regTr.Accept(reg1)
		cy.m.rl.regSigned = reg1
		dee.m.rl.regTr.Accept(reg2)
		dee.m.rl.regSigned = reg2
		for _, n := range []*labNode{ann, bob, cy, dee} {
			l.join(n)
		}
		l.setOwner(0)
		l.until("Cy has the newer registry and the rules", 8*time.Second, func() bool {
			return cy.m.regVersionLocked() == 2 && cy.m.rulesVersionLocked() == 4
		})
		l.talkAll("everybody including Dee", ann, bob, cy, dee)
		if got := cy.names()[4]; got != "Dee" {
			t.Fatalf("Cy sees %q for Dee", got)
		}
	})
}

// A forwarder that names an ordinary member as the owner makes no one a host:
// the members stay in the room they run themselves, and nobody takes that
// user's word for the member list. (It can stop that member from being heard,
// as it can by dropping its packets.)
func TestAwayForwarderNamingTheWrongOwnerChangesNothing(t *testing.T) {
	Bubble(t, func(t *testing.T) {
		l, ns := awayRoom(t, "Ann", "Bob", "Cy")
		l.talkAll("before", ns...)
		l.setOwner(2) // "Bob is the owner"
		l.run(1500 * time.Millisecond)
		l.talkAll("the others after", ns[0], ns[2])
		for _, n := range ns {
			if !n.s.Away() {
				t.Fatalf("%s left the away mode on the word of the forwarder", n.name)
			}
		}
		// a member list that is not the owner's (signed by Bob) is refused, from the
		// user the forwarder calls the owner
		roster := &e2e.Roster{Room: l.owner.room, Epoch: 5, Host: ns[1].id, Members: []e2e.Member{{UserID: 1, Identity: ns[0].id, Name: "Ann"}, {UserID: 2, Identity: ns[1].id, Name: "Bob"}}}
		if signed, err := roster.Sign(ns[1].sign); err == nil {
			msg, _ := e2e.MarshalRosterUpdate(signed)
			for _, n := range []*labNode{ns[0], ns[2]} {
				n.m.mu.Lock()
				p := n.m.peers[2]
				changed := false
				if p != nil {
					changed = n.m.onPlainLocked(p, msg, time.Now())
				}
				n.m.mu.Unlock()
				if changed || !n.s.Away() {
					t.Fatalf("%s took a member list the owner did not sign", n.name)
				}
			}
		}
	})
}

// A member that restarts and gets its old user ID back before the forwarder's
// roster showed it gone (a relay that restarted, an update) is heard again and
// hears the others, without anybody else restarting anything.
func TestAwayRestartedMemberUnderTheSameUserIDIsHeard(t *testing.T) {
	Bubble(t, func(t *testing.T) {
		l, ns := awayRoom(t, "Ann", "Bob", "Cy")
		l.talkAll("all", ns...)
		bob := ns[1]
		reg := bob.m.rl.regSigned
		l.leave(bob)
		bob2 := l.deviceKeys("Bob", 2, bob.x, bob.sign, bob.id, func(c *Config) { c.Registry = reg })
		l.join(bob2)
		l.talkAll("after the restart", ns[0], bob2, ns[2])
	})
}
