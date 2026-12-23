package engine

import (
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"squadvoice/internal/e2e"
	"squadvoice/internal/hostroom"
	"squadvoice/internal/memnet"
	"squadvoice/internal/proto"
	"squadvoice/internal/relay/relaytest"
	"squadvoice/internal/relayctl"
	"squadvoice/internal/udpsock"
)

// Owning several rooms (docs/14, 14.13): approving in rooms the owner is not
// in, and managing rooms.

// house is a relay with two rooms, made by the engine itself, and the owner's
// app, which is left hosting nothing.
type house struct {
	r             *relaytest.Relay
	host          *node
	dir           string
	rv            RelayView
	first, second e2e.RoomID
	// step, if set, is Options.approveStep of the owner's app.
	step *atomic.Pointer[func(string) bool]
}

func (h *house) app(t *testing.T, opts ...func(*Options)) *node {
	t.Helper()
	all := append([]func(*Options){func(o *Options) {
		o.RoomCreation = true
		o.approveStep = func(s string) bool {
			f := h.step.Load()
			return f != nil && (*f)(s)
		}
	}}, opts...)
	return newNodeAt(t, "Alice", h.dir, true, nil, false, all...)
}

func newHouse(t *testing.T, o relaytest.Options) *house {
	t.Helper()
	h := &house{r: newRelay(t, o), dir: filepath.Join(t.TempDir(), "host"), step: &atomic.Pointer[func(string) bool]{}}
	h.host = h.app(t)
	h.rv = claimAndHost(t, h.r, h.host)
	h.host.e.Leave()
	h.first = h.host.e.firstRoomID()
	var err error
	if h.second, err = h.host.e.CreateRoom(h.rv.ID, "Games"); err != nil {
		t.Fatal(err)
	}
	h.connected(t, h.first, h.second)
	return h
}

// restart closes the owner's app and starts it again on the same data.
func (h *house) restart(t *testing.T) {
	t.Helper()
	h.host.e.Close()
	h.host.cfg.Close()
	h.host = h.app(t)
}

