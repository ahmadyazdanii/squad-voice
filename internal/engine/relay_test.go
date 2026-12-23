package engine

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"squadvoice/internal/client"
	"squadvoice/internal/config"
	"squadvoice/internal/e2e"
	"squadvoice/internal/media"
	"squadvoice/internal/proto"
	"squadvoice/internal/relay/relaytest"
	"squadvoice/internal/resume"
	"squadvoice/internal/share"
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
	bubble(t, func(t *testing.T) {
		r := newRelay(t, relaytest.Options{})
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
	})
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
	bubble(t, func(t *testing.T) {
		r := newRelay(t, relaytest.Options{})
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
	})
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
	bubble(t, func(t *testing.T) {
		r := newRelay(t, relaytest.Options{})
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
		if gap1 != 0 || pk1 > 20*time.Millisecond {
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
		if gap2 != 0 || pk2 > 20*time.Millisecond {
			t.Fatalf("audio gap when the owner returns: %v, %v", gap2, pk2)
		}
		hears(t, alice, dave, "Alice hears Dave")
		hears(t, dave, alice, "Dave hears Alice")
		if n := kw.Check(); n < 8 {
			t.Fatalf("only %d keys seen across both transitions", n)
		} else {
			t.Logf("%d sealing keys seen, none reused", n)
		}
	})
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
	bubble(t, func(t *testing.T) {
		r := newRelay(t, relaytest.Options{})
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
		rejoinRoom(t, carol, carol.e.Rooms()[0].ID())
		waitFor(t, "carol refused", func() bool { s := carol.e.Snapshot(); return s.Phase == PhaseIdle && s.EndReason != 0 })
		// Erin, remembered with the switch on, joins and is heard
		rejoinRoom(t, erin, erin.e.Rooms()[0].ID())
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
		rejoinRoom(t, carol, carol.e.Rooms()[0].ID())
		carol.waitPhase(PhaseConnected)
		waitFor(t, "carol in", func() bool { return len(alice.e.Snapshot().Users) == 5 })
		kw.Check()
	})
}

// waitRefused waits until n tried to join a room and got no answer.
func waitRefused(t *testing.T, n *node, roomID string) {
	t.Helper()
	rejoinRoom(t, n, roomID)
	waitFor(t, n.cfgName()+" refused", func() bool {
		s := n.e.Snapshot()
		return s.Phase == PhaseIdle && s.EndReason != 0
	})
}

func roomOf(n *node) string { return n.e.Rooms()[0].ID() }

// rejoinRoom joins a saved room. A session that ended shows as idle a moment
// before the engine has let go of it, and JoinRoom then answers "already in a
// room": try again until it is let go.
func rejoinRoom(t *testing.T, n *node, id string) {
	t.Helper()
	waitFor(t, n.cfgName()+" can join a room", func() bool {
		err := n.e.JoinRoom(id)
		if err == ErrBusy {
			return false
		}
		if err != nil {
			t.Fatal(err)
		}
		return true
	})
}

func TestRelayKickOfARememberedMemberSurvivesARelayRestart(t *testing.T) {
	bubble(t, func(t *testing.T) {
		r := newRelay(t, relaytest.Options{}) // on the same address after a restart
		alice, bob, carol, _ := awayRoom(t, r)
		bobUID := alice.uid("Bob")
		bobKey := bob.e.identKey()
		if err := alice.e.Kick(bobUID); err != nil {
			t.Fatal(err)
		}
		if alice.e.firstMembers().Has(bobKey) {
			t.Fatal("a kicked remembered member is still remembered")
		}
		waitFor(t, "Bob is out", func() bool { return bob.e.Snapshot().Phase == PhaseIdle })
		waitFor(t, "the registry on the relay no longer holds Bob", func() bool {
			_, reg := alice.e.rh.docs.Registry()
			return reg != nil && r.Srv().RelayInfo().RegistryVersion >= reg.Version
		})
		// The relay forgets its bans when it restarts; the registry does not.
		r.Restart()
		waitFor(t, "owner back", func() bool { return alice.e.Snapshot().Host.Relay.Connected })
		waitRefused(t, bob, roomOf(bob))
		// the others reconnected by themselves
		for _, n := range []*node{carol} {
			waitFor(t, "carol connected", func() bool { return n.e.Snapshot().Phase == PhaseConnected && len(n.e.Snapshot().Users) == 3 })
		}
		// and with the owner away Bob is still out
		alice.e.Leave()
		waitFor(t, "away", func() bool { return carol.e.Snapshot().OwnerAway })
		waitRefused(t, bob, roomOf(bob))
	})
}

// roomKey is the fingerprint of the key a node seals with now.
func (n *node) roomKey() uint64 {
	if s := n.e.cur.Load(); s != nil {
		return s.E2EStats().RoomKey.Fingerprint
	}
	return 0
}

// rejoined waits until n has been through a reconnect: its sealing key is a new
// one and it is connected again (a check of the phase alone can be answered by
// the state from before the connection was noticed as lost).
func (n *node) rejoined(old uint64, oldCap *fakeCap, extra func(Snapshot) bool) {
	n.t.Helper()
	waitFor(n.t, n.cfgName()+" back", func() bool {
		s := n.e.Snapshot()
		return n.roomKey() != old && s.Phase == PhaseConnected && extra(s)
	})
	// The audio streams are made again after a reconnect, when the engine sees
	// the short "connecting" state of the session (it reads the state when the
	// change is delivered, so a handshake that takes a couple of milliseconds
	// can be over by then and the streams are kept). Wait for the new ones, but
	// not for ever: they would come within moments of the connection.
	up := time.Now()
	waitFor(n.t, n.cfgName()+" audio", func() bool {
		return n.fac.r() != nil && n.fac.c() != nil && (n.fac.c() != oldCap || time.Since(up) > time.Second)
	})
}

