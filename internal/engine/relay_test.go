package engine

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"squadvoice/internal/client"
	"squadvoice/internal/relay/relaytest"
)

// relayAddr is the SQR1 text of a harness relay.
func relayAddr(t *testing.T, r *relaytest.Relay) string {
	t.Helper()
	a := r.Addr
	s, err := a.Encode()
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// claimAndHost claims the harness relay with host's app and hosts on it.
func claimAndHost(t *testing.T, r *relaytest.Relay, host *node) RelayView {
	t.Helper()
	v, err := host.e.ClaimRelay(relayAddr(t, r), r.ClaimCode, "Test relay")
	if err != nil {
		t.Fatal(err)
	}
	if err := host.e.HostOnRelay(v.ID); err != nil {
		t.Fatal(err)
	}
	host.waitPhase(PhaseConnected)
	return v
}

// joinRelay joins g with a fresh invite and has the host approve it.
func joinRelay(t *testing.T, host, g *node, remember bool) {
	t.Helper()
	code, err := host.e.CreateInvite(time.Hour, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.e.Join(code); err != nil {
		t.Fatal(err)
	}
	g.waitPhase(PhaseWaiting)
	waitFor(t, "pending", func() bool {
		h := host.e.Snapshot().Host
		return h != nil && len(h.Pending) == 1
	})
	p := host.e.Snapshot().Host.Pending[0]
	if p.SafetyCode == "" || p.SafetyCode != g.e.Snapshot().SafetyCode {
		t.Fatalf("safety codes differ: %q vs %q", p.SafetyCode, g.e.Snapshot().SafetyCode)
	}
	if err := host.e.Allow(p.ID, remember); err != nil {
		t.Fatal(err)
	}
	g.waitPhase(PhaseConnected)
	waitFor(t, "audio streams", func() bool { return g.fac.r() != nil && g.fac.c() != nil && host.fac.r() != nil })
}

func TestRelayClaimHostInviteTalk(t *testing.T) {
	r := relaytest.New(t, relaytest.Options{})
	host := newNode(t, "Alice", nil)
	bob := newNode(t, "Bob", nil)
	claimAndHost(t, r, host)
	if s := host.e.Snapshot(); !s.Hosting || s.HostMode != HostRelay || s.Host == nil || s.Host.Relay == nil {
		t.Fatalf("snapshot %+v", s)
	}
	joinRelay(t, host, bob, true)
	waitFor(t, "roster", func() bool { return len(host.e.Snapshot().Users) == 2 && len(bob.e.Snapshot().Users) == 2 })

	host.fac.c().setAmp(0.3)
	waitFor(t, "Bob hears Alice", func() bool { return bob.fac.r().avg(200*time.Millisecond) > 0.03 })
	host.fac.c().setAmp(0)
	bob.fac.c().setAmp(0.3)
	waitFor(t, "Alice hears Bob", func() bool { return host.fac.r().avg(200*time.Millisecond) > 0.03 })
}

// threeMembers builds a relay room with the owner Alice, remembered members
// Bob and Carol and the guest Dave (allowed once).
func awayRoom(t *testing.T, r *relaytest.Relay) (alice, bob, carol, dave *node) {
	t.Helper()
	alice = newNode(t, "Alice", nil)
	bob = newNode(t, "Bob", nil)
	carol = newNode(t, "Carol", nil)
	dave = newNode(t, "Dave", nil)
	claimAndHost(t, r, alice)
	joinRelay(t, alice, bob, true)
	joinRelay(t, alice, carol, true)
	joinRelay(t, alice, dave, false)
	waitFor(t, "everybody sees everybody", func() bool {
		for _, n := range []*node{alice, bob, carol, dave} {
			if len(n.e.Snapshot().Users) != 4 {
				return false
			}
		}
		return true
	})
	return
}

// hears waits until listener plays speaker's tone.
func hears(t *testing.T, listener, speaker *node, what string) {
	t.Helper()
	for _, n := range []*node{speaker} {
		n.fac.c().setAmp(0.3)
	}
	waitFor(t, what, func() bool { return listener.fac.r().avg(200*time.Millisecond) > 0.03 })
	speaker.fac.c().setAmp(0)
}

func TestRelayOwnerLeavesAndTheRoomGoesOn(t *testing.T) {
	r := relaytest.New(t, relaytest.Options{})
	alice, bob, carol, dave := awayRoom(t, r)
	alice.e.Leave()
	for _, n := range []*node{bob, carol, dave} {
		n := n
		waitFor(t, "owner away", func() bool { s := n.e.Snapshot(); return s.OwnerAway && s.Phase == PhaseConnected && len(s.Users) == 3 })
	}
	names := func(n *node) map[string]bool {
		m := map[string]bool{}
		for _, u := range n.e.Snapshot().Users {
			m[u.Name] = true
		}
		return m
	}
	for _, n := range []*node{bob, carol, dave} {
		got := names(n)
		if !got["Bob"] || !got["Carol"] || !got["Dave"] || got["Alice"] {
			t.Fatalf("names while away: %v", got)
		}
	}
	hears(t, carol, bob, "Carol hears Bob")
	hears(t, dave, bob, "Dave hears Bob")
	hears(t, bob, carol, "Bob hears Carol")
	hears(t, bob, dave, "Bob hears Dave")
	hears(t, carol, dave, "Carol hears Dave")
}

// mark returns how many frames the renderer has played.
func (r *fakeRen) mark() int { r.mu.Lock(); defer r.mu.Unlock(); return len(r.rms) }

// longestSilence is the longest run of silent frames between two marks.
func (r *fakeRen) longestSilence(from, to int) time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	to = min(to, len(r.rms))
	best, run := 0, 0
	for _, v := range r.rms[from:to] {
		if v < 0.005 {
			run++
			best = max(best, run)
		} else {
			run = 0
		}
	}
	return time.Duration(best) * 20 * time.Millisecond
}

// packetGap is the longest time between two voice packets of user that the
// listener opened between from and to (the transport-level gap: what the
// jitter buffer and the player have to bridge).
func (n *node) packetGap(user uint8, from, to time.Time) time.Duration {
	n.tapMu.Lock()
	defer n.tapMu.Unlock()
	last, worst := from, time.Duration(0)
	for _, p := range n.pkts {
		if p.user != user || p.at.Before(from) || p.at.After(to) {
			continue
		}
		worst = max(worst, p.at.Sub(last))
		last = p.at
	}
	return max(worst, to.Sub(last))
}

// gapAround runs transition while speaker talks without pause and returns the
// longest silence listener played during it and for settle afterwards, and the
// longest time without an opened packet of the speaker.
func gapAround(t *testing.T, listener, speaker *node, settle time.Duration, transition func()) (played, packets time.Duration) {
	t.Helper()
	speaker.fac.c().setAmp(0.3)
	waitFor(t, "steady tone", func() bool { return listener.fac.r().avg(200*time.Millisecond) > 0.03 })
	// Keep the same renderer: a new one starts after a reconnect of the audio.
	ren := listener.fac.r()
	from, t0 := ren.mark(), time.Now()
	transition()
	time.Sleep(settle)
	played = ren.longestSilence(from, ren.mark())
	packets = listener.packetGap(speaker.uid(speaker.e.cfg.Get().Name), t0, time.Now())
	speaker.fac.c().setAmp(0)
	return
}

func TestRelayTransitionsHaveNoAudibleGap(t *testing.T) {
	r := relaytest.New(t, relaytest.Options{})
	alice, bob, carol, dave := awayRoom(t, r)
	kw := watchKeys(t, alice, bob, carol, dave)
	rel := alice.e.Relays()[0].ID
	// owner leaves while Bob talks and Carol listens
	gap1, pk1 := gapAround(t, carol, bob, 2*time.Second, func() {
		alice.e.Leave()
		for _, n := range []*node{bob, carol, dave} {
			n := n
			waitFor(t, "owner away", func() bool { return n.e.Snapshot().OwnerAway })
		}
	})
	t.Logf("gap when the owner leaves: played silence %v, no packet for %v", gap1, pk1)
	if gap1 > time.Second || pk1 > time.Second {
		t.Fatalf("audio gap when the owner leaves: %v, %v", gap1, pk1)
	}
	hears(t, dave, carol, "Dave hears Carol")
	// owner returns
	gap2, pk2 := gapAround(t, carol, bob, 2*time.Second, func() {
		if err := alice.e.HostOnRelay(rel); err != nil {
			t.Fatal(err)
		}
		alice.waitPhase(PhaseConnected)
		for _, n := range []*node{bob, carol, dave} {
			n := n
			waitFor(t, "owner back", func() bool { s := n.e.Snapshot(); return !s.OwnerAway && len(s.Users) == 4 })
		}
	})
	t.Logf("gap when the owner returns: played silence %v, no packet for %v", gap2, pk2)
	if gap2 > time.Second || pk2 > time.Second {
		t.Fatalf("audio gap when the owner returns: %v, %v", gap2, pk2)
	}
	hears(t, alice, dave, "Alice hears Dave")
	hears(t, dave, alice, "Dave hears Alice")
	if n := kw.Check(); n < 8 {
		t.Fatalf("only %d keys seen across both transitions", n)
	} else {
		t.Logf("%d sealing keys seen, none reused", n)
	}
}

// keyWatcher watches the sealing keys of some nodes (E2EStats) and fails when a
// key is used twice: the same (epoch, key ID) with another secret, the same
// secret under another name, or a key that comes back after it was replaced.
type keyWatcher struct {
	t     *testing.T
	nodes []*node
	stop  chan struct{}
	done  chan struct{}

	mu   sync.Mutex
	seen map[string]*keyLog // per node name and class
}

type keyLog struct {
	order  []client.KeyInfo
	byName map[[2]uint64]uint64 // (epoch, id) -> fingerprint
	byFp   map[uint64][2]uint64
	err    string
}

func watchKeys(t *testing.T, nodes ...*node) *keyWatcher {
	w := &keyWatcher{t: t, nodes: nodes, stop: make(chan struct{}), done: make(chan struct{}), seen: map[string]*keyLog{}}
	go w.run()
	t.Cleanup(w.Stop)
	return w
}

func (w *keyWatcher) sample() {
	for _, n := range w.nodes {
		s := n.e.cur.Load()
		if s == nil {
			continue
		}
		st := s.E2EStats()
		for class, k := range map[string]client.KeyInfo{"room": st.RoomKey, "share": st.ShareKey} {
			if k.Fingerprint == 0 {
				continue
			}
			id := n.cfgName() + "/" + class
			w.mu.Lock()
			l := w.seen[id]
			if l == nil {
				l = &keyLog{byName: map[[2]uint64]uint64{}, byFp: map[uint64][2]uint64{}}
				w.seen[id] = l
			}
			name := [2]uint64{uint64(k.Epoch), uint64(k.KeyID)}
			if len(l.order) == 0 || l.order[len(l.order)-1] != k {
				// a new key: it must never have been seen before
				if _, again := l.byFp[k.Fingerprint]; again && l.err == "" {
					l.err = fmt.Sprintf("%s: a key came back after it was replaced: %+v", id, k)
				}
				if fp, used := l.byName[name]; used && fp != k.Fingerprint && l.err == "" {
					l.err = fmt.Sprintf("%s: the name (epoch %d, id %d) was used for two keys", id, k.Epoch, k.KeyID)
				}
				l.order = append(l.order, k)
				l.byName[name], l.byFp[k.Fingerprint] = k.Fingerprint, name
			}
			w.mu.Unlock()
		}
	}
}

func (w *keyWatcher) run() {
	defer close(w.done)
	t := time.NewTicker(5 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-w.stop:
			return
		case <-t.C:
			w.sample()
		}
	}
}

