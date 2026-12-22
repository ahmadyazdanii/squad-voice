package client

import (
	"testing"
	"time"
)

// Regression tests for "no key is given again over a new channel": a forwarder
// that records a packet and later makes the receiver forget (a restart, a lost
// link, or an unauthenticated "hello") must not be able to play the packet to a
// receiver whose replay window is new.

// restartInPlace replaces the node by a new process of the same device, without
// the forwarder ever dropping the user ID (it did not notice, or lies).
func (l *lab) restartInPlace(old *labNode, tweak func(*Config)) *labNode {
	l.t.Helper()
	n := l.deviceKeys(old.name, old.uid, old.x, old.sign, old.id, tweak)
	l.mu.Lock()
	old.gone = true
	l.nodes[n.uid] = n
	l.mu.Unlock()
	n.m.onLinkUp(n.uid)
	l.refresh()
	return n
}

// A recorded packet is played again after the forwarder made both ends start new
// channels (an unauthenticated "hello" is all it takes): the key must not be
// handed out again, so the packet does not open, and the room still works.
func TestRecordedPacketDoesNotOpenAfterForcedRehandshake(t *testing.T) {
	Bubble(t, func(t *testing.T) {
		l, ns := awayRoom(t, "Ann", "Bob")
		l.talkAll("both", ns...)
		l.run(time.Second)
		ann, bob := ns[0], ns[1]
		epoch, seq, sealed, _ := bob.say()
		if !ann.hear(bob.uid, epoch, seq, sealed) {
			t.Fatal("setup: the packet does not open once")
		}
		if ann.hear(bob.uid, epoch, seq, sealed) {
			t.Fatal("setup: a replay opens without any attack")
		}
		l.inject(ann.uid, bob.uid, []byte{kindHello})
		l.inject(bob.uid, ann.uid, []byte{kindHello})
		for i := 0; i < 40; i++ {
			l.run(50 * time.Millisecond)
			if ann.hear(bob.uid, epoch, seq, sealed) {
				t.Fatal("a recorded packet played a second time")
			}
		}
		l.talkAll("after the forced rehandshake", ns...)
		if ann.hear(bob.uid, epoch, seq, sealed) {
			t.Fatal("a recorded packet played a second time after the room came back")
		}
	})
}

// The receiver drops its whole link and comes back while the forwarder's roster
// never shows it: to the sender that is a replaced channel, and the same rule
// holds.
func TestRecordedPacketDoesNotOpenAfterTheReceiverComesBack(t *testing.T) {
	Bubble(t, func(t *testing.T) {
		l, ns := awayRoom(t, "Ann", "Bob")
		l.talkAll("both", ns...)
		l.run(time.Second)
		ann, bob := ns[0], ns[1]
		epoch, seq, sealed, _ := bob.say()
		ann.m.onLinkUp(ann.uid)
		l.refresh()
		for i := 0; i < 80; i++ {
			l.run(50 * time.Millisecond)
			if ann.hear(bob.uid, epoch, seq, sealed) {
				t.Fatal("a recorded packet opened after the receiver came back")
			}
		}
		l.talkAll("after the receiver came back", ns...)
		if ann.hear(bob.uid, epoch, seq, sealed) {
			t.Fatal("a recorded packet opened after the room came back")
		}
	})
}

// The same for a receiver that is a whole new process.
func TestRecordedPacketDoesNotOpenAfterTheReceiverRestarts(t *testing.T) {
	Bubble(t, func(t *testing.T) {
		l, ns := awayRoom(t, "Ann", "Bob", "Cy")
		l.talkAll("all", ns...)
		l.run(time.Second)
		ann, bob, cy := ns[0], ns[1], ns[2]
		epoch, seq, sealed, _ := bob.say()
		ann2 := l.restartInPlace(ann, func(c *Config) { c.Registry = ann.s.cfg.Registry })
		for i := 0; i < 80; i++ {
			l.run(50 * time.Millisecond)
			if ann2.hear(bob.uid, epoch, seq, sealed) {
				t.Fatal("a recorded packet opened after the receiver restarted")
			}
		}
		l.talkAll("after the restart", ann2, bob, cy)
	})
}

// One device that makes new channels again and again cannot make the others
// rekey faster than once a second, and while it waits it simply gets no key.
func TestForcedRekeysOfOneDevicesNewChannelsAreLimited(t *testing.T) {
	Bubble(t, func(t *testing.T) {
		l, ns := awayRoom(t, "Ann", "Bob")
		l.talkAll("both", ns...)
		l.run(time.Second)
		ann, bob := ns[0], ns[1]
		count := func() uint32 {
			bob.m.mu.Lock()
			defer bob.m.mu.Unlock()
			return bob.m.rl.counter
		}
		c0 := count()
		const secs = 4
		end := time.Now().Add(secs * time.Second)
		for time.Now().Before(end) {
			l.inject(ann.uid, bob.uid, []byte{kindHello}) // a forwarder that keeps making Ann forget
			l.inject(bob.uid, ann.uid, []byte{kindHello})
			l.run(100 * time.Millisecond)
		}
		if made := count() - c0; made != secs { // one per second
			t.Fatalf("Bob made %d keys in %d s for one device's new channels, want %d", made, secs, secs)
		}
		l.talkAll("when the forwarder stops", ns...)
	})
}

