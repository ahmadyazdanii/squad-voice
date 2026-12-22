package client

import (
	"testing"
	"time"

	"squadvoice/internal/e2e"
)

// Regression tests for the owner's authority in a room whose forwarder (the
// relay) is not trusted: who the owner is comes from the channel that proved the
// owner's device key, never from the user ID the forwarder calls the owner.

func signedRoster(l *lab, epoch uint32, ms ...e2e.Member) []byte {
	b, err := (&e2e.Roster{Room: l.owner.room, Epoch: epoch, Host: l.owner.id, Members: ms}).Sign(l.owner.sign)
	if err != nil {
		l.t.Fatal(err)
	}
	return b
}

// A member that was removed holds an old, validly signed list (it names the
// member). The forwarder calls that member the owner, and the member hands the
// list over on its own channel. The list is not taken: it did not come on the
// owner's channel.
func TestMemberListFromAChannelThatIsNotTheOwnersIsRefused(t *testing.T) {
	Bubble(t, func(t *testing.T) {
		l := newLab(t)
		ann, bob, xan := l.device("Ann", 1, nil), l.device("Bob", 2, nil), l.device("Xan", 3, nil)
		old := signedRoster(l, 7,
			e2e.Member{UserID: 1, Identity: ann.id, Name: "Ann"}, e2e.Member{UserID: 2, Identity: bob.id, Name: "Bob"},
			e2e.Member{UserID: 3, Identity: xan.id, Name: "Xan"}, e2e.Member{UserID: 4, Identity: l.owner.id, Name: "Owner", Flags: 1})
		// Xan has been removed: the newest registry (held by everybody) lacks it.
		reg := l.registry(9, ann, bob)
		for _, n := range []*labNode{ann, bob, xan} {
			n.m.rl.regTr.Accept(reg)
			n.m.rl.regSigned = reg
		}
		for _, n := range []*labNode{ann, bob, xan} {
			l.join(n)
		}
		l.setOwner(0)
		l.talkAll("honest", ann, bob)
		l.run(time.Second)
		if l.canHear(xan, ann) {
			t.Fatal("setup: xan hears already")
		}
		// Xan has a channel to Ann (an unverified one).
		l.until("a channel from Ann to Xan", 3*time.Second, func() bool {
			ann.m.mu.Lock()
			defer ann.m.mu.Unlock()
			p := ann.m.peers[3]
			return p != nil && p.ch != nil && p.ch.ch.Done()
		})
		// The forwarder tells Ann that Xan's user ID is the owner's, and Xan hands over
		// the old list. A Status alone would end that channel (hostPeerLocked); here it
		// is kept, so that the test shows that the list itself is refused.
		ann.m.mu.Lock()
		ann.m.hostUID = 3
		ann.m.mu.Unlock()
		msg, _ := e2e.MarshalRosterUpdate(old)
		xan.m.mu.Lock()
		p := xan.m.peers[1]
		sent := xan.m.sendPlainLocked(p, msg, time.Now())
		xan.m.mu.Unlock()
		if !sent {
			t.Fatal("setup: the old list was not sent")
		}
		// A modified Xan takes whatever key Ann sends it over the channel.
		xan.m.mu.Lock()
		xan.m.roster = &e2e.Roster{Epoch: 7, Members: []e2e.Member{{UserID: 1, Identity: ann.id, Name: "Ann"}, {UserID: 3, Identity: xan.id, Name: "Xan"}}}
		xan.m.rl.mode = modeHosted
		xan.m.mu.Unlock()
		heard := false
		for i := 0; i < 300 && !heard; i++ {
			l.run(10 * time.Millisecond)
			heard = l.canHear(xan, ann)
		}
		if heard {
			t.Fatal("a removed member reads Ann's voice after it handed her an old member list")
		}
		if ep := ann.m.rosterEpoch(); ep != 0 {
			t.Fatalf("Ann took a member list of epoch %d from a channel that is not the owner's", ep)
		}
		if !ann.s.Away() {
			t.Fatal("Ann left away mode for a list the owner did not send")
		}
		if _, ok := ann.names()[3]; ok {
			t.Fatal("Ann shows the removed member")
		}
	})
}

// ownedLab is a relay room with its owner (user ID 9) and three members (1 to 3)
// in the lab. The owner's registry is whatever *docs holds.
func ownedLab(t *testing.T) (l *lab, own, ann, bob, xan *labNode, docs *[]byte) {
	t.Helper()
	l = newLab(t)
	d := []byte{}
	docs = &d
	own = l.hostDevice(9, func() ([]byte, []byte) { return *docs, nil }, nil)
	own.m.hostCf.Vet = func(e2e.PublicIdentity, string) bool { return true }
	ann, bob, xan = l.device("Ann", 1, nil), l.device("Bob", 2, nil), l.device("Xan", 3, nil)
	for _, n := range []*labNode{own, ann, bob, xan} {
		l.join(n)
	}
	l.setOwner(9)
	return
}