func (h *house) view(t *testing.T, room e2e.RoomID) RoomView {
	t.Helper()
	list, err := h.host.e.RelayRooms(h.rv.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range list {
		if v.Room == room {
			return v
		}
	}
	return RoomView{}
}

func (h *house) connected(t *testing.T, rooms ...e2e.RoomID) {
	t.Helper()
	for _, room := range rooms {
		waitFor(t, "approver connected", func() bool { return h.view(t, room).State == RoomConnected })
	}
}

// enter hosts a room.
func (h *house) enter(t *testing.T, room e2e.RoomID) {
	t.Helper()
	waitFor(t, "hosting", func() bool {
		err := h.host.e.HostRoomOnRelay(h.rv.ID, room)
		if err != nil && !errors.Is(err, ErrBusy) {
			t.Fatal(err)
		}
		return err == nil
	})
	h.host.waitPhase(PhaseConnected)
	waitFor(t, "the relay's state", func() bool { s := h.host.e.Snapshot().Host; return s != nil && s.Relay.Connected })
}

// knock makes g ask to join a room and returns the request the owner sees.
func (h *house) knock(t *testing.T, g *node, room e2e.RoomID) JoinRequest {
	t.Helper()
	code, _, err := h.host.e.CreateInviteFor(h.rv.ID, room, time.Hour, 1)
	if err != nil {
		t.Fatalf("invite: %v", err)
	}
	g.e.DismissEnded()
	waitFor(t, "free", func() bool {
		err := g.e.Join(code)
		if err != nil && !errors.Is(err, ErrBusy) {
			t.Fatal(err)
		}
		return err == nil
	})
	g.waitPhase(PhaseWaiting)
	return h.request(t, g)
}

// request waits for the request of g.
func (h *house) request(t *testing.T, g *node) JoinRequest {
	t.Helper()
	var out JoinRequest
	waitWithin(t, 30*time.Second, "the request of "+g.cfgName(), func() bool {
		for _, r := range h.host.e.Requests() {
			if r.Ref.Key == g.e.identKey() {
				out = r
				return true
			}
		}
		return false
	})
	return out
}

func (h *house) admit(t *testing.T, g *node, room e2e.RoomID, remember bool) {
	t.Helper()
	r := h.knock(t, g, room)
	if err := h.host.e.Approve(r.Ref, remember); err != nil {
		t.Fatalf("approve %s: %v", g.cfgName(), err)
	}
	g.waitPhase(PhaseConnected)
}

func (h *house) localDir(room e2e.RoomID) string {
	if room == h.first {
		return h.dir
	}
	return filepath.Join(h.dir, hostroom.RoomsDir, hex.EncodeToString(room[:]))
}

// relayDir is the relay's directory of the first or of the only further room.
func (h *house) relayDir(t *testing.T, room e2e.RoomID) string {
	t.Helper()
	if room == h.first {
		return h.r.Dir
	}
	dirs, err := filepath.Glob(filepath.Join(h.r.Dir, "rooms", "*"))
	if err != nil || len(dirs) != 1 {
		t.Fatalf("relay room directories: %v %v", dirs, err)
	}
	return dirs[0]
}

// registry is what the relay holds of a room (nil: none yet).
func (h *house) registry(t *testing.T, room e2e.RoomID) *e2e.Registry {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(h.relayDir(t, room), "registry.sig"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	ident, err := h.host.e.identity()
	if err != nil {
		t.Fatal(err)
	}
	reg, err := e2e.ParseSignedRegistry(b, ownerIdentity(ident))
	if err != nil || reg.Room != room {
		t.Fatalf("registry of the relay: %v", err)
	}
	return reg
}

// passes is the number of guest passes the relay holds as alive in a room.
func (h *house) passes(t *testing.T, room e2e.RoomID) int {
	t.Helper()
	key := h.r.Addr.Key
	if room != h.first {
		rs, err := h.host.e.relayStore()
		if err != nil {
			t.Fatal(err)
		}
		rel, _ := rs.ByID(h.rv.ID)
		sub, _ := rel.Further(room)
		key = sub.Key
	}
	return h.r.In(key).Srv().RelayInfo().Passes
}

func (h *house) localMembers(t *testing.T, room e2e.RoomID) []string {
	t.Helper()
	var r *hostroom.Room
	var err error
	if room == h.first {
		r, err = h.host.e.homes.First()
	} else {
		r, err = h.host.e.homes.Further(room)
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, m := range r.Members().List() {
		out = append(out, m.Name)
	}
	slices.Sort(out)
	return out
}

func (h *house) undoFile(room e2e.RoomID) bool {
	_, err := os.Stat(filepath.Join(h.localDir(room), hostroom.UndoFile))
	return err == nil
}

// notAdmitted checks that nothing of the person is left in a room, on either
// side.
func (h *house) notAdmitted(t *testing.T, g *node, room e2e.RoomID) {
	t.Helper()
	if n := h.localMembers(t, room); slices.Contains(n, g.cfgName()) {
		t.Fatalf("remembered: %v", n)
	}
	if reg := h.registry(t, room); reg != nil {
		if _, ok := reg.Find(g.e.identKey()); ok {
			t.Fatalf("the relay's registry holds %s", g.cfgName())
		}
	}
	if n := h.passes(t, room); n != 0 {
		t.Fatalf("%d passes alive on the relay", n)
	}
}

// cut drops everything between the owner's app and the relay.
func (h *house) cut(t *testing.T, on bool) {
	t.Helper()
	n := netOf(t)
	own, rel := n.addr(h.dir), netip.AddrFrom4([4]byte{10, 0, 0, 1})
	n.nw.SetLink(own, rel, memnet.Link{Blackout: on})
	n.nw.SetLink(rel, own, memnet.Link{Blackout: on})
}

// deaf drops what the relay sends to a guest.
func deaf(t *testing.T, g *node, on bool) {
	t.Helper()
	n := netOf(t)
	// Guests are the hosts of their data directories.
	for dir, ip := range n.hosts {
		if filepath.Base(dir) == g.cfgName() {
			n.nw.SetLink(netip.AddrFrom4([4]byte{10, 0, 0, 1}), ip, memnet.Link{Blackout: on})
			return
		}
	}
	t.Fatal("no host of " + g.cfgName())
}

func talk(t *testing.T, a, b *node) {
	t.Helper()
	waitFor(t, "audio streams", func() bool { return a.fac.r() != nil && b.fac.r() != nil && a.fac.c() != nil && b.fac.c() != nil })
	hears(t, a, b, a.cfgName()+" hears "+b.cfgName())
	hears(t, b, a, b.cfgName()+" hears "+a.cfgName())
}

// ------------------------------------------------------------------ the path

// The owner approves and refuses in the second room while in no room, and while
// in the first; in the first while in the second. Who was let in talks to the
// members there, and the owner finds them listed when it comes.
func approveFromOutside(t *testing.T, target, owner int) {
	h := newHouse(t, relaytest.Options{})
	rooms := []e2e.RoomID{{}, h.first, h.second}
	room, name := rooms[target], map[int]string{1: "Test relay", 2: "Games"}[target]
	bob, carol, erin := newNode(t, "Bob", nil), newNode(t, "Carol", nil), newNode(t, "Erin", nil)
	if owner != 0 {
		h.enter(t, rooms[owner])
	}
	h.connected(t, room)

	r := h.knock(t, bob, room)
	want := RequestRef{Relay: h.rv.ID, Room: room, ID: r.Ref.ID, Key: bob.e.identKey()}
	if r.Ref != want || r.Here || r.DuplicateName || r.Name != "Bob" || r.RoomName != name ||
		r.SafetyCode == "" || r.SafetyCode != bob.e.Snapshot().SafetyCode || len(h.host.e.Requests()) != 1 {
		t.Fatalf("request: %+v", r)
	}
	if v := h.view(t, room); v.Waiting != 1 || v.Here || v.Name != name {
		t.Fatalf("view: %+v", v)
	}
	if err := h.host.e.Approve(r.Ref, true); err != nil {
		t.Fatal(err)
	}
	bob.waitPhase(PhaseConnected)
	h.admit(t, carol, room, false)
	waitFor(t, "roster", func() bool { return len(bob.e.Snapshot().Users) == 2 && len(carol.e.Snapshot().Users) == 2 })
	talk(t, bob, carol)

	r = h.knock(t, erin, room)
	if err := h.host.e.DenyRequest(r.Ref); err != nil {
		t.Fatal(err)
	}
	erin.waitPhase(PhaseIdle)
	if err := h.host.e.Approve(r.Ref, true); err != ErrRequestGone {
		t.Fatalf("approving a refused person: %v", err)
	}
	if len(h.host.e.Requests()) != 0 || h.undoFile(room) {
		t.Fatal("something is left")
	}
	if n := h.localMembers(t, room); !slices.Equal(n, []string{"Bob"}) {
		t.Fatalf("members: %v", n)
	}

	h.host.e.Leave()
	h.enter(t, room)
	waitFor(t, "everybody", func() bool {
		return len(h.host.e.Snapshot().Users) == 3 && len(bob.e.Snapshot().Users) == 3 && len(carol.e.Snapshot().Users) == 3
	})
	s := h.host.e.Snapshot()
	if len(s.Host.Members) != 1 || s.Host.Members[0].Name != "Bob" || !s.Host.Members[0].Online || len(s.Host.Pending) != 0 {
		t.Fatalf("the owner's view: %+v", s.Host)
	}
	talk(t, h.host, bob)
	talk(t, h.host, carol)
}

func TestApprovalsSecondRoomWhileInNoRoom(t *testing.T) {
	bubble(t, func(t *testing.T) { approveFromOutside(t, 2, 0) })
}

func TestApprovalsSecondRoomWhileInTheFirst(t *testing.T) {
	bubble(t, func(t *testing.T) { approveFromOutside(t, 2, 1) })
}

func TestApprovalsFirstRoomWhileInTheSecond(t *testing.T) {
	bubble(t, func(t *testing.T) { approveFromOutside(t, 1, 2) })
}

func TestApprovalsFirstRoomWhileInNoRoom(t *testing.T) {
	bubble(t, func(t *testing.T) { approveFromOutside(t, 1, 0) })
}

// The requests of all rooms are one list, the one of the room the owner is in
// included, and the duplicate-name flag looks at the room's members.
func TestApprovalsOneList(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHouse(t, relaytest.Options{})
		bob, bob2, carol := newNode(t, "Bob", nil), newNodeAt(t, "Bob", filepath.Join(t.TempDir(), "Bob2"), false, nil, false), newNode(t, "Carol", nil)
		h.admit(t, bob, h.second, true)
		h.enter(t, h.first)
		h.knock(t, carol, h.first)
		h.knock(t, bob2, h.second)
		got := h.host.e.Requests()
		if len(got) != 2 {
			t.Fatalf("%d requests", len(got))
		}
		if got[0].Name != "Carol" {
			got[0], got[1] = got[1], got[0]
		}
		if c := got[0]; c.Name != "Carol" || !c.Here || c.Ref.Room != h.first || c.RoomName != "Test relay" || c.DuplicateName {
			t.Fatalf("here: %+v", c)
		}
		if b := got[1]; b.Name != "Bob" || b.Here || b.Ref.Room != h.second || b.RoomName != "Games" || !b.DuplicateName {
			t.Fatalf("outside: %+v", b)
		}
		// A decision on somebody else's number is refused.
		wrong := got[1].Ref
		wrong.Key = carol.e.identKey()
		if err := h.host.e.Approve(wrong, true); err != ErrRequestGone {
			t.Fatalf("approve: %v", err)
		}
		if err := h.host.e.DenyRequest(wrong); err != ErrRequestGone {
			t.Fatalf("deny: %v", err)
		}
		if err := h.host.e.Approve(got[0].Ref, false); err != nil {
			t.Fatal(err)
		}
		carol.waitPhase(PhaseConnected)
		if err := h.host.e.DenyRequest(got[1].Ref); err != nil {
			t.Fatal(err)
		}
		bob2.waitPhase(PhaseIdle)
	})
}

// A person who may only join while the owner is in the room is not made able to
// do otherwise by an approval from outside.
func TestApprovalsKeepTheSwitch(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHouse(t, relaytest.Options{})
		bob := newNode(t, "Bob", nil)
		room, err := h.host.e.homes.Further(h.second)
		if err != nil {
			t.Fatal(err)
		}
		// Remembered here with the switch off; the relay does not know them.
		ident, err := bob.e.identity()
		if err != nil {
			t.Fatal(err)
		}
		if err := room.Members().AddIdentity(ident.X25519.Public, "Bob", ident.SignPublic(), time.Now()); err != nil {
			t.Fatal(err)
		}
		if _, err := room.Members().SetNeedsOwner(ident.X25519.Public, true); err != nil {
			t.Fatal(err)
		}
		r := h.knock(t, bob, h.second)
		if err := h.host.e.Approve(r.Ref, true); err != ErrNeedsOwner {
			t.Fatalf("approve: %v", err)
		}
		if m, ok := room.Members().Get(bob.e.identKey()); !ok || !m.NeedsOwner || h.undoFile(h.second) {
			t.Fatalf("member: %+v %v", m, ok)
		}
		if err := h.host.e.Approve(r.Ref, false); err != nil {
			t.Fatalf("once: %v", err)
		}
		bob.waitPhase(PhaseConnected)
	})
}