func TestRelayRestartEveryoneComesBack(t *testing.T) {
	bubble(t, func(t *testing.T) {
		r := newRelay(t, relaytest.Options{}) // on the same address after a restart
		alice, bob, carol, dave := awayRoom(t, r)
		kw := watchKeys(t, alice, bob, carol, dave)
		hears(t, bob, alice, "Bob hears Alice")
		before, caps := map[*node]uint64{}, map[*node]*fakeCap{}
		settle(t, alice, bob, carol, dave) // a key that changes from here on is the reconnect's
		for _, n := range []*node{alice, bob, carol, dave} {
			before[n], caps[n] = n.roomKey(), n.fac.c()
		}
		r.Restart()
		for _, n := range []*node{alice, bob, carol, dave} {
			n.rejoined(before[n], caps[n], func(s Snapshot) bool { return len(s.Users) == 4 && !s.OwnerAway })
		}
		hears(t, bob, alice, "Bob hears Alice after the restart")
		hears(t, alice, dave, "Alice hears Dave after the restart")
		// the same with a crash and the owner away at the time
		alice.e.Leave()
		waitFor(t, "away", func() bool { return carol.e.Snapshot().OwnerAway })
		settle(t, bob, carol) // alice's leaving changes the keys too
		before, caps = map[*node]uint64{bob: bob.roomKey(), carol: carol.roomKey()}, map[*node]*fakeCap{bob: bob.fac.c(), carol: carol.fac.c()}
		r.Kill()
		r.Start()
		for _, n := range []*node{bob, carol} {
			n.rejoined(before[n], caps[n], func(s Snapshot) bool { return s.OwnerAway && len(s.Users) >= 2 })
		}
		hears(t, bob, carol, "Bob hears Carol after the crash")
		kw.Check()
	})
}

func TestRelayGuestCannotComeBackAfterLeavingButSurvivesADrop(t *testing.T) {
	bubble(t, func(t *testing.T) {
		r := newRelay(t, relaytest.Options{})
		alice, bob, _, dave := awayRoom(t, r)
		// a lost connection: back within the reconnect window
		dave.e.cur.Load().CloseWithoutBye()
		waitFor(t, "dave gone", func() bool { return dave.e.Snapshot().Phase == PhaseIdle })
		rejoinRoom(t, dave, roomOf(dave))
		dave.waitPhase(PhaseConnected)
		waitFor(t, "back in the room", func() bool { return len(bob.e.Snapshot().Users) == 4 && len(dave.e.Snapshot().Users) == 4 })
		// the owner goes away; the guest leaves on purpose and cannot come back
		alice.e.Leave()
		waitFor(t, "away", func() bool { return bob.e.Snapshot().OwnerAway && dave.e.Snapshot().OwnerAway })
		dave.e.Leave()
		waitFor(t, "dave gone", func() bool { return len(bob.e.Snapshot().Users) == 2 })
		waitRefused(t, dave, roomOf(dave))
		// not with the owner back either: it needs a new invite
		if err := alice.e.HostOnRelay(alice.e.Relays()[0].ID); err != nil {
			t.Fatal(err)
		}
		alice.waitPhase(PhaseConnected)
		waitRefused(t, dave, roomOf(dave))
	})
}

func TestRelayOwnerUpdateRestartKeepsTheRoomAndTheCall(t *testing.T) {
	bubble(t, func(t *testing.T) {
		r := newRelay(t, relaytest.Options{})
		dir := filepath.Join(t.TempDir(), "host")
		alice := newNodeAt(t, "Alice", dir, true, nil, false)
		bob := newNode(t, "Bob", nil)
		dave := newNode(t, "Dave", nil)
		rv := claimAndHost(t, r, alice)
		joinRelay(t, alice, bob, true)
		joinRelay(t, alice, dave, false)
		alice.e.SetLocked(true)
		alice.e.SetMuted(true)
		waitFor(t, "lock signed", func() bool { return r.Srv().RelayInfo().Locked })
		token, _ := resume.NewToken()
		if kind, err := alice.e.PrepareRestart(token); err != nil || kind != RestartHost {
			t.Fatalf("%v %v", kind, err)
		}
		alice.e.CloseForUpdate()
		alice.cfg.Close()
		// the room goes on without the owner while the new process starts
		for _, n := range []*node{bob, dave} {
			n := n
			waitFor(t, "away during the update", func() bool { s := n.e.Snapshot(); return s.OwnerAway && s.Phase == PhaseConnected })
		}
		hears(t, bob, dave, "Bob hears Dave during the update")
		alice2 := newNodeAt(t, "Alice", dir, true, nil, false)
		if k, err := alice2.e.ResumeAfterUpdate(token); err != nil || k != RestartHost {
			t.Fatalf("%v %v", k, err)
		}
		alice2.waitPhase(PhaseConnected)
		for _, n := range []*node{bob, dave} {
			n := n
			waitFor(t, "hosted again", func() bool { s := n.e.Snapshot(); return !s.OwnerAway && len(s.Users) == 3 })
		}
		if !alice2.e.Snapshot().Host.Locked || !r.Srv().RelayInfo().Locked {
			t.Fatal("the lock was lost in the update")
		}
		if !alice2.e.Snapshot().Muted {
			t.Fatal("mute was lost in the update")
		}
		if alice2.e.Snapshot().Host.Relay.ID != rv.ID {
			t.Fatal("another relay")
		}
		// the guest allowed once is still known: no new approval
		if n := len(alice2.e.Snapshot().Host.Pending); n != 0 {
			t.Fatalf("%d waiting", n)
		}
		hears(t, dave, bob, "Dave hears Bob")
		_ = rv
	})
}

func TestRelayMemberUpdateRestartRejoins(t *testing.T) {
	bubble(t, func(t *testing.T) {
		r := newRelay(t, relaytest.Options{})
		alice := newNode(t, "Alice", nil)
		dir := filepath.Join(t.TempDir(), "bob")
		bob := newNodeAt(t, "Bob", dir, true, nil, false)
		carol := newNode(t, "Carol", nil)
		claimAndHost(t, r, alice)
		joinRelay(t, alice, bob, true)
		joinRelay(t, alice, carol, true)
		bob.e.SetMuted(true)
		alice.e.Leave() // the update happens while the owner is away
		waitFor(t, "away", func() bool { return bob.e.Snapshot().OwnerAway })
		token, _ := resume.NewToken()
		if kind, err := bob.e.PrepareRestart(token); err != nil || kind != RestartGuest {
			t.Fatalf("%v %v", kind, err)
		}
		bob.e.CloseForUpdate()
		bob.cfg.Close()
		bob2 := newNodeAt(t, "Bob", dir, true, nil, false)
		if k, err := bob2.e.ResumeAfterUpdate(token); err != nil || k != RestartGuest {
			t.Fatalf("%v %v", k, err)
		}
		bob2.waitPhase(PhaseConnected)
		waitFor(t, "away and in the room", func() bool { s := bob2.e.Snapshot(); return s.OwnerAway && len(s.Users) == 2 })
		if !bob2.e.Snapshot().Muted {
			t.Fatal("mute was lost")
		}
		waitFor(t, "audio streams", func() bool { return bob2.fac.r() != nil && bob2.fac.c() != nil })
		hears(t, bob2, carol, "Bob hears Carol again")
		bob2.e.SetMuted(false)
		hears(t, carol, bob2, "Carol hears Bob again")
	})
}