// Stop ends the watching (idempotent).
func (w *keyWatcher) Stop() {
	select {
	case <-w.stop:
	default:
		close(w.stop)
	}
	<-w.done
}

// Check fails the test on a reused key and reports how many keys were seen.
func (w *keyWatcher) Check() int {
	w.t.Helper()
	w.sample()
	w.mu.Lock()
	defer w.mu.Unlock()
	total := 0
	for _, l := range w.seen {
		if l.err != "" {
			w.t.Error(l.err)
		}
		total += len(l.order)
	}
	return total
}

func (n *node) cfgName() string { return n.cfg.Get().Name }

func TestRelayJoinWhileTheOwnerIsAway(t *testing.T) {
	r := relaytest.New(t, relaytest.Options{})
	alice := newNode(t, "Alice", nil)
	bob := newNode(t, "Bob", nil)
	carol := newNode(t, "Carol", nil)
	erin := newNode(t, "Erin", nil)
	dave := newNode(t, "Dave", nil)
	claimAndHost(t, r, alice)
	for _, n := range []*node{bob, carol, erin} {
		joinRelay(t, alice, n, true)
	}
	// Erin was remembered and goes away; Carol's switch "can join without me" is off.
	erin.e.Leave()
	waitFor(t, "erin gone", func() bool { return len(alice.e.Snapshot().Users) == 3 })
	if err := alice.e.SetMemberCanJoinWithoutOwner(carol.e.identKey(), false); err != nil {
		t.Fatal(err)
	}
	var carolSwitch bool
	for _, m := range alice.e.Snapshot().Host.Members {
		if m.Name == "Carol" {
			carolSwitch = m.CanJoinWithoutOwner
		}
	}
	if carolSwitch {
		t.Fatal("the switch did not show in the snapshot")
	}
	joinRelay(t, alice, dave, false)
	kw := watchKeys(t, bob, dave, erin)

	alice.e.Leave()
	waitFor(t, "owner away for Bob and Dave", func() bool {
		return bob.e.Snapshot().OwnerAway && dave.e.Snapshot().OwnerAway && len(bob.e.Snapshot().Users) == 2
	})
	// Carol is out: the relay disconnected her, and she cannot come back while the owner is away.
	waitFor(t, "carol out", func() bool { return carol.e.Snapshot().Phase == PhaseIdle })
	if err := carol.e.JoinRoom(carol.e.Rooms()[0].ID()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "carol refused", func() bool { s := carol.e.Snapshot(); return s.Phase == PhaseIdle && s.EndReason != 0 })
	// Erin, remembered with the switch on, joins and is heard
	if err := erin.e.JoinRoom(erin.e.Rooms()[0].ID()); err != nil {
		t.Fatal(err)
	}
	erin.waitPhase(PhaseConnected)
	waitFor(t, "erin away", func() bool { return erin.e.Snapshot().OwnerAway })
	waitFor(t, "everybody sees Erin", func() bool {
		for _, n := range []*node{bob, dave, erin} {
			if len(n.e.Snapshot().Users) != 3 {
				return false
			}
		}
		return true
	})
	waitFor(t, "audio streams", func() bool { return erin.fac.r() != nil && erin.fac.c() != nil })
	hears(t, bob, erin, "Bob hears Erin")
	hears(t, dave, erin, "Dave hears Erin")
	hears(t, erin, bob, "Erin hears Bob")
	hears(t, erin, dave, "Erin hears Dave")
	if u, ok := bob.userByName("Erin"); !ok || u.Self {
		t.Fatal("Erin is not shown by name")
	}
	// the owner comes back: Carol can join again and everyone is hosted
	if err := alice.e.HostOnRelay(alice.e.Relays()[0].ID); err != nil {
		t.Fatal(err)
	}
	alice.waitPhase(PhaseConnected)
	waitFor(t, "hosted again", func() bool {
		for _, n := range []*node{bob, dave, erin} {
			s := n.e.Snapshot()
			if s.OwnerAway || len(s.Users) != 4-0-1+0 && len(s.Users) != 4 {
				return false
			}
		}
		return len(alice.e.Snapshot().Users) == 4
	})
	if err := carol.e.JoinRoom(carol.e.Rooms()[0].ID()); err != nil {
		t.Fatal(err)
	}
	carol.waitPhase(PhaseConnected)
	waitFor(t, "carol in", func() bool { return len(alice.e.Snapshot().Users) == 5 })
	kw.Check()
}