// ------------------------------------------------------------------ undo

// A person who does not confirm is not admitted, and everything that was signed
// for them is taken back at once.
func missingReceipt(t *testing.T, remember bool) {
	h := newHouse(t, relaytest.Options{SilenceTimeout: time.Minute})
	bob := newNode(t, "Bob", nil)
	r := h.knock(t, bob, h.second)
	deaf(t, bob, true)
	if err := h.host.e.Approve(r.Ref, remember); err != ErrNoReceipt {
		t.Fatalf("approve: %v", err)
	}
	h.notAdmitted(t, bob, h.second)
	if h.undoFile(h.second) || h.view(t, h.second).UndoPending {
		t.Fatal("the record is still there")
	}
	if remember {
		// The registry with them reached the relay, and a newer one without.
		if reg := h.registry(t, h.second); reg == nil || reg.Version < 2 {
			t.Fatalf("registry: %+v", reg)
		}
	}
}

func TestApprovalsNoReceiptRemember(t *testing.T) {
	bubble(t, func(t *testing.T) { missingReceipt(t, true) })
}

func TestApprovalsNoReceiptOnce(t *testing.T) {
	bubble(t, func(t *testing.T) { missingReceipt(t, false) })
}

// failWithRelayGone approves a person who does not answer and loses the relay
// while the app waits: the undo cannot be delivered.
func failWithRelayGone(t *testing.T, h *house, g *node, remember bool) {
	t.Helper()
	r := h.knock(t, g, h.second)
	deaf(t, g, true)
	go func() {
		time.Sleep(2 * time.Second)
		h.cut(t, true)
	}()
	if err := h.host.e.Approve(r.Ref, remember); err == nil {
		t.Fatal("approved")
	}
	if !h.undoFile(h.second) || !h.view(t, h.second).UndoPending {
		t.Fatal("no record of what is to be taken back")
	}
	// Nothing on this PC admits them.
	if n := h.localMembers(t, h.second); len(n) != 0 {
		t.Fatalf("members: %v", n)
	}
}

// relayHolds says whether what the relay holds still admits the person.
func relayHolds(t *testing.T, h *house, g *node, remember bool) bool {
	t.Helper()
	if !remember {
		// A pass is dead once the registry ends it or raises the minimum.
		reg := h.registry(t, h.second)
		return reg == nil || reg.MinPass < 2 && len(reg.Ended) == 0
	}
	reg := h.registry(t, h.second)
	if reg == nil {
		return false
	}
	_, ok := reg.Find(g.e.identKey())
	return ok
}

func undoWhenTheRelayIsBack(t *testing.T, remember, restart bool) {
	h := newHouse(t, relaytest.Options{SilenceTimeout: time.Minute})
	bob := newNode(t, "Bob", nil)
	failWithRelayGone(t, h, bob, remember)
	if !relayHolds(t, h, bob, remember) && remember {
		t.Fatal("the test did not get the registry to the relay")
	}
	if restart {
		h.host.e.Close()
		h.host.cfg.Close()
		h.cut(t, false)
		h.host = h.app(t)
	} else {
		time.Sleep(3 * time.Minute)
		if !h.undoFile(h.second) {
			t.Fatal("the record was dropped without the relay")
		}
		h.cut(t, false)
	}
	waitWithin(t, 3*time.Minute, "the undo is delivered", func() bool { return !h.undoFile(h.second) })
	if relayHolds(t, h, bob, remember) {
		t.Fatalf("the relay still admits them: %+v", h.registry(t, h.second))
	}
	h.notAdmitted(t, bob, h.second)
}

func TestApprovalsUndoRememberRelayGone(t *testing.T) {
	bubble(t, func(t *testing.T) { undoWhenTheRelayIsBack(t, true, false) })
}

func TestApprovalsUndoOnceRelayGone(t *testing.T) {
	bubble(t, func(t *testing.T) { undoWhenTheRelayIsBack(t, false, false) })
}

func TestApprovalsUndoRememberAfterRestart(t *testing.T) {
	bubble(t, func(t *testing.T) { undoWhenTheRelayIsBack(t, true, true) })
}

func TestApprovalsUndoOnceAfterRestart(t *testing.T) {
	bubble(t, func(t *testing.T) { undoWhenTheRelayIsBack(t, false, true) })
}

// crashAt arms a crash at one step and keeps the worker from delivering.
func (h *house) crashAt(step string) *atomic.Bool {
	var hit atomic.Bool
	f := func(s string) bool {
		if s == "flush" {
			return hit.Load()
		}
		if s == step && !hit.Load() {
			hit.Store(true)
			return true
		}
		return false
	}
	h.step.Store(&f)
	return &hit
}