// fullNode can share its screen and play music.
func fullNode(t *testing.T, name string, snd *synthMusic, smtc *fakeSMTC) *node {
	t.Helper()
	b, _ := synthBackend()
	return newNodeAt(t, name, t.TempDir(), false, nil, false, func(o *Options) {
		o.ShareBackend = b
		o.MusicSource = snd.start
		o.MusicMedia = smtc
		o.MusicApps = func() ([]MusicApp, error) {
			return []MusicApp{{PID: spotifyPID, Exe: "Spotify.exe", Name: "Spotify", Active: true}}, nil
		}
		o.MusicWindowTitle = func(string) string { return "" }
	})
}

// A screen share and music go on through both transitions of the owner, and
// people can start watching while the owner is away.
func TestRelayShareAndMusicSurviveTheOwnerLeavingAndReturning(t *testing.T) {
	bubble(t, func(t *testing.T) {
		requireVideo(t)
		r := newRelay(t, relaytest.Options{})
		snd := &synthMusic{}
		smtc := &fakeSMTC{t: media.Track{AppID: "Spotify.exe", Title: "Blue Monday", Artist: "New Order", Playing: true}}
		alice := fullNode(t, "Alice", &synthMusic{}, &fakeSMTC{})
		bob := fullNode(t, "Bob", snd, smtc)
		carol := fullNode(t, "Carol", &synthMusic{}, &fakeSMTC{})
		dave := fullNode(t, "Dave", &synthMusic{}, &fakeSMTC{})
		claimAndHost(t, r, alice)
		joinRelay(t, alice, bob, true)
		joinRelay(t, alice, carol, true)
		joinRelay(t, alice, dave, false)
		kw := watchKeys(t, alice, bob, carol, dave)
		for _, n := range []*node{alice, bob, carol, dave} {
			waitCaps(t, n)
			waitMusicCaps(t, n)
		}
		bobID := alice.uid("Bob")
		if err := bob.e.StartShare("s1", "auto", true); err != nil {
			t.Fatal(err)
		}
		if err := bob.e.StartMusic(spotifyPID); err != nil {
			t.Fatal(err)
		}
		if err := carol.e.Watch(bobID, true); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "Carol sees Bob's screen", func() bool { img, _, _ := carol.e.VideoFrame(bobID); return img != nil })
		waitFor(t, "Carol hears the music", func() bool { l, _ := carol.fac.r().record(200 * time.Millisecond); return tone(l, 523) > 0.1 })
		live := func(n *node) bool {
			_, st, _ := n.e.VideoFrame(bobID)
			return st.State == share.ViewerLive
		}
		frames := func(n *node) uint64 { _, _, g := n.e.VideoFrame(bobID); return g }

		// the owner leaves
		alice.e.Leave()
		for _, n := range []*node{bob, carol, dave} {
			n := n
			waitFor(t, "away", func() bool { return n.e.Snapshot().OwnerAway })
		}
		g0 := frames(carol)
		waitFor(t, "Carol still gets pictures", func() bool { return frames(carol) > g0+10 && live(carol) })
		waitFor(t, "Carol still hears the music", func() bool { l, _ := carol.fac.r().record(200 * time.Millisecond); return tone(l, 523) > 0.1 })
		// Dave starts to watch while the owner is away: the share key comes over the away channel
		if err := dave.e.Watch(bobID, true); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "Dave sees Bob's screen", func() bool { img, _, _ := dave.e.VideoFrame(bobID); return img != nil && live(dave) })
		waitFor(t, "Dave hears the music", func() bool { l, _ := dave.fac.r().record(200 * time.Millisecond); return tone(l, 523) > 0.1 })
		// a watcher leaves: the share key is replaced, the rest goes on
		if err := carol.e.Watch(bobID, false); err != nil {
			t.Fatal(err)
		}
		gd := frames(dave)
		waitFor(t, "Dave still gets pictures", func() bool { return frames(dave) > gd+10 })

		// the owner returns and watches too
		if err := alice.e.HostOnRelay(alice.e.Relays()[0].ID); err != nil {
			t.Fatal(err)
		}
		alice.waitPhase(PhaseConnected)
		for _, n := range []*node{bob, carol, dave} {
			n := n
			waitFor(t, "hosted", func() bool { s := n.e.Snapshot(); return !s.OwnerAway && len(s.Users) == 4 })
		}
		gd = frames(dave)
		waitFor(t, "Dave still gets pictures after the owner returned", func() bool { return frames(dave) > gd+10 && live(dave) })
		waitFor(t, "Alice hears the music", func() bool { l, _ := alice.fac.r().record(200 * time.Millisecond); return tone(l, 523) > 0.1 })
		if err := alice.e.Watch(alice.uid("Bob"), true); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "Alice sees Bob's screen", func() bool { img, _, _ := alice.e.VideoFrame(alice.uid("Bob")); return img != nil })
		kw.Check()
	})
}