// A guest of the room: a listed relay member that is replaced as a hosted
// member (the owner is here) is not given the list it held before, whatever the
// number of restarts, and the packets recorded before never open.
func TestHostedMemberRestartedTwiceWaitsForANewList(t *testing.T) {
	Bubble(t, func(t *testing.T) {
		l, own, ann, bob, xan, docs := ownedLab(t)
		*docs = l.registry(1, ann, bob, xan)
		l.talkAll("hosted", ann, bob, xan)
		l.until("a list and every key", 8*time.Second, func() bool {
			return ann.m.rosterEpoch() > 0 && own.m.rosterEpoch() > 0 && ann.m.rosterEpoch() == own.m.rosterEpoch() && !ann.s.Away()
		})
		epoch, seq, sealed, _ := bob.say()
		keep := func(c *Config) { c.Registry = *docs }
		e0 := own.m.rosterEpoch()

		ann2 := l.restartInPlace(ann, keep)
		l.until("a new list for the restarted member", 5*time.Second, func() bool { return ann2.m.rosterEpoch() > e0 })
		e1 := own.m.rosterEpoch()
		// A second restart right after: the host must not answer it with the list of the
		// epoch the member just had, and must not make more than one list in two seconds.
		ann3 := l.restartInPlace(ann2, keep)
		own.m.mu.Lock()
		mk := own.m.bumps[ann.id.X25519]
		if mk == nil {
			own.m.mu.Unlock()
			t.Fatal("the host keeps no record of the member's new channels")
		}
		last := mk.last
		own.m.mu.Unlock()
		// The list that waits is signed bumpGap after the last one, to the instant.
		for own.m.rosterEpoch() <= e1 && time.Since(last) < 2*bumpGap {
			time.Sleep(labTick)
			l.step()
			if ep := ann3.m.rosterEpoch(); ep != 0 && ep <= e1 {
				t.Fatalf("the restarted member was given the list of epoch %d it had before (new list: %d)", ep, e1+1)
			}
			if ann3.hear(bob.uid, epoch, seq, sealed) {
				t.Fatal("a recorded packet opened after the receiver restarted")
			}
		}
		if since := time.Since(last); since != bumpGap {
			t.Fatalf("the second list came %v after the last one for this member's new channels, want %v", since, bumpGap)
		}
		l.until("the list that waited", time.Second, func() bool { return ann3.m.rosterEpoch() > e1 })
		l.talkAll("after the second restart", ann3, bob, xan)
		if ann3.hear(bob.uid, epoch, seq, sealed) {
			t.Fatal("a recorded packet opened after the room came back")
		}
		if got := own.m.rosterEpoch(); got != e1+1 {
			t.Fatalf("lists for the second restart: epoch %d to %d, want one more", e1, got)
		}
	})
}

// The share key of a sharer is replaced when a watcher's channel is: the watcher
// that restarted is not given the key that recorded frames were sealed with.
func TestShareKeyIsReplacedForAWatcherThatRestarted(t *testing.T) {
	Bubble(t, func(t *testing.T) {
		l, ns := awayRoom(t, "Ann", "Bob")
		l.talkAll("both", ns...)
		ann, bob := ns[0], ns[1]
		ann.m.startShare()
		l.until("Bob has the share key", 8*time.Second, func() bool {
			bob.m.watch(ann.uid, true)
			bob.m.mu.Lock()
			defer bob.m.mu.Unlock()
			w := bob.m.watching[ann.uid]
			return w != nil && w.keyed
		})
		old := ann.m.share_.Load().info
		bob2 := l.restartInPlace(bob, func(c *Config) { c.Registry = bob.s.cfg.Registry })
		l.until("Bob has a share key again", 15*time.Second, func() bool {
			bob2.m.watch(ann.uid, true)
			bob2.m.mu.Lock()
			defer bob2.m.mu.Unlock()
			w := bob2.m.watching[ann.uid]
			return w != nil && w.keyed
		})
		if now := ann.m.share_.Load().info; now == old {
			t.Fatal("the share key was given again to a watcher that restarted")
		}
	})
}

// The same device under another user ID (it reconnected while the forwarder still
// lists its old one) opens a first channel there: the key it was given before must
// not be given to it again.
func TestKeyIsNotGivenAgainToTheSameDeviceUnderAnotherUserID(t *testing.T) {
	Bubble(t, func(t *testing.T) {
		l, ns := awayRoom(t, "Ann", "Bob")
		l.talkAll("both", ns...)
		ann, bob := ns[0], ns[1]
		ann.m.mu.Lock()
		defer ann.m.mu.Unlock()
		rs := ann.m.keyForPeersLocked()
		if !ann.m.mayGiveLocked(ann.m.peers[bob.uid], rs) {
			t.Fatal("the key cannot be repeated on the channel it was given on")
		}
		if ann.m.mayGiveLocked(&peer{uid: 200, id: bob.id}, rs) {
			t.Fatal("the same key is given to the device over another channel")
		}
	})
}