// A crash at every step of an approval, then a start of the app: the person is
// not a member and the relay admits them no more.
func crash(t *testing.T, step string, remember bool) {
	h := newHouse(t, relaytest.Options{SilenceTimeout: time.Minute})
	bob := newNode(t, "Bob", nil)
	r := h.knock(t, bob, h.second)
	if step == "failed" {
		deaf(t, bob, true)
	}
	hit := h.crashAt(step)
	err := h.host.e.Approve(r.Ref, remember)
	if !hit.Load() || err == nil {
		t.Fatalf("approve: %v, crashed %v", err, hit.Load())
	}
	if !h.undoFile(h.second) {
		t.Fatal("no record after the crash")
	}
	// Nobody is a member before the whole approval succeeded.
	if n := h.localMembers(t, h.second); step != "remembered" && len(n) != 0 {
		t.Fatalf("members after the crash: %v", n)
	}
	if step == "allowed" || step == "remembered" {
		bob.waitPhase(PhaseConnected)
	}
	h.host.e.Close()
	h.host.cfg.Close()
	h.step.Store(nil)
	deaf(t, bob, false)
	h.host = h.app(t)
	waitWithin(t, 3*time.Minute, "the undo is delivered", func() bool { return !h.undoFile(h.second) })
	h.notAdmitted(t, bob, h.second)
	if step == "allowed" || step == "remembered" {
		bob.waitPhase(PhaseIdle) // sent away
	}
}

func TestApprovalsCrashRemember(t *testing.T) {
	for _, step := range []string{"journaled", "signed", "allowed", "remembered", "failed"} {
		t.Run(step, func(t *testing.T) { bubble(t, func(t *testing.T) { crash(t, step, true) }) })
	}
}

func TestApprovalsCrashOnce(t *testing.T) {
	for _, step := range []string{"journaled", "signed", "allowed", "failed"} {
		t.Run(step, func(t *testing.T) { bubble(t, func(t *testing.T) { crash(t, step, false) }) })
	}
}

// What an unfinished approval left is taken back before anybody else is
// approved in that room, from outside or from inside.
func undoFirst(t *testing.T, inside bool) {
	h := newHouse(t, relaytest.Options{})
	bob, carol := newNode(t, "Bob", nil), newNode(t, "Carol", nil)
	rb := h.knock(t, bob, h.second)
	h.crashAt("allowed")
	if err := h.host.e.Approve(rb.Ref, false); err == nil {
		t.Fatal("no crash")
	}
	bob.waitPhase(PhaseConnected)
	if inside {
		h.enter(t, h.second)
		h.knock(t, carol, h.second)
	} else {
		h.knock(t, carol, h.second)
	}
	rc := h.request(t, carol)
	if err := h.host.e.Approve(rc.Ref, false); err != nil {
		t.Fatal(err)
	}
	bob.waitPhase(PhaseIdle)
	carol.waitPhase(PhaseConnected)
	waitFor(t, "record gone", func() bool { return !h.undoFile(h.second) })
}

func TestApprovalsUndoBeforeTheNextOutside(t *testing.T) {
	bubble(t, func(t *testing.T) { undoFirst(t, false) })
}

func TestApprovalsUndoBeforeTheNextInside(t *testing.T) {
	bubble(t, func(t *testing.T) { undoFirst(t, true) })
}

// Several approvals at once, in one room and in two, one of which fails.
func TestApprovalsAtOnce(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHouse(t, relaytest.Options{SilenceTimeout: time.Minute})
		var people []*node
		var rooms []e2e.RoomID
		var refs []RequestRef
		for i, n := range []string{"P0", "P1", "P2", "P3", "P4", "P5"} {
			g := newNode(t, n, nil)
			room := h.first
			if i%2 == 0 {
				room = h.second
			}
			people, rooms = append(people, g), append(rooms, room)
			refs = append(refs, h.knock(t, g, room).Ref)
		}
		if len(h.host.e.Requests()) != 6 {
			t.Fatalf("%d requests", len(h.host.e.Requests()))
		}
		deaf(t, people[2], true) // the second room's second approval fails
		var wg sync.WaitGroup
		errs := make([]error, 6)
		for i := range refs {
			wg.Add(1)
			go func() {
				defer wg.Done()
				errs[i] = h.host.e.Approve(refs[i], i < 4)
			}()
		}
		wg.Wait()
		for i, err := range errs {
			switch {
			case i == 2 && err != ErrNoReceipt:
				t.Fatalf("the deaf one: %v", err)
			case i != 2 && err != nil:
				t.Fatalf("approval %d: %v", i, err)
			case i != 2:
				people[i].waitPhase(PhaseConnected)
			}
		}
		h.notAdmitted2(t, people[2], rooms[2])
		for _, c := range []struct {
			room e2e.RoomID
			want []string
		}{{h.first, []string{"P1", "P3"}}, {h.second, []string{"P0"}}} {
			if got := h.localMembers(t, c.room); !slices.Equal(got, c.want) {
				t.Fatalf("members: %v, want %v", got, c.want)
			}
			reg := h.registry(t, c.room)
			if reg == nil || len(reg.Entries) != len(c.want) {
				t.Fatalf("the relay's registry: %+v", reg)
			}
		}
		if h.undoFile(h.first) || h.undoFile(h.second) {
			t.Fatal("records left")
		}
	})
}

// notAdmitted2 is notAdmitted for a room that has guests with passes.
func (h *house) notAdmitted2(t *testing.T, g *node, room e2e.RoomID) {
	t.Helper()
	if slices.Contains(h.localMembers(t, room), g.cfgName()) {
		t.Fatal("remembered")
	}
	if reg := h.registry(t, room); reg != nil {
		if _, ok := reg.Find(g.e.identKey()); ok {
			t.Fatal("in the relay's registry")
		}
	}
}

// The same person is not approved twice at once.
func TestApprovalsTwice(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHouse(t, relaytest.Options{})
		bob := newNode(t, "Bob", nil)
		r := h.knock(t, bob, h.second)
		var second error
		var once sync.Once
		f := func(s string) bool {
			if s == "journaled" {
				once.Do(func() { second = h.host.e.Approve(r.Ref, true) })
			}
			return false
		}
		h.step.Store(&f)
		if err := h.host.e.Approve(r.Ref, true); err != nil {
			t.Fatal(err)
		}
		if second != ErrApproving {
			t.Fatalf("the second: %v", second)
		}
		bob.waitPhase(PhaseConnected)
	})
}