// A room hosted on the owner's PC moves to a relay: the remembered members that
// are connected get the signed move, save it, and join the relay without a new
// invite and without a new approval.
func TestRelayMoveOfALocalRoom(t *testing.T) {
	bubble(t, func(t *testing.T) {
		r := newRelay(t, relaytest.Options{})
		alice := newNode(t, "Alice", nil)
		bob := newNode(t, "Bob", nil)
		carol := newNode(t, "Carol", nil)
		room(t, alice, bob, carol)
		// Bob is remembered, Carol was allowed once
		alice.e.firstMembers().AddIdentity(bob.e.identKey(), "Bob", bob.e.ident.SignPublic(), time.Now())
		v, err := alice.e.ClaimRelay(relayAddr(t, r), r.ClaimCode, "Home relay")
		if err != nil {
			t.Fatal(err)
		}
		old := bob.e.Rooms()[0]
		bob.e.SetUserVolume(bob.uid("Alice"), 150) // kept per host key; must survive the move
		oldPref := config.UserKey(old.HostKey, "Alice")
		if bob.cfg.Get().User(oldPref).Percent != 150 {
			t.Fatal("setup: volume not stored")
		}
		if err := alice.e.AnnounceRelayMove(v.ID); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "Bob's saved room moved", func() bool {
			rs := bob.e.Rooms()
			return len(rs) == 1 && rs[0].Relay && rs[0].HostKey == r.Addr.Key && rs[0].MoveVersion > 0
		})
		moved := bob.e.Rooms()[0]
		if moved.Label != old.Label || !moved.LastJoined.Equal(old.LastJoined) {
			t.Fatalf("the saved room lost its label or its place: %q %v -> %q %v", old.Label, old.LastJoined, moved.Label, moved.LastJoined)
		}
		if got := bob.cfg.Get().User(config.UserKey(moved.HostKey, "Alice")); got.Percent != 150 {
			t.Fatalf("the volume of Alice did not move with the room: %+v", got)
		}
		if _, still := bob.cfg.Get().Users[oldPref]; still {
			t.Fatal("the old volume entry is still there")
		}
		// The old session still runs: what is changed now belongs to the moved room.
		bob.e.SetUserVolume(bob.uid("Alice"), 70)
		bob.e.SetMusicVolume(60)
		if g := bob.cfg.Get(); g.User(config.UserKey(moved.HostKey, "Alice")).Percent != 70 || g.User(config.MusicPrefKey(moved.HostKey)).Percent != 60 {
			t.Fatalf("a volume changed after the move was lost: %+v", g.Users)
		}
		if moved.RoomID != old.RoomID || moved.HostSign != old.HostSign || moved.HostDevice != old.HostDevice {
			t.Fatal("the move changed who the owner is")
		}
		// Carol, allowed once, gets the move too (she is connected), but her room
		// is the same kind of record; it does not matter for her: she is not remembered.
		alice.e.Leave()
		waitFor(t, "room closed", func() bool { return bob.e.Snapshot().Phase == PhaseIdle })
		if err := alice.e.HostOnRelay(v.ID); err != nil {
			t.Fatal(err)
		}
		alice.waitPhase(PhaseConnected)
		waitFor(t, "the relay holds the member list", func() bool { return r.Srv().RelayInfo().RegistryVersion > 0 })
		rejoinRoom(t, bob, moved.ID())
		bob.waitPhase(PhaseConnected)
		if n := len(alice.e.Snapshot().Host.Pending); n != 0 {
			t.Fatalf("%d waiting for approval", n)
		}
		waitFor(t, "hosted by the owner on the relay", func() bool { s := bob.e.Snapshot(); return !s.OwnerAway && len(s.Users) == 2 })
		// a later local session hands the move to a member that missed it, and an
		// old move (lower version) does not move a room again
		if got := bob.e.Rooms(); len(got) != 1 || got[0].MoveVersion != moved.MoveVersion {
			t.Fatalf("rooms %+v", got)
		}
	})
}

// settle waits until none of the nodes has changed its sealing key for a while
// (the keys of a room settle some time after the last person joined: a joined
// member's channels finish and the owner signs one more list).
func settle(t *testing.T, nodes ...*node) {
	t.Helper()
	last := make([]uint64, len(nodes))
	stable := time.Now()
	waitFor(t, "keys to settle", func() bool {
		changed := false
		for i, n := range nodes {
			if k := n.roomKey(); k != last[i] {
				last[i], changed = k, true
			}
		}
		if changed {
			stable = time.Now()
		}
		return time.Since(stable) > 1500*time.Millisecond
	})
}

// A removed member holds the keys it had; what the others seal after the
// removal does not open with them (the owner present).
func TestRelayRemovedMemberCannotOpenAnythingAfterTheRekey(t *testing.T) {
	bubble(t, func(t *testing.T) {
		var mu sync.Mutex
		var toCarol [][]byte
		var carolUID atomic.Int32
		carolUID.Store(-1)
		tap := func(toServer bool, uid uint8, p []byte) {
			if !toServer && len(p) > 0 && p[0] == proto.MsgVoiceS2C && int32(uid) == carolUID.Load() {
				mu.Lock()
				toCarol = append(toCarol, append([]byte(nil), p...))
				mu.Unlock()
			}
		}
		r := newRelay(t, relaytest.Options{Tap: tap})
		alice, bob, carol, dave := awayRoom(t, r)
		carolUID.Store(int32(alice.uid("Carol")))
		settle(t, alice, bob, carol, dave) // no key changes while Bob's copy is taken
		// Bob keeps what he knows, as a member that is removed but keeps its keys
		bobKeys := bob.e.cur.Load().TestDetachKeyring()
		count := func() int { mu.Lock(); defer mu.Unlock(); return len(toCarol) }
		// he could read Dave's voice until now
		dave.fac.c().setAmp(0.3)
		waitFor(t, "voice to Carol", func() bool { return count() > 10 })
		opens := func(from int) (ok, total int) {
			mu.Lock()
			defer mu.Unlock()
			for _, p := range toCarol[from:] {
				if uid, _, err := client.OpenVoiceWith(bobKeys, p); err == nil && uid == alice.uid("Dave") {
					ok++
				}
				total++
			}
			return
		}
		if ok, total := opens(0); ok == 0 {
			t.Fatalf("setup: the removed member's keys open nothing (%d of %d)", ok, total)
		}
		before := carol.roomKey()
		if err := alice.e.RemoveMember(bob.e.identKey()); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "Carol rekeyed", func() bool { return carol.roomKey() != before })
		waitFor(t, "Bob is out", func() bool { return bob.e.Snapshot().Phase == PhaseIdle })
		time.Sleep(300 * time.Millisecond) // the 5 s grace of the old key is for packets in flight; Bob's copy never expires, so check what is sealed later
		from := count()
		time.Sleep(1500 * time.Millisecond)
		ok, total := opens(from)
		if total < 20 {
			t.Fatalf("only %d packets after the removal", total)
		}
		if ok != 0 {
			t.Fatalf("the removed member opened %d of %d packets sent after the rekey", ok, total)
		}
		hears(t, carol, dave, "Carol still hears Dave")
		_ = carol
	})
}

