package client

import (
	"testing"
	"time"
)

// A listed member that keeps opening new channels to the owner (a forwarder can
// make it, an unauthenticated "hello" is enough) makes the owner sign a new
// member list, and every member a new key, each time. That is limited to one
// list per two seconds for that member, the first at once.
func TestOneMembersNewChannelsMakeAtMostOneListPerTwoSeconds(t *testing.T) {
	l, own, ann, bob, xan, docs := ownedLab(t)
	*docs = l.registry(1, ann, bob, xan)
	l.talkAll("hosted", ann, bob, xan)
	l.run(2 * time.Second)
	const secs = 6
	e0 := own.m.rosterEpoch()
	end := time.Now().Add(secs * time.Second)
	next, open, n := time.Now(), 0, 0
	for time.Now().Before(end) {
		if time.Now().After(next) {
			next = time.Now().Add(200 * time.Millisecond)
			xan.m.mu.Lock()
			if p := xan.m.peers[9]; p != nil {
				p.restart = true
				p.init = nil
			}
			xan.m.mu.Unlock()
		}
		l.run(20 * time.Millisecond)
		n++
		if l.canHear(bob, ann) {
			open++
		}
	}
	made := int(own.m.rosterEpoch() - e0)
	t.Logf("%d new lists in %d s, %d of %d packets of Ann opened at Bob", made, secs, open, n)
	if limit := secs/2 + 2; made > limit {
		t.Fatalf("%d new member lists in %d s for one member's new channels (limit %d)", made, secs, limit)
	}
	if open*2 < n {
		t.Fatalf("only %d of %d packets opened while one member made new channels", open, n)
	}
}