// Entering a room while somebody waits there keeps them waiting, and so does
// leaving it again.
func TestApprovalsEnterAndLeaveWithARequestOpen(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHouse(t, relaytest.Options{})
		bob := newNode(t, "Bob", nil)
		h.knock(t, bob, h.second)
		h.enter(t, h.second)
		// The relay gives up on a waiting person after two minutes: short rounds.
		for round := range 2 {
			waitFor(t, "listed inside", func() bool { p := h.host.e.Snapshot().Host.Pending; return len(p) == 1 && p[0].Name == "Bob" })
			waitFor(t, "one list", func() bool { r := h.host.e.Requests(); return len(r) == 1 && r[0].Here })
			time.Sleep(10 * time.Second)
			if p := bob.e.Snapshot().Phase; p != PhaseWaiting {
				t.Fatalf("round %d inside: %v", round, p)
			}
			h.host.e.Leave()
			waitFor(t, "listed outside", func() bool { r := h.host.e.Requests(); return len(r) == 1 && !r[0].Here })
			time.Sleep(10 * time.Second)
			if p := bob.e.Snapshot().Phase; p != PhaseWaiting {
				t.Fatalf("round %d outside: %v %v", round, p, bob.e.Snapshot().EndReason)
			}
			if round == 0 {
				h.enter(t, h.second)
			}
		}
		if err := h.host.e.Approve(h.request(t, bob).Ref, true); err != nil {
			t.Fatal(err)
		}
		bob.waitPhase(PhaseConnected)
	})
}

// Entering a room while an approval there waits for the person: the approval
// fails, nothing is left of it, and the person is listed in the room.
func TestApprovalsEnterDuringAnApproval(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHouse(t, relaytest.Options{SilenceTimeout: time.Minute})
		bob := newNode(t, "Bob", nil)
		r := h.knock(t, bob, h.second)
		deaf(t, bob, true)
		done := make(chan error, 1)
		go func() { done <- h.host.e.Approve(r.Ref, true) }()
		time.Sleep(2 * time.Second)
		h.enter(t, h.second)
		if err := <-done; err == nil {
			t.Fatal("approved")
		}
		deaf(t, bob, false)
		waitFor(t, "record gone", func() bool { return !h.undoFile(h.second) })
		h.notAdmitted(t, bob, h.second)
		h.request(t, bob)
	})
}

// Forgetting the relay, or deleting the room, while an approval there waits for
// the person: the approval fails, both end, and nothing of the room is left.
func TestApprovalsRoomGoesDuringAnApproval(t *testing.T) {
	for _, forget := range []bool{true, false} {
		t.Run(map[bool]string{true: "forget", false: "delete"}[forget], func(t *testing.T) {
			bubble(t, func(t *testing.T) {
				h := newHouse(t, relaytest.Options{SilenceTimeout: time.Minute})
				bob := newNode(t, "Bob", nil)
				r := h.knock(t, bob, h.second)
				deaf(t, bob, true)
				done := make(chan error, 1)
				go func() { done <- h.host.e.Approve(r.Ref, true) }()
				time.Sleep(2 * time.Second)
				select {
				case err := <-done:
					t.Fatalf("the approval did not wait: %v", err)
				default:
				}
				var err error
				if forget {
					err = h.host.e.ForgetRelay(h.rv.ID)
				} else {
					err = h.host.e.DeleteRoom(h.rv.ID, h.second)
				}
				if err != nil {
					t.Fatal(err)
				}
				if err := <-done; err == nil {
					t.Fatal("approved")
				}
				if _, err := os.Stat(h.localDir(h.second)); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("files: %v", err)
				}
				if n := len(h.host.e.Requests()); n != 0 {
					t.Fatalf("%d requests", n)
				}
			})
		})
	}
}

// The owner hears of each person who begins to wait, once, also when a restarted
// relay gives out the same numbers again.
func TestNewRequestIsNoticedOnce(t *testing.T) {
	var o outside
	o.init(true)
	a, b := roomRef{room: e2e.RoomID{1}}, roomRef{room: e2e.RoomID{2}}
	req := func(id uint32, key byte) relayctl.Request {
		return relayctl.Request{WaitID: id, Identity: e2e.PublicIdentity{X25519: [32]byte{key}}}
	}
	for i, s := range []struct {
		ref  roomRef
		reqs []relayctl.Request
		want bool
	}{
		{a, nil, false},
		{a, []relayctl.Request{req(1, 1)}, true},
		{a, []relayctl.Request{req(1, 1)}, false},
		{b, []relayctl.Request{req(1, 1)}, true},            // another room
		{a, []relayctl.Request{req(1, 1)}, false},           // which changes nothing here
		{a, []relayctl.Request{req(1, 1), req(2, 2)}, true}, // one more
		{a, []relayctl.Request{req(1, 2)}, true},            // same number, another person
		{a, nil, false},                                     // gone
		{a, []relayctl.Request{req(1, 2)}, true},            // back
	} {
		if got := o.newRequestLocked(s.ref, s.reqs); got != s.want {
			t.Fatalf("step %d: %v", i, got)
		}
	}
	if len(o.seen) != 2 {
		t.Fatalf("%d kept", len(o.seen))
	}
}

// ------------------------------------------------------------------ rooms

func TestRoomsDeleteWithPeopleWaiting(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHouse(t, relaytest.Options{})
		bob, carol := newNode(t, "Bob", nil), newNode(t, "Carol", nil)
		h.admit(t, carol, h.second, true)
		h.knock(t, bob, h.second)
		if err := h.host.e.DeleteRoom(h.rv.ID, h.first); err != ErrFirstRoomStays {
			t.Fatalf("first: %v", err)
		}
		if err := h.host.e.DeleteRoom(h.rv.ID, e2e.RoomID{1}); err != ErrNoSuchRoom {
			t.Fatalf("unknown: %v", err)
		}
		h.enter(t, h.second)
		if err := h.host.e.DeleteRoom(h.rv.ID, h.second); err != ErrLeaveRoomFirst {
			t.Fatalf("while in it: %v", err)
		}
		h.host.e.Leave()
		h.connected(t, h.second)
		h.request(t, bob)

		// Without the relay nothing is deleted here.
		local := tree(t, h.localDir(h.second))
		h.cut(t, true)
		if err := h.host.e.DeleteRoom(h.rv.ID, h.second); err != ErrRelayNoAnswer {
			t.Fatalf("relay gone: %v", err)
		}
		if !maps.Equal(local, tree(t, h.localDir(h.second))) || h.view(t, h.second).Name != "Games" {
			t.Fatal("deleted without the relay")
		}
		h.cut(t, false)
		h.connected(t, h.first, h.second)
		h.request(t, bob)

		if err := h.host.e.DeleteRoom(h.rv.ID, h.second); err != nil {
			t.Fatal(err)
		}
		bob.waitPhase(PhaseIdle)
		carol.waitPhase(PhaseIdle)
		if _, err := os.Stat(h.localDir(h.second)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("files: %v", err)
		}
		if list, _ := h.host.e.RelayRooms(h.rv.ID); len(list) != 1 || len(h.host.e.Requests()) != 0 {
			t.Fatalf("left: %+v", list)
		}
		if h.r.In(h.r.Addr.Key).Srv() == nil {
			t.Fatal("first room gone")
		}
		if dirs, _ := filepath.Glob(filepath.Join(h.r.Dir, "rooms", "*")); len(dirs) != 0 {
			t.Fatalf("on the relay: %v", dirs)
		}
	})
}