// A member that was offline when the owner added somebody gets the newer member
// list from another member, with no owner, and saves it with the room.
func TestRelayLateMemberGetsTheNewerDocumentsFromAnotherMember(t *testing.T) {
	bubble(t, func(t *testing.T) {
		r := newRelay(t, relaytest.Options{})
		alice := newNode(t, "Alice", nil)
		bob := newNode(t, "Bob", nil)
		carol := newNode(t, "Carol", nil)
		erin := newNode(t, "Erin", nil)
		dave := newNode(t, "Dave", nil)
		claimAndHost(t, r, alice)
		joinRelay(t, alice, bob, true)
		joinRelay(t, alice, carol, true)
		// the documents are saved with the room (a member), and the guest keeps its own pass
		waitFor(t, "Bob saved the registry", func() bool { rs := bob.e.Rooms(); return len(rs) == 1 && len(rs[0].Registry) > 0 })
		carol.e.Leave()
		waitFor(t, "carol gone", func() bool { return len(alice.e.Snapshot().Users) == 2 })
		v1 := carol.e.Rooms()[0].Registry
		joinRelay(t, alice, erin, true) // registry version 2 lists Erin: Carol never saw it
		joinRelay(t, alice, dave, false)
		waitFor(t, "Dave saved his pass", func() bool { rs := dave.e.Rooms(); return len(rs) == 1 && len(rs[0].Pass) > 0 })
		waitFor(t, "Bob holds the newer registry", func() bool {
			return len(bob.e.Rooms()[0].Registry) > 0 && string(bob.e.Rooms()[0].Registry) != string(v1)
		})
		alice.e.Leave()
		waitFor(t, "away", func() bool {
			return bob.e.Snapshot().OwnerAway && erin.e.Snapshot().OwnerAway && dave.e.Snapshot().OwnerAway
		})
		rejoinRoom(t, carol, roomOf(carol))
		carol.waitPhase(PhaseConnected)
		waitFor(t, "Carol knows everybody", func() bool {
			s := carol.e.Snapshot()
			names := map[string]bool{}
			for _, u := range s.Users {
				names[u.Name] = true
			}
			return s.OwnerAway && names["Bob"] && names["Erin"] && names["Dave"]
		})
		waitFor(t, "Carol saved the newer registry", func() bool { return string(carol.e.Rooms()[0].Registry) != string(v1) })
		waitFor(t, "audio streams", func() bool { return carol.fac.r() != nil && carol.fac.c() != nil })
		hears(t, carol, erin, "Carol hears Erin")
		hears(t, erin, carol, "Erin hears Carol")
	})
}

func TestRelayClaimErrorsAndSavedRelays(t *testing.T) {
	bubble(t, func(t *testing.T) {
		r := newRelay(t, relaytest.Options{})
		dir := filepath.Join(t.TempDir(), "alice")
		alice := newNodeAt(t, "Alice", dir, true, nil, false)
		if _, err := alice.e.ClaimRelay("not an address", "AAAA-AAAA-AAAA-AAAA", ""); err != ErrBadRelayAddress {
			t.Fatalf("bad address: %v", err)
		}
		// a wrong code gets no answer from the relay: the app says so
		if _, err := alice.e.ClaimRelay(relayAddr(t, r), "AAAA-AAAA-AAAA-AAAA", ""); err != ErrRelayUnreachable {
			t.Fatalf("wrong code: %v", err)
		}
		if len(alice.e.Relays()) != 0 {
			t.Fatal("a relay was saved after a failed claim")
		}
		v, err := alice.e.ClaimRelay(relayAddr(t, r), r.ClaimCode, "  Mine ")
		if err != nil || v.Label != "Mine" {
			t.Fatalf("%+v %v", v, err)
		}
		// the code is single use
		bob := newNode(t, "Bob", nil)
		if _, err := bob.e.ClaimRelay(relayAddr(t, r), r.ClaimCode, ""); err != ErrRelayUnreachable {
			t.Fatalf("second use of the code: %v", err)
		}
		// saved on disk with no secret, and still there after a restart of the app
		raw, err := os.ReadFile(filepath.Join(dir, "relays.json"))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), r.ClaimCode) || strings.Contains(strings.ToLower(string(raw)), "private") {
			t.Fatalf("relays.json holds a secret: %s", raw)
		}
		alice.e.Close()
		alice2 := newNodeAt(t, "Alice", dir, true, nil, false)
		rs := alice2.e.Relays()
		if len(rs) != 1 || rs[0].ID != v.ID || rs[0].Label != "Mine" || rs[0].Address != v.Address {
			t.Fatalf("relays after a restart: %+v", rs)
		}
		if err := alice2.e.SetRelayLabel(v.ID, "Renamed"); err != nil || alice2.e.Relays()[0].Label != "Renamed" {
			t.Fatal(err)
		}
		if err := alice2.e.HostOnRelay("00"); err != ErrNoRelay {
			t.Fatalf("unknown relay: %v", err)
		}
		// hosting opens no port of this PC and starts no forwarder
		if err := alice2.e.HostOnRelay(v.ID); err != nil {
			t.Fatal(err)
		}
		alice2.waitPhase(PhaseConnected)
		alice2.e.mu.Lock()
		hasServer := alice2.e.srv != nil
		alice2.e.mu.Unlock()
		if hasServer {
			t.Fatal("a local forwarder runs in relay mode")
		}
		if err := alice2.e.ForgetRelay(v.ID); err != ErrBusy {
			t.Fatalf("forgetting the relay that is in use: %v", err)
		}
		alice2.e.Leave()
		if err := alice2.e.ForgetRelay(v.ID); err != nil || len(alice2.e.Relays()) != 0 {
			t.Fatal(err)
		}
	})
}