// lose drops the relay's answers to the owner's app.
func (h *house) lose(t *testing.T, on bool) {
	t.Helper()
	n := netOf(t)
	n.nw.SetLink(netip.AddrFrom4([4]byte{10, 0, 0, 1}), n.addr(h.dir), memnet.Link{Blackout: on})
}

func (h *house) relayRooms(t *testing.T) int {
	t.Helper()
	dirs, err := filepath.Glob(filepath.Join(h.r.Dir, "rooms", "*"))
	if err != nil {
		t.Fatal(err)
	}
	return len(dirs)
}

// The answer to a creation is lost: asking again, in this run or the next, makes
// no second room.
func createLostAnswer(t *testing.T, how string) {
	h := newHouse(t, relaytest.Options{})
	h.lose(t, true)
	if _, err := h.host.e.CreateRoom(h.rv.ID, "Film"); err != ErrRelayNoAnswer {
		t.Fatalf("create: %v", err)
	}
	if n := h.relayRooms(t); n != 2 {
		t.Fatalf("%d further rooms on the relay: the request did not arrive", n)
	}
	list, _ := h.host.e.RelayRooms(h.rv.ID)
	if len(list) != 3 || list[2].Name != "Film" || list[2].Sync != RoomUnfinished {
		t.Fatalf("rooms: %+v", list)
	}
	id := list[2].Room
	if how == "restart" {
		h.host.e.Close()
		h.host.cfg.Close()
		h.lose(t, false)
		h.host = h.app(t)
	} else {
		h.lose(t, false)
	}
	h.connected(t, h.first)
	// The list shows what the relay has; it finishes nothing by itself, so that
	// asking again makes no second room.
	if err := h.host.e.RefreshRooms(h.rv.ID); err != nil {
		t.Fatal(err)
	}
	if l, _ := h.host.e.RelayRooms(h.rv.ID); len(l) != 3 || l[2].Sync != RoomUnfinished {
		t.Fatalf("rooms: %+v", l)
	}
	got, err := h.host.e.CreateRoom(h.rv.ID, "Film")
	if err != nil {
		t.Fatal(err)
	}
	if got != id {
		t.Fatal("another room ID")
	}
	if n := h.relayRooms(t); n != 2 {
		t.Fatalf("%d further rooms on the relay", n)
	}
	list, _ = h.host.e.RelayRooms(h.rv.ID)
	if len(list) != 3 || list[2].Room != id || list[2].Name != "Film" || list[2].Sync != RoomInSync {
		t.Fatalf("rooms: %+v", list)
	}
	h.connected(t, id)
}

func TestRoomsCreateLostAnswer(t *testing.T) {
	bubble(t, func(t *testing.T) { createLostAnswer(t, "again") })
}

func TestRoomsCreateLostAnswerThenRestart(t *testing.T) {
	bubble(t, func(t *testing.T) { createLostAnswer(t, "restart") })
}

func TestRoomsCreateRefused(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHouse(t, relaytest.Options{MaxRooms: 2})
		before := tree(t, h.dir)["relays.json"]
		if _, err := h.host.e.CreateRoom(h.rv.ID, "Film"); err != ErrTooManyRooms {
			t.Fatalf("create: %v", err)
		}
		for _, name := range []string{"", " \u200b\t"} {
			if _, err := h.host.e.CreateRoom(h.rv.ID, name); err != ErrRoomName {
				t.Fatalf("name %q: %v", name, err)
			}
		}
		if tree(t, h.dir)["relays.json"] != before {
			t.Fatal("something is left of a refused room")
		}
		long := "  A\u202e very long name of a room that goes on and on and on  "
		if err := h.host.e.RenameRoom(h.rv.ID, h.second, long); err != nil {
			t.Fatal(err)
		}
		if got := h.view(t, h.second).Name; got != proto.SanitizeText(long, proto.MaxNameBytes) || len(got) > proto.MaxNameBytes {
			t.Fatalf("name %q", got)
		}
		if err := h.host.e.RenameRoom(h.rv.ID, h.first, "Home"); err != nil || h.view(t, h.first).Name != "Home" {
			t.Fatalf("first: %v", err)
		}
		if err := h.host.e.RenameRoom(h.rv.ID, e2e.RoomID{9}, "x"); err != ErrNoSuchRoom {
			t.Fatalf("unknown: %v", err)
		}
	})
}

// What the relay and the app hold may differ; nothing is deleted for it.
func TestRoomsReconcile(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHouse(t, relaytest.Options{})
		stranger := e2e.RoomID{7, 7, 7}
		if _, err := h.r.Run.CreateRoom(stranger, 0); err != nil {
			t.Fatal(err)
		}
		if err := h.host.e.RefreshRooms(h.rv.ID); err != nil {
			t.Fatal(err)
		}
		if v := h.view(t, stranger); v.Sync != RoomNotHere || v.Name != "" {
			t.Fatalf("a room of the relay alone: %+v", v)
		}
		if h.view(t, h.second).Sync != RoomInSync {
			t.Fatal("the known room")
		}
		local := tree(t, h.dir)
		if err := h.r.Run.DeleteRoom(h.second); err != nil {
			t.Fatal(err)
		}
		// Asked while the owner is in the first room, over a session of its own.
		h.enter(t, h.first)
		if err := h.host.e.RefreshRooms(h.rv.ID); err != nil {
			t.Fatal(err)
		}
		h.host.e.Leave()
		if v := h.view(t, h.second); v.Sync != RoomGoneOnRelay || v.Name != "Games" {
			t.Fatalf("a room of the app alone: %+v", v)
		}
		for _, f := range []string{"relays.json", "rooms/" + hex.EncodeToString(h.second[:]) + "/members.json"} {
			if got := tree(t, h.dir)[f]; got != local[f] {
				t.Fatalf("%s changed", f)
			}
		}
		// The owner deletes both.
		h.connected(t, h.first)
		for _, id := range []e2e.RoomID{h.second, stranger} {
			if err := h.host.e.DeleteRoom(h.rv.ID, id); err != nil {
				t.Fatal(err)
			}
		}
		if list, _ := h.host.e.RelayRooms(h.rv.ID); len(list) != 1 || h.relayRooms(t) != 0 {
			t.Fatalf("left: %+v", list)
		}
	})
}

// ------------------------------------------------------------------ isolation

type oneRoom struct{ local, relay map[string]string }

func (h *house) files(t *testing.T, room e2e.RoomID) oneRoom {
	t.Helper()
	pick := func(m map[string]string, names ...string) map[string]string {
		out := map[string]string{}
		for _, f := range names {
			if v, ok := m[f]; ok {
				out[f] = v
			}
		}
		return out
	}
	local, rel := tree(t, h.localDir(room)), tree(t, h.relayDir(t, room))
	if room == h.first {
		local = pick(local, "members.json", "room.json", "registry.sig", "rules.sig", "guestpasses.json", hostroom.UndoFile)
		rel = pick(rel, "registry.sig", "rules.sig", "invites.json", "passes.json", "config.json", "owner.json")
	}
	return oneRoom{local, rel}
}

// Everything the owner does from outside in one room leaves every file of the
// other as it was, and the other room's members learn nothing.
func outsideIsolation(t *testing.T, in, other int) {
	h := newHouse(t, relaytest.Options{SilenceTimeout: time.Minute})
	rooms := []e2e.RoomID{h.first, h.second}
	bob, ben := newNode(t, "Bob", nil), newNode(t, "Ben", nil)
	dave, erin, carol := newNode(t, "Dave", nil), newNode(t, "Erin", nil), newNode(t, "Carol", nil)
	h.admit(t, bob, rooms[other], true)
	h.admit(t, ben, rooms[other], false)
	waitFor(t, "roster", func() bool { return len(bob.e.Snapshot().Users) == 2 })
	time.Sleep(time.Minute)
	before := h.files(t, rooms[other])
	seen := func() string {
		s := bob.e.Snapshot()
		var out []string
		for _, u := range s.Users {
			out = append(out, u.Name)
		}
		saved, _ := bob.e.rooms.Get(bob.e.hostKeyForTest())
		return fmt.Sprintf("%v %v %x %x", out, s.Phase, saved.Registry, saved.Rules)
	}
	was := seen()

	h.admit(t, dave, rooms[in], true)
	h.admit(t, erin, rooms[in], false)
	r := h.knock(t, carol, rooms[in])
	if err := h.host.e.DenyRequest(r.Ref); err != nil {
		t.Fatal(err)
	}
	carol.waitPhase(PhaseIdle)
	r = h.knock(t, carol, rooms[in])
	deaf(t, carol, true)
	if err := h.host.e.Approve(r.Ref, true); err != ErrNoReceipt {
		t.Fatal(err)
	}
	_, id, err := h.host.e.CreateInviteFor(h.rv.ID, rooms[in], time.Hour, 3)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.host.e.RevokeInviteFor(h.rv.ID, rooms[in], id); err != nil {
		t.Fatal(err)
	}
	if err := h.host.e.RenameRoom(h.rv.ID, rooms[in], "Renamed"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Minute)
	after := h.files(t, rooms[other])
	if !maps.Equal(before.local, after.local) || !maps.Equal(before.relay, after.relay) {
		for _, m := range [][2]map[string]string{{before.local, after.local}, {before.relay, after.relay}} {
			for f, v := range m[1] {
				if m[0][f] != v {
					t.Errorf("changed: %s", f)
				}
			}
		}
		t.Fatalf("the other room's files changed (%d/%d, %d/%d)", len(before.local), len(after.local), len(before.relay), len(after.relay))
	}
	if now := seen(); now != was {
		t.Fatalf("the other room's member sees: %s, was %s", now, was)
	}
	// Bob, a member of the other room, is a stranger here.
	bob.e.Leave()
	r = h.knock(t, bob, rooms[in])
	if r.DuplicateName {
		t.Fatal("known by name in a room it was never in")
	}
}

func TestApprovalsInTheSecondRoomLeaveTheFirstAlone(t *testing.T) {
	bubble(t, func(t *testing.T) { outsideIsolation(t, 1, 0) })
}

func TestApprovalsInTheFirstRoomLeaveTheSecondAlone(t *testing.T) {
	bubble(t, func(t *testing.T) { outsideIsolation(t, 0, 1) })
}

// ------------------------------------------------------------------ old relay, switch, damage

// managelessNet drops the Inits that ask for a manage session and leaves the
// question whether the relay is there: what a relay of 2.1.3 does. The owner's
// ordinary sessions use other sockets.
type managelessNet struct {
	udpsock.Network
	old   *atomic.Bool
	inits *atomic.Int64 // Inits dropped
}

func (m managelessNet) Listen(network string, addr netip.AddrPort) (udpsock.PacketConn, error) {
	c, err := m.Network.Listen(network, addr)
	if err != nil || network != "udp" {
		return c, err
	}
	return managelessConn{c, m}, nil
}

type managelessConn struct {
	udpsock.PacketConn
	m managelessNet
}

func (c managelessConn) WriteToUDPAddrPort(b []byte, to netip.AddrPort) (int, error) {
	if c.m.old.Load() && len(b) > 1 && b[0] == proto.TypeInit && b[1] == proto.Version {
		c.m.inits.Add(1)
		return len(b), nil
	}
	return c.PacketConn.WriteToUDPAddrPort(b, to)
}

// With a relay that does not know manage sessions the owner hosts, invites and
// approves as before, and the app asks rarely.
func TestRoomsOldRelay(t *testing.T) {
	bubble(t, func(t *testing.T) {
		r := newRelay(t, relaytest.Options{})
		dir := filepath.Join(t.TempDir(), "host")
		old, inits := &atomic.Bool{}, &atomic.Int64{}
		host := newNodeAt(t, "Alice", dir, true, nil, false, func(o *Options) {
			o.RoomCreation = true
			o.ClientNetwork = managelessNet{o.ClientNetwork, old, inits}
		})
		rv, err := host.e.ClaimRelay(relayAddr(t, r), r.ClaimCode, "Old")
		if err != nil {
			t.Fatal(err)
		}
		old.Store(true)
		waitFor(t, "first try", func() bool { return inits.Load() > 0 })
		time.Sleep(10 * time.Minute)
		settled(t)
		at := inits.Load()
		time.Sleep(10 * time.Minute)
		settled(t)
		// A try is 12 Inits over 3 s and a second of asking; then a minute's pause.
		n := inits.Load() - at
		if n < 12*8 || n > 12*10 {
			t.Fatalf("%d Inits in 10 minutes", n)
		}
		t.Logf("%d Inits in 10 minutes", n)
		list, _ := host.e.RelayRooms(rv.ID)
		if len(list) != 1 || list[0].State != RoomNeedsUpdate {
			t.Fatalf("rooms: %+v", list)
		}
		if _, err := host.e.CreateRoom(rv.ID, "Games"); err != ErrRelayNeedsUpdate {
			t.Fatalf("create: %v", err)
		}
		bob := newNode(t, "Bob", nil)
		if err := host.e.HostOnRelay(rv.ID); err != nil {
			t.Fatal(err)
		}
		host.waitPhase(PhaseConnected)
		joinRelay(t, host, bob, true)
		host.e.Leave()
		waitFor(t, "owner away", func() bool { return bob.e.Snapshot().OwnerAway })
	})
}