func TestRelayHostControls(t *testing.T) {
	bubble(t, func(t *testing.T) {
		r := newRelay(t, relaytest.Options{})
		alice := newNode(t, "Alice", nil)
		bob := newNode(t, "Bob", nil)
		carol := newNode(t, "Carol", nil)
		erin := newNode(t, "Erin", nil)
		claimAndHost(t, r, alice)
		joinRelay(t, alice, bob, true)
		joinRelay(t, alice, carol, true)

		// deny
		code, err := alice.e.CreateInvite(time.Hour, 1)
		if err != nil {
			t.Fatal(err)
		}
		if err := erin.e.Join(code); err != nil {
			t.Fatal(err)
		}
		erin.waitPhase(PhaseWaiting)
		waitFor(t, "erin waits", func() bool { return len(alice.e.Snapshot().Host.Pending) == 1 })
		if err := alice.e.Deny(alice.e.Snapshot().Host.Pending[0].ID); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "erin denied", func() bool { s := erin.e.Snapshot(); return s.Phase == PhaseIdle && s.EndReason == client.ReasonDenied })

		// invites: shown, copyable again, revocable
		code2, _ := alice.e.CreateInvite(time.Hour, 3)
		var id [8]byte
		waitFor(t, "the invite is listed and its code can be copied again", func() bool {
			for _, i := range alice.e.Snapshot().Host.Invites {
				if c, ok := alice.e.InviteCode(i.ID); ok && c == code2 {
					id = i.ID
					return true
				}
			}
			return false
		})
		alice.e.RevokeInvite(id)
		waitFor(t, "invite gone", func() bool {
			for _, i := range alice.e.Snapshot().Host.Invites {
				if i.ID == id {
					return false
				}
			}
			return true
		})

		// server mute
		bobID := alice.uid("Bob")
		if err := alice.e.SetServerMuted(bobID, true); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "Bob muted for everyone", func() bool { u, _ := carol.userByName("Bob"); return u.ServerMuted })
		bob.fac.c().setAmp(0.3)
		time.Sleep(600 * time.Millisecond)
		if v := carol.fac.r().avg(500 * time.Millisecond); v > 0.005 {
			t.Fatalf("Carol hears a server-muted Bob: %v", v)
		}
		if err := alice.e.SetServerMuted(bobID, false); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "Carol hears Bob", func() bool { return carol.fac.r().avg(200*time.Millisecond) > 0.03 })
		bob.fac.c().setAmp(0)

		// rules: the owner's choices reach the relay as signed rules and apply while the owner is away
		rv := alice.e.Snapshot().Host.Relay.RulesVersion
		alice.e.SetSharePolicy(config.PolicyHost)
		alice.e.SetShareUploadLimit(2500)
		alice.e.SetLocked(true)
		waitFor(t, "rules signed and pushed", func() bool { return alice.e.Snapshot().Host.Relay.RulesVersion > rv && r.Srv().RelayInfo().Locked })
		waitFor(t, "Bob may not share", func() bool { c := bob.e.Snapshot().ShareCaps; return c.Supported && !c.MayShare })
		alice.e.Leave()
		waitFor(t, "away", func() bool { return bob.e.Snapshot().OwnerAway })
		if c := bob.e.Snapshot().ShareCaps; c.MayShare {
			t.Fatal("the rules were not kept while the owner is away")
		}
		// locked: a new invite (the owner is away, so none can be used; once back, the lock keeps new people out)
		if err := alice.e.HostOnRelay(alice.e.Relays()[0].ID); err != nil {
			t.Fatal(err)
		}
		alice.waitPhase(PhaseConnected)
		waitFor(t, "lock kept", func() bool { return alice.e.Snapshot().Host.Locked && r.Srv().RelayInfo().Locked })
		code3, err := alice.e.CreateInvite(time.Hour, 1)
		if err != nil {
			t.Fatal(err)
		}
		if err := erin.e.Join(code3); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "erin refused by the lock", func() bool { s := erin.e.Snapshot(); return s.Phase == PhaseIdle && s.EndReason == client.ReasonLocked })
	})
}

// The owner ends the pass of a guest it kicks, and of one that leaves: the
// registry it signs lists it (pushed before the kick), the relay refuses it, a
// restart of the app keeps it, and the same person can be allowed again.
func TestRelayEndsTheGuestPassOnKickAndOnLeave(t *testing.T) {
	bubble(t, func(t *testing.T) {
		r := newRelay(t, relaytest.Options{})
		alice, bob, _, dave := awayRoom(t, r)
		_ = bob
		daveKey := dave.e.identKey()
		passOf := func() *e2e.GuestPass {
			alice.e.rh.mu.Lock()
			defer alice.e.rh.mu.Unlock()
			gp, err := e2e.VerifyGuestPass(alice.e.rh.guests[daveKey].pass, alice.e.rh.room.ID(), alice.e.rh.id.Ed25519)
			if err != nil {
				t.Fatal(err)
			}
			return gp
		}
		id1 := passOf()
		if err := alice.e.Kick(alice.uid("Dave")); err != nil {
			t.Fatal(err)
		}
		if !alice.e.rh.docs.PassEnded(id1) {
			t.Fatal("the pass of the kicked guest is not dead")
		}
		waitFor(t, "Dave is out", func() bool { return dave.e.Snapshot().Phase == PhaseIdle })
		_, reg := alice.e.rh.docs.Registry()
		if r.Srv().RelayInfo().RegistryVersion < reg.Version || r.Srv().RelayInfo().Passes != 0 {
			t.Fatalf("the relay holds registry %d (want %d), %d passes", r.Srv().RelayInfo().RegistryVersion, reg.Version, r.Srv().RelayInfo().Passes)
		}
		waitRefused(t, dave, roomOf(dave))
		// allowed again with a new pass
		joinRelay(t, alice, dave, false)
		id2 := passOf()
		if id2.ID == id1.ID {
			t.Fatal("the same pass again")
		}
		// the guest leaves: its PassEnd reaches the owner's app, which lists the pass
		dave.e.Leave()
		waitFor(t, "the pass of the guest that left is dead", func() bool { return alice.e.rh.docs.PassEnded(id2) })
		waitFor(t, "the relay holds that registry", func() bool {
			_, reg := alice.e.rh.docs.Registry()
			return r.Srv().RelayInfo().RegistryVersion >= reg.Version
		})
		// a restart of the owner's app keeps the list
		alice.e.Leave()
		waitFor(t, "owner gone", func() bool { return alice.e.Snapshot().Phase == PhaseIdle })
		rejoinHost := func() {
			waitFor(t, "owner can host", func() bool { return alice.e.HostOnRelay(alice.e.Relays()[0].ID) != ErrBusy })
		}
		rejoinHost()
		alice.waitPhase(PhaseConnected)
		if !alice.e.rh.docs.PassEnded(id1) || !alice.e.rh.docs.PassEnded(id2) {
			t.Fatal("the ended passes were lost in a restart of the owner's app")
		}
	})
}