// Without the switches nothing new happens: no Approver, no room creation.
func TestRoomsSwitchedOff(t *testing.T) {
	bubble(t, func(t *testing.T) {
		r := newRelay(t, relaytest.Options{})
		dir := filepath.Join(t.TempDir(), "host")
		old, inits := &atomic.Bool{}, &atomic.Int64{}
		old.Store(false)
		host := newNodeAt(t, "Alice", dir, true, nil, false, func(o *Options) {
			o.ClientNetwork = managelessNet{o.ClientNetwork, old, inits}
		})
		v := claimAndHost(t, r, host)
		host.e.Leave()
		old.Store(true)
		time.Sleep(5 * time.Minute)
		settled(t)
		if n := inits.Load(); n != 0 {
			t.Fatalf("%d manage Inits", n)
		}
		if _, err := host.e.CreateRoom(v.ID, "Games"); err != ErrRoomCreationOff {
			t.Fatalf("create: %v", err)
		}
		list, _ := host.e.RelayRooms(v.ID)
		if len(list) != 1 || list[0].State != RoomOff || list[0].Sync != RoomInSync {
			t.Fatalf("rooms: %+v", list)
		}
		if _, _, err := host.e.CreateInviteFor(v.ID, host.e.firstRoomID(), time.Hour, 1); err != ErrRoomNotServed {
			t.Fatalf("invite: %v", err)
		}
	})
}

// Outside approval alone, as the first screens would have it: the first room is
// watched, no room can be made.
func TestRoomsApprovalWithoutCreation(t *testing.T) {
	bubble(t, func(t *testing.T) {
		r := newRelay(t, relaytest.Options{})
		host := newNodeAt(t, "Alice", filepath.Join(t.TempDir(), "host"), true, nil, false,
			func(o *Options) { o.OutsideApproval = true })
		v := claimAndHost(t, r, host)
		host.e.Leave()
		if _, err := host.e.CreateRoom(v.ID, "Games"); err != ErrRoomCreationOff {
			t.Fatalf("create: %v", err)
		}
		waitFor(t, "watched", func() bool { l, _ := host.e.RelayRooms(v.ID); return l[0].State == RoomConnected })
		if err := host.e.ForgetRelay(v.ID); err != nil {
			t.Fatal(err)
		}
		if host.e.outsideRoomOf(roomRef{r.Addr.Key, host.e.firstRoomID()}) != nil {
			t.Fatal("still watched")
		}
	})
}

func TestRoomsDamagedRelayList(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "relays.json")
	start := func() *node {
		n := newNodeAt(t, "Alice", dir, true, nil, false)
		n.e.Relays()
		return n
	}
	closeNode := func(n *node) { n.e.Close(); n.cfg.Close() }
	read := func(p string) string {
		b, _ := os.ReadFile(p)
		return string(b)
	}
	write := func(s string) {
		if err := os.WriteFile(path, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("{first")
	n := start()
	if !n.e.RelaysDamaged() || read(path+".bak") != "{first" || len(n.e.Relays()) != 0 {
		t.Fatalf("damage not kept or not told: %q", read(path+".bak"))
	}
	closeNode(n)
	n = start()
	if !n.e.RelaysDamaged() {
		t.Fatal("forgotten after a restart")
	}
	closeNode(n)
	write("{second")
	n = start()
	if !n.e.RelaysDamaged() || read(path+".bak") != "{first" || read(path+".bak2") != "{second" {
		t.Fatalf("an earlier copy was replaced: %q %q", read(path+".bak"), read(path+".bak2"))
	}
	closeNode(n)
	// A file that cannot be read is not damaged: it stays where it is.
	if err := os.MkdirAll(filepath.Join(path, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	n = start()
	if err := n.e.ForgetRelay("00"); err == nil || errors.Is(err, ErrNoRelay) {
		t.Fatalf("an unreadable list: %v", err)
	}
	if _, err := os.Stat(path + ".bak3"); err == nil {
		t.Fatal("an unreadable file was moved")
	}
}

// Entering a room takes out of its files what an unfinished approval left, also
// when the app no longer watches rooms from outside.
func TestApprovalsRevertedBeforeHosting(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHouse(t, relaytest.Options{SilenceTimeout: time.Minute})
		bob := newNode(t, "Bob", nil)
		r := h.knock(t, bob, h.second)
		h.crashAt("remembered")
		if err := h.host.e.Approve(r.Ref, true); err == nil {
			t.Fatal("no crash")
		}
		bob.waitPhase(PhaseConnected)
		h.host.e.Close()
		h.host.cfg.Close()
		h.step.Store(nil)
		h.host = h.app(t, func(o *Options) { o.RoomCreation = false })
		if n := h.localMembers(t, h.second); !slices.Equal(n, []string{"Bob"}) || !h.undoFile(h.second) {
			t.Fatalf("before entering: %v", n)
		}
		h.enter(t, h.second)
		if m := h.host.e.Snapshot().Host.Members; len(m) != 0 {
			t.Fatalf("members in the room: %+v", m)
		}
		bob.waitPhase(PhaseIdle)
		waitFor(t, "record gone", func() bool { return !h.undoFile(h.second) })
		h.notAdmitted(t, bob, h.second)
	})
}

// An owner who leaves and is back before the members could see it gets the same
// user ID, and the members talk over a channel the new session does not have. It
// asks them for a new one, so they are listed and heard, also in a room where
// nothing changed for a while.
func TestOwnerBackBeforeAnybodyNoticed(t *testing.T) {
	for _, restart := range []bool{false, true} {
		t.Run(fmt.Sprintf("restart=%v", restart), func(t *testing.T) {
			bubble(t, func(t *testing.T) {
				h := newHouse(t, relaytest.Options{})
				bob := newNode(t, "Bob", nil)
				h.enter(t, h.second)
				h.admit(t, bob, h.second, true)
				for _, quiet := range []time.Duration{0, 3 * time.Minute, 0} {
					time.Sleep(quiet)
					h.host.e.Leave()
					if restart {
						h.restart(t)
					}
					h.enter(t, h.second)
					waitWithin(t, 11*time.Second, "both listed", func() bool {
						return len(h.host.e.Snapshot().Users) == 2 && len(bob.e.Snapshot().Users) == 2 && !bob.e.Snapshot().OwnerAway
					})
					talk(t, h.host, bob)
				}
			})
		})
	}
}