// The owner's app restarted: the guest it allowed once is known again (the
// passes that live are kept), and if the app has lost track of it anyway,
// kicking it still ends the pass the guest shows the session.
func TestRelayKickAfterARestartEndsThePassTheGuestShows(t *testing.T) {
	bubble(t, func(t *testing.T) {
		r := newRelay(t, relaytest.Options{})
		alice, _, _, dave := awayRoom(t, r)
		alice.e.rh.mu.Lock()
		gp, err := e2e.VerifyGuestPass(alice.e.rh.guests[dave.e.identKey()].pass, alice.e.rh.room.ID(), alice.e.rh.id.Ed25519)
		alice.e.rh.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		alice.e.Leave()
		waitFor(t, "away", func() bool { return dave.e.Snapshot().OwnerAway })
		waitFor(t, "owner can host", func() bool { return alice.e.HostOnRelay(alice.e.Relays()[0].ID) != ErrBusy })
		alice.waitPhase(PhaseConnected)
		waitFor(t, "Dave is listed again", func() bool { _, ok := alice.userByName("Dave"); return ok })
		alice.e.rh.mu.Lock()
		restored := len(alice.e.rh.guests)
		clear(alice.e.rh.guests) // the app loses track of the guest
		alice.e.rh.mu.Unlock()
		if restored != 1 {
			t.Fatalf("the new relay host knows %d guests, want the one it allowed", restored)
		}
		if err := alice.e.Kick(alice.uid("Dave")); err != nil {
			t.Fatal(err)
		}
		if !alice.e.rh.docs.PassEnded(gp) {
			t.Fatal("the pass the guest showed was not ended")
		}
	})
}

func TestUniqueNameInFoldsLookalikes(t *testing.T) {
	taken := map[string]bool{proto.NameKey("علی"): true, proto.NameKey("Alex"): true, proto.NameKey("user3"): true}
	for in, want := range map[string]string{
		"علي":        "علي (2)",
		"Аlех":       "Аlех (2)", // Cyrillic А, е, х
		"ALEX":       "ALEX (2)",
		"user\u0663": "user\u0663 (2)",
		"Bob":        "Bob",
	} {
		if got := uniqueNameIn(in, taken); got != want {
			t.Errorf("%q -> %q, want %q", in, got, want)
		}
	}
}

// The guest of an earlier run, which left for good while the owner was away, is
// known again when the owner hosts the room the next time (the passes that live
// are kept), and the usual rule ends its pass when the guest is gone: no pass of
// an earlier run stays alive for ever just because nobody remembered it.
func TestRelayPassOfAnEarlierRunEndsWhenItsGuestIsGone(t *testing.T) {
	bubble(t, func(t *testing.T) {
		r := newRelay(t, relaytest.Options{})
		alice, bob, _, dave := awayRoom(t, r)
		alice.e.rh.mu.Lock()
		gp, err := e2e.VerifyGuestPass(alice.e.rh.guests[dave.e.identKey()].pass, alice.e.rh.room.ID(), alice.e.rh.id.Ed25519)
		alice.e.rh.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		relayID := alice.e.Relays()[0].ID
		alice.e.Leave()
		waitFor(t, "away", func() bool { return bob.e.Snapshot().OwnerAway })
		dave.e.Leave() // the guest leaves for good, and the owner is not there to hear it
		waitFor(t, "Dave is out", func() bool { return dave.e.Snapshot().Phase == PhaseIdle })
		if err := alice.e.HostOnRelay(relayID); err != nil {
			t.Fatal(err)
		}
		alice.waitPhase(PhaseConnected)
		alice.e.rh.mu.Lock()
		known := len(alice.e.rh.guests)
		alice.e.rh.mu.Unlock()
		if known != 1 && !alice.e.rh.docs.PassEnded(gp) {
			t.Fatalf("the new relay host knows %d guests", known)
		}
		// The guest has been gone for guestGoneAfter (3 min) of this run of the app
		// before the owner gives up on it, to the second the owner looks.
		gone := time.Duration(guestGoneAfter.Load())
		took := waitWithin(t, gone+10*time.Second, "the pass of the guest that is gone is dead", func() bool { return alice.e.rh.docs.PassEnded(gp) })
		if took < gone-time.Second || took > gone+2*time.Second {
			t.Fatalf("the pass of the guest was ended after %v, want %v", took, gone)
		}
		waitFor(t, "the relay holds the registry that says so", func() bool {
			_, reg := alice.e.rh.docs.Registry()
			return reg != nil && reg.EndsPass(gp) && r.Srv().RelayInfo().RegistryVersion >= reg.Version
		})
	})
}

// Removing a person from the room's members also ends a guest pass the person
// holds: the registry that removes it is pushed, then the one that ends the pass,
// and the person is out. Without it the pass would let it back in.
func TestRelayRemovingAPersonEndsItsGuestPassToo(t *testing.T) {
	bubble(t, func(t *testing.T) {
		r := newRelay(t, relaytest.Options{})
		alice, _, _, dave := awayRoom(t, r)
		daveKey := dave.e.identKey()
		alice.e.rh.mu.Lock()
		gp, err := e2e.VerifyGuestPass(alice.e.rh.guests[daveKey].pass, alice.e.rh.room.ID(), alice.e.rh.id.Ed25519)
		alice.e.rh.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		if err := alice.e.RemoveMember(daveKey); err != nil {
			t.Fatal(err)
		}
		if !alice.e.rh.docs.PassEnded(gp) {
			t.Fatal("the pass of the removed person lives")
		}
		alice.e.rh.mu.Lock()
		still := alice.e.rh.guests[daveKey] != nil
		alice.e.rh.mu.Unlock()
		if still {
			t.Fatal("the removed person is still known as a guest, and would be listed again")
		}
		waitFor(t, "Dave is out", func() bool { return dave.e.Snapshot().Phase == PhaseIdle })
		waitFor(t, "the relay holds no pass", func() bool { return r.Srv().RelayInfo().Passes == 0 })
	})
}

// A person that held a pass and is now remembered loses the pass: it is the
// registry that admits it from then on.
func TestRelayRememberingAPersonEndsItsOldGuestPass(t *testing.T) {
	bubble(t, func(t *testing.T) {
		r := newRelay(t, relaytest.Options{})
		alice, bob, _, _ := awayRoom(t, r)
		bobKey := bob.e.identKey()
		m, ok := alice.e.rh.members().Get(bobKey)
		if !ok {
			t.Fatal("Bob is not remembered")
		}
		if err := alice.e.RemoveMember(bobKey); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "Bob is out", func() bool { return bob.e.Snapshot().Phase == PhaseIdle })
		// an earlier "allow once" of Bob, as the owner's app still knows it
		ident := e2e.PublicIdentity{X25519: bobKey, Ed25519: m.Sign}
		signed, id, err := alice.e.rh.docs.IssuePass(ident, "Bob")
		if err != nil {
			t.Fatal(err)
		}
		gp, err := e2e.VerifyGuestPass(signed, alice.e.rh.room.ID(), alice.e.rh.id.Ed25519)
		if err != nil {
			t.Fatal(err)
		}
		alice.e.rh.mu.Lock()
		alice.e.rh.guests[bobKey] = &guestInfo{name: "Bob", sign: m.Sign, pass: signed, id: id, seen: time.Now()}
		alice.e.rh.mu.Unlock()
		joinRelay(t, alice, bob, true)
		if !alice.e.rh.docs.PassEnded(gp) {
			t.Fatal("the old pass of a person who is remembered lives")
		}
		alice.e.rh.mu.Lock()
		still := alice.e.rh.guests[bobKey] != nil
		alice.e.rh.mu.Unlock()
		if still {
			t.Fatal("the old pass is still kept")
		}
	})
}

// The passes of the people allowed once come back when the owner hosts again,
// after an update restart (whose carry names the same passes) and on another
// relay (the room moved): once each, with no duplicates, and the new relay is
// not made to hold a pass it never admitted.
func TestRelayGuestPassesComeBackOnceAfterARestartAndOnAnotherRelay(t *testing.T) {
	bubble(t, func(t *testing.T) {
		r := newRelay(t, relaytest.Options{})
		dir := filepath.Join(t.TempDir(), "host")
		alice := newNodeAt(t, "Alice", dir, true, nil, false)
		bob := newNode(t, "Bob", nil)
		dave := newNode(t, "Dave", nil)
		rv := claimAndHost(t, r, alice)
		joinRelay(t, alice, bob, true)
		joinRelay(t, alice, dave, false)
		daveKey := dave.e.identKey()
		alice.e.rh.mu.Lock()
		id := alice.e.rh.guests[daveKey].id
		alice.e.rh.mu.Unlock()
		guestsOf := func(n *node) (int, e2e.PassID) {
			n.e.rh.mu.Lock()
			defer n.e.rh.mu.Unlock()
			var got e2e.PassID
			if g := n.e.rh.guests[daveKey]; g != nil {
				got = g.id
			}
			return len(n.e.rh.guests), got
		}

		// an update restart: the carry and the file name the same pass
		token, _ := resume.NewToken()
		if kind, err := alice.e.PrepareRestart(token); err != nil || kind != RestartHost {
			t.Fatalf("%v %v", kind, err)
		}
		alice.e.CloseForUpdate()
		alice.cfg.Close()
		waitFor(t, "away during the update", func() bool { s := dave.e.Snapshot(); return s.OwnerAway && s.Phase == PhaseConnected })
		alice2 := newNodeAt(t, "Alice", dir, true, nil, false)
		if k, err := alice2.e.ResumeAfterUpdate(token); err != nil || k != RestartHost {
			t.Fatalf("%v %v", k, err)
		}
		alice2.waitPhase(PhaseConnected)
		if n, got := guestsOf(alice2); n != 1 || got != id {
			t.Fatalf("after the update restart the app knows %d guests, Dave's pass %v (want 1 and the same pass)", n, got == id)
		}
		if n := len(alice2.e.rh.docs.LivePasses()); n != 1 {
			t.Fatalf("%d live passes", n)
		}

		// the room moves to another relay: the pass is known there too, and it is not
		// ended just because the other relay never saw the guest (that is the usual
		// rule, three minutes of absence)
		r2 := newRelay(t, relaytest.Options{Listen: "10.0.0.1:7789"})
		v2, err := alice2.e.ClaimRelay(relayAddr(t, r2), r2.ClaimCode, "Second relay")
		if err != nil {
			t.Fatal(err)
		}
		alice2.e.Leave()
		waitFor(t, "owner gone", func() bool { return alice2.e.Snapshot().Phase == PhaseIdle })
		waitFor(t, "owner can host", func() bool { return alice2.e.HostOnRelay(v2.ID) != ErrBusy })
		alice2.waitPhase(PhaseConnected)
		if n, got := guestsOf(alice2); n != 1 || got != id {
			t.Fatalf("on the other relay the app knows %d guests, Dave's pass %v", n, got == id)
		}
		_ = rv
	})
}

// dirState lists every file under dir with its size and time, to tell whether
// anything was written into it.
func dirState(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	err := filepath.Walk(dir, func(p string, fi os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		fmt.Fprintf(&b, "%s %d %d\n", p, fi.Size(), fi.ModTime().UnixNano())
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// A guest who leaves says so (passEnded), and the owner ends its pass on a
// goroutine of its own: that writes the pass list and the registry into the data folder. Close
// must wait for it. Otherwise a write can land after Close returned, and the
// folder cannot be removed ("directory is not empty") or, in the app, the file is
// written while the next run starts.
func TestRelayCloseWaitsForAGuestPassEnding(t *testing.T) {
	bubble(t, func(t *testing.T) {
		r := newRelay(t, relaytest.Options{})
		alice := newNode(t, "Alice", nil)
		dave := newNode(t, "Dave", nil)
		claimAndHost(t, r, alice)
		joinRelay(t, alice, dave, false)
		dir := alice.e.opt.DataDir
		before := dirState(t, dir)

		// The pass ending is slowed down, so it is still running when Close is called.
		var started atomic.Int32
		slow := func() {
			started.Add(1)
			time.Sleep(500 * time.Millisecond)
		}
		endPassHook.Store(&slow)
		t.Cleanup(func() { endPassHook.Store(nil) })
		// What the owner does when the guest says it leaves, without the network in between.
		key := dave.e.identKey()
		alice.e.rh.mu.Lock()
		id := alice.e.rh.guests[key].id
		alice.e.rh.mu.Unlock()
		alice.e.rh.passEnded(id, key)
		waitFor(t, "the pass ending starts", func() bool { return started.Load() > 0 })

		alice.e.Close()
		closed := dirState(t, dir)
		time.Sleep(900 * time.Millisecond)
		if later := dirState(t, dir); later != closed {
			t.Fatalf("the data folder changed after Close returned:\n%s\nthen:\n%s", closed, later)
		}
		if closed == before {
			t.Fatal("the pass ending wrote nothing, so the test proves nothing")
		}
	})
}
