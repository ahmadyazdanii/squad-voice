package engine

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"squadvoice/internal/config"
	"squadvoice/internal/e2e"
	"squadvoice/internal/hostroom"
	"squadvoice/internal/invite"
	"squadvoice/internal/relay/relaytest"
	"squadvoice/internal/relaystore"
	"squadvoice/internal/resume"
)

// Several rooms of one relay on the app side (docs/14). No user interface makes a
// second room yet: the tests make it on the relay, in the data directory and in
// the saved relay.

type twoRooms struct {
	r    *relaytest.Relay
	host *node
	dir  string // the host's data directory
	rv   RelayView
	id   [2]e2e.RoomID // [0] the first room, [1] the further one
	key  [2][32]byte   // their public keys
}

const first, second = 0, 1

// newTwoRooms claims a relay with a fresh host, which is left hosting nothing,
// and adds a second room.
func newTwoRooms(t *testing.T) *twoRooms {
	t.Helper()
	r := newRelay(t, relaytest.Options{})
	dir := filepath.Join(t.TempDir(), "host")
	host := newNodeAt(t, "Alice", dir, true, nil, false)
	rv := claimAndHost(t, r, host)
	host.e.Leave()
	w := &twoRooms{r: r, host: host, dir: dir, rv: rv}
	w.id[first], w.key[first] = host.e.firstRoomID(), r.Addr.Key
	if _, err := rand.Read(w.id[second][:]); err != nil {
		t.Fatal(err)
	}
	key, err := r.Run.CreateRoom(w.id[second], 0)
	if err != nil {
		t.Fatal(err)
	}
	w.key[second] = key
	if err := host.e.homes.Create(w.id[second], hostroom.DefaultPolicies()); err != nil {
		t.Fatal(err)
	}
	rs, err := host.e.relayStore()
	if err != nil {
		t.Fatal(err)
	}
	rel, ok := rs.ByID(rv.ID)
	if !ok {
		t.Fatal("no relay")
	}
	rel.Rooms = []relaystore.SubRoom{{Room: w.id[second], Key: key, Name: "Second"}}
	if err := rs.Upsert(rel); err != nil {
		t.Fatal(err)
	}
	return w
}

// hostIn hosts room n of the relay with app.
func (w *twoRooms) hostIn(t *testing.T, app *node, n int) {
	t.Helper()
	id := e2e.RoomID{}
	if n == second {
		id = w.id[second]
	}
	waitFor(t, "hosting", func() bool {
		err := app.e.hostRelay(w.rv.ID, id, nil)
		if err != nil && !errors.Is(err, ErrBusy) {
			t.Fatal(err)
		}
		return err == nil
	})
	app.waitPhase(PhaseConnected)
	waitFor(t, "the relay's state", func() bool { h := app.e.Snapshot().Host; return h != nil && h.Relay.Connected })
}

// leave ends the session of a node and lets the relay and the others notice.
func leave(t *testing.T, nodes ...*node) {
	t.Helper()
	for _, n := range nodes {
		n.e.Leave()
	}
	time.Sleep(time.Minute)
	settled(t)
}

// tree reads every file below dir.
func tree(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		rel, _ := filepath.Rel(dir, p)
		out[filepath.ToSlash(rel)] = string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(out) == 0 {
		t.Fatalf("no files in %s", dir)
	}
	return out
}

// roomData is everything the host and the relay hold of one room.
type roomData struct {
	local, relay    map[string]string
	registry, rules uint32
	passes, invites int
	locked          bool
	policies        hostroom.Policies
}

func (w *twoRooms) data(t *testing.T, n int) roomData {
	t.Helper()
	var d roomData
	if n == second {
		d.local = tree(t, filepath.Join(w.dir, hostroom.RoomsDir, hex.EncodeToString(w.id[second][:])))
		dirs, err := filepath.Glob(filepath.Join(w.r.Dir, "rooms", "*"))
		if err != nil || len(dirs) != 1 {
			t.Fatalf("relay room directories: %v %v", dirs, err)
		}
		d.relay = tree(t, dirs[0])
		room, err := w.host.e.homes.Further(w.id[second])
		if err != nil {
			t.Fatal(err)
		}
		d.policies = room.Policies()
	} else {
		all := tree(t, w.dir)
		d.local = map[string]string{}
		for _, f := range []string{"members.json", "room.json", "registry.sig", "rules.sig", "guestpasses.json"} {
			d.local[f] = all[f]
		}
		all = tree(t, w.r.Dir)
		d.relay = map[string]string{}
		for _, f := range []string{"registry.sig", "rules.sig", "invites.json", "passes.json"} {
			d.relay[f] = all[f]
		}
		st := w.host.e.cfg.Get()
		d.policies = hostroom.Policies{Share: st.SharePolicy, Music: st.MusicPolicy, VideoLimitKbps: st.ShareUploadLimitKbps}
	}
	info := w.r.In(w.key[n]).Srv().RelayInfo()
	d.registry, d.rules, d.locked = info.RegistryVersion, info.RulesVersion, info.Locked
	d.passes, d.invites = info.Passes, info.Invites
	return d
}

func (d roomData) mustEqual(t *testing.T, was roomData) {
	t.Helper()
	for what, m := range map[string][2]map[string]string{"host": {was.local, d.local}, "relay": {was.relay, d.relay}} {
		for _, f := range slices.Sorted(maps.Keys(m[1])) {
			if m[0][f] != m[1][f] {
				t.Errorf("the other room's %s file %s changed", what, f)
			}
		}
		if len(m[0]) != len(m[1]) {
			t.Errorf("the other room's %s files: %d, were %d", what, len(m[1]), len(m[0]))
		}
	}
	was.local, was.relay, d.local, d.relay = nil, nil, nil, nil
	if d.registry != was.registry || d.rules != was.rules || d.locked != was.locked || d.passes != was.passes ||
		d.invites != was.invites || d.policies != was.policies {
		t.Errorf("the other room changed: %+v, was %+v", d, was)
	}
}

// Rule I3: everything the owner does in one room changes nothing in the other.
func isolation(t *testing.T, in, other int) {
	w := newTwoRooms(t)
	bob := newNode(t, "Bob", nil)
	carol := newNode(t, "Carol", nil)
	dave := newNode(t, "Dave", nil)
	ben := newNode(t, "Ben", nil)

	// The other room has a member, a guest pass, rules of its own and a Bob.
	w.hostIn(t, w.host, other)
	joinRelay(t, w.host, ben, true)
	joinRelay(t, w.host, dave, false)
	w.host.e.SetMusicPolicy(config.PolicyHost)
	waitFor(t, "rules", func() bool { return w.host.e.Snapshot().Host.Relay.RulesVersion > 0 })
	leave(t, ben, dave, w.host)
	before := w.data(t, other)

	w.hostIn(t, w.host, in)
	e := w.host.e
	joinRelay(t, w.host, bob, true)
	joinRelay(t, w.host, carol, false)
	joinRelay(t, w.host, dave, true)
	bobID := w.host.uid("Bob")
	e.SetUserMuted(bobID, true)
	e.SetUserVolume(bobID, 40)
	if err := e.SetServerMuted(bobID, true); err != nil {
		t.Fatal(err)
	}
	if err := e.Kick(w.host.uid("Carol")); err != nil {
		t.Fatal(err)
	}
	carol.waitPhase(PhaseIdle)
	if err := e.SetMemberCanJoinWithoutOwner(bob.e.identKey(), false); err != nil {
		t.Fatal(err)
	}
	if err := e.RemoveMember(dave.e.identKey()); err != nil {
		t.Fatal(err)
	}
	e.SetSharePolicy(config.PolicyNobody)
	e.SetMusicPolicy(config.PolicyNobody)
	e.SetShareUploadLimit(6000)
	e.SetLocked(true)
	if _, err := e.CreateInvite(time.Hour, 5); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the changes are on the relay", func() bool {
		info := w.r.In(w.key[in]).Srv().RelayInfo()
		h := e.Snapshot().Host
		return info.Locked && info.RulesVersion > 0 && info.RegistryVersion > 0 && h.SharePolicy == config.PolicyNobody &&
			h.MusicPolicy == config.PolicyNobody && h.ShareUploadLimitKbps == 6000
	})
	if m := e.Snapshot().Host.Members; len(m) != 1 || m[0].Name != "Bob" || m[0].CanJoinWithoutOwner {
		t.Fatalf("members of the acting room: %+v", m)
	}
	leave(t, bob, w.host)
	w.data(t, other).mustEqual(t, before)

	// In the other room: its own members and rules, nobody banned, muted or locked
	// out.
	w.hostIn(t, w.host, other)
	h := e.Snapshot().Host
	if h.Locked || len(h.Members) != 1 || h.Members[0].Name != "Ben" || len(h.Invites) != 0 ||
		h.SharePolicy != config.PolicyEveryone || h.MusicPolicy != config.PolicyHost || h.ShareUploadLimitKbps != 0 {
		t.Fatalf("the other room: %+v", h)
	}
	joinRelay(t, w.host, carol, false) // kicked in the acting room
	joinRelay(t, w.host, bob, false)
	waitFor(t, "Bob listed", func() bool { _, ok := w.host.userByName("Bob"); return ok })
	if u, _ := w.host.userByName("Bob"); u.ServerMuted || u.LocalMuted || u.VolumePct != 100 {
		t.Fatalf("Bob in the other room: %+v", u)
	}
}

func TestRoomsActionsInTheFirstRoomChangeNothingInTheSecond(t *testing.T) {
	bubble(t, func(t *testing.T) { isolation(t, first, second) })
}

func TestRoomsActionsInTheSecondRoomChangeNothingInTheFirst(t *testing.T) {
	bubble(t, func(t *testing.T) { isolation(t, second, first) })
}

// retarget is a code of one room rewritten to name another room.
func retarget(t *testing.T, code string, key [32]byte, room e2e.RoomID) string {
	t.Helper()
	inv, err := invite.Decode(code)
	if err != nil {
		t.Fatal(err)
	}
	inv.HostKey, inv.Room = key, room
	out, err := inv.Encode()
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// Rule I2 on the app side: an invite or a pass made while hosting one room does
// not work in the other.
func inviteAndPassOfAnotherRoom(t *testing.T, from, to int) {
	w := newTwoRooms(t)
	dave := newNode(t, "Dave", nil)
	erin := newNode(t, "Erin", nil)

	w.hostIn(t, w.host, from)
	code, err := w.host.e.CreateInvite(time.Hour, 5)
	if err != nil {
		t.Fatal(err)
	}
	inv, err := invite.Decode(code)
	if err != nil {
		t.Fatal(err)
	}
	if inv.HostKey != w.key[from] || inv.Room != w.id[from] {
		t.Fatal("the invite is not the hosted room's")
	}
	joinRelay(t, w.host, dave, false)
	saved, ok := dave.e.rooms.Get(w.key[from])
	if !ok || len(saved.Pass) == 0 {
		t.Fatal("Dave holds no pass")
	}
	leave(t, dave, w.host)
	w.hostIn(t, w.host, to)

	// The invite, as it is and pointed at this room.
	for _, c := range []string{code, retarget(t, code, w.key[to], w.id[to])} {
		if err := erin.e.Join(c); err != nil {
			t.Fatal(err)
		}
		waitWithin(t, 5*time.Minute, "Erin gives up", func() bool { return erin.e.Snapshot().Phase == PhaseIdle })
		if n := len(w.host.e.Snapshot().Host.Pending); n != 0 {
			t.Fatalf("%d waiting for an invite of another room", n)
		}
		waitFor(t, "Erin is free", func() bool { erin.e.mu.Lock(); defer erin.e.mu.Unlock(); return erin.e.sess == nil })
	}
	// The pass, pointed at this room.
	saved.HostKey, saved.RoomID = w.key[to], w.id[to]
	saved.Registry, saved.Rules = nil, nil
	if err := dave.e.rooms.Upsert(saved); err != nil {
		t.Fatal(err)
	}
	rejoinRoom(t, dave, saved.ID())
	waitWithin(t, 5*time.Minute, "Dave gives up", func() bool { return dave.e.Snapshot().Phase == PhaseIdle })
	if u := w.host.e.Snapshot().Users; len(u) != 1 || len(w.host.e.Snapshot().Host.Pending) != 0 {
		t.Fatalf("someone of the other room got in: %+v", u)
	}
	if info := w.r.In(w.key[to]).Srv().RelayInfo(); info.Passes != 0 || info.Members != 1 {
		t.Fatalf("relay room: %+v", info)
	}
	// The room does accept what is its own.
	joinRelay(t, w.host, erin, false)
}

func TestRoomsInviteAndPassOfTheFirstRoomFailInTheSecond(t *testing.T) {
	bubble(t, func(t *testing.T) { inviteAndPassOfAnotherRoom(t, first, second) })
}

func TestRoomsInviteAndPassOfTheSecondRoomFailInTheFirst(t *testing.T) {
	bubble(t, func(t *testing.T) { inviteAndPassOfAnotherRoom(t, second, first) })
}

func TestRoomsUpdateRestartComesBackIntoTheSecondRoom(t *testing.T) {
	bubble(t, func(t *testing.T) {
		w := newTwoRooms(t)
		bob := newNode(t, "Bob", nil)
		dave := newNode(t, "Dave", nil)
		w.hostIn(t, w.host, second)
		joinRelay(t, w.host, bob, true)
		joinRelay(t, w.host, dave, false)
		w.host.e.SetLocked(true)
		w.host.e.SetSharePolicy(config.PolicyHost)
		srv := w.r.In(w.key[second]).Srv()
		waitFor(t, "lock signed", func() bool { return srv.RelayInfo().Locked })
		firstBefore := w.data(t, first)
		token, _ := resume.NewToken()
		if k, err := w.host.e.PrepareRestart(token); err != nil || k != RestartHost {
			t.Fatalf("%v %v", k, err)
		}
		w.host.e.CloseForUpdate()
		w.host.cfg.Close()

		alice := newNodeAt(t, "Alice", w.dir, true, nil, false)
		if k, err := alice.e.ResumeAfterUpdate(token); err != nil || k != RestartHost {
			t.Fatalf("%v %v", k, err)
		}
		alice.waitPhase(PhaseConnected)
		for _, n := range []*node{bob, dave} {
			waitFor(t, "hosted again", func() bool { s := n.e.Snapshot(); return !s.OwnerAway && len(s.Users) == 3 })
		}
		h := alice.e.Snapshot().Host
		if !h.Locked || h.SharePolicy != config.PolicyHost || len(h.Members) != 1 || len(h.Pending) != 0 {
			t.Fatalf("after the restart: %+v", h)
		}
		if id := alice.e.rh.room.ID(); id != w.id[second] {
			t.Fatal("came back into another room")
		}
		if n := w.r.Srv().RelayInfo().Members; n != 0 {
			t.Fatalf("%d in the first room", n)
		}
		w.host = alice
		w.data(t, first).mustEqual(t, firstBefore)
	})
}

// A resume file that names a room the saved relay does not have restores nothing
// and changes nothing, the first room's ID included.
func TestRoomsResumeOfAnUnknownRoomTouchesNothing(t *testing.T) {
	bubble(t, func(t *testing.T) {
		w := newTwoRooms(t)
		before := tree(t, w.dir)
		unknown := e2e.RoomID{1, 2, 3}
		if err := w.host.e.hostRelay(w.rv.ID, unknown, &hostCarry{Room: unknown, Epoch: 1000}); err != ErrRelayRoom {
			t.Fatal(err)
		}
		if after := tree(t, w.dir); !maps.Equal(before, after) || w.host.e.firstRoomID() != w.id[first] {
			t.Fatal("the data directory changed")
		}
	})
}

// A damaged file of one room is an error of that room; the other one is hosted.
func TestRoomsDamagedRoomLeavesTheOtherOne(t *testing.T) {
	bubble(t, func(t *testing.T) {
		w := newTwoRooms(t)
		w.host.e.Close()
		w.host.cfg.Close()
		local := filepath.Join(w.dir, hostroom.RoomsDir, hex.EncodeToString(w.id[second][:]), "members.json")
		good, err := os.ReadFile(local)
		if err != nil {
			t.Fatal(err)
		}
		write := func(path string, b []byte) {
			if err := os.WriteFile(path, b, 0o600); err != nil {
				t.Fatal(err)
			}
		}

		write(local, []byte("{"))
		a := newNodeAt(t, "Alice", w.dir, true, nil, false)
		var bad *hostroom.DamagedError
		if err := a.e.hostRelay(w.rv.ID, w.id[second], nil); !errors.As(err, &bad) || bad.Room != w.id[second] {
			t.Fatalf("damaged second room: %v", err)
		}
		if a.e.Snapshot().Phase != PhaseIdle {
			t.Fatal("something was hosted")
		}
		w.hostIn(t, a, first)
		a.e.Close()
		a.cfg.Close()

		write(local, good)
		write(filepath.Join(w.dir, "members.json"), []byte("{"))
		b := newNodeAt(t, "Alice", w.dir, true, nil, false)
		if err := b.e.hostRelay(w.rv.ID, e2e.RoomID{}, nil); err != hostroom.ErrMembersDamaged {
			t.Fatalf("damaged first room: %v", err)
		}
		w.hostIn(t, b, second)
		b.e.SetLocked(true)
		b.e.SetSharePolicy(config.PolicyNobody)
		waitFor(t, "rules", func() bool { return w.r.In(w.key[second]).Srv().RelayInfo().Locked })
	})
}

// Forgetting a relay deletes what the app holds of its further rooms and keeps
// the first room, which is also the room on this PC.
func TestRoomsForgetRelay(t *testing.T) {
	bubble(t, func(t *testing.T) {
		w := newTwoRooms(t)
		w.hostIn(t, w.host, second)
		if err := w.host.e.ForgetRelay(w.rv.ID); err != ErrBusy {
			t.Fatalf("forgetting while a further room is hosted: %v", err)
		}
		w.host.e.Leave()
		was := tree(t, w.dir)
		if err := w.host.e.ForgetRelay(w.rv.ID); err != nil {
			t.Fatal(err)
		}
		if left, _ := filepath.Glob(filepath.Join(w.dir, hostroom.RoomsDir, "*")); len(left) != 0 {
			t.Fatalf("left: %v", left)
		}
		now := tree(t, w.dir)
		for _, f := range []string{"members.json", "room.json", "registry.sig", "rules.sig"} {
			if was[f] == "" && f != "members.json" || now[f] != was[f] {
				t.Fatalf("the first room's %s changed", f)
			}
		}
	})
}

// The start of the app removes what an interrupted deletion left.
func TestRoomsStartFinishesAnInterruptedDelete(t *testing.T) {
	bubble(t, func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "host")
		left := filepath.Join(dir, hostroom.RoomsDir, "0102030405060708.deleted")
		if err := os.MkdirAll(left, 0o700); err != nil {
			t.Fatal(err)
		}
		newNodeAt(t, "Alice", dir, true, nil, false)
		if _, err := os.Stat(left); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("the deletion was not finished")
		}
	})
}

// A data directory as 2.1.3 writes it opens unchanged, hosts the first room with
// the policies of its settings, and stays in the format 2.1.3 reads.
func TestRoomsDataDirectoryOf213(t *testing.T) {
	bubble(t, func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "host")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		key := strings.Repeat("ab", 32)
		for name, content := range map[string]string{
			"room.json": `{"version":1,"room":"0102030405060708","reserved":32,"registryReserved":16,"rulesReserved":16}`,
			"members.json": "{\n  \"version\": 1,\n  \"members\": [\n    {\n      \"key\": \"" + key + "\",\n      \"name\": \"Old friend\",\n" +
				"      \"added\": \"2026-12-01T10:00:00Z\",\n      \"sign\": \"" + strings.Repeat("cd", 32) + "\",\n      \"needsOwner\": true\n    }\n  ]\n}",
			"config.json": `{"name":"Alice","sharePolicy":"host","musicPolicy":"nobody","shareUploadLimitKbps":6000}`,
		} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		members := tree(t, dir)["members.json"]

		alice := newNodeAt(t, "Alice", dir, true, nil, false)
		if err := alice.e.Host(); err != nil {
			t.Fatal(err)
		}
		alice.waitPhase(PhaseConnected)
		h := alice.e.Snapshot().Host
		if len(h.Members) != 1 || h.Members[0].Name != "Old friend" || h.Members[0].CanJoinWithoutOwner {
			t.Fatalf("members %+v", h.Members)
		}
		if h.SharePolicy != config.PolicyHost || h.MusicPolicy != config.PolicyNobody || h.ShareUploadLimitKbps != 6000 {
			t.Fatalf("policies %+v", h)
		}
		if alice.e.firstRoomID() != (e2e.RoomID{1, 2, 3, 4, 5, 6, 7, 8}) {
			t.Fatal("another room ID")
		}
		waitFor(t, "documents", func() bool {
			_, r := alice.e.localDocs().Registry()
			_, u := alice.e.localDocs().Rules()
			return r != nil && r.Version > 16 && len(r.Entries) == 1 && u != nil && u.Version > 16
		})
		alice.e.Leave()
		if got := tree(t, dir)["members.json"]; got != members {
			t.Fatalf("members.json was rewritten: %s", got)
		}

		// Claiming a relay writes the fields of 2.1.3 only.
		r := newRelay(t, relaytest.Options{})
		claimAndHost(t, r, alice)
		alice.e.Leave()
		files := tree(t, dir)
		strict := func(name string, into any) {
			dec := json.NewDecoder(strings.NewReader(files[name]))
			dec.DisallowUnknownFields()
			if err := dec.Decode(into); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
		}
		strict("room.json", &struct {
			Version                                                 int
			Room                                                    string
			Reserved, RegistryReserved, RulesReserved, PassReserved uint32
		}{})
		strict("relays.json", &struct {
			Version       int
			ReservedMoves map[string]uint32
			Relays        []struct {
				Addr, Room, Label, Claimed, Move string
				Announcing                       bool
			}
		}{})
		for name := range files {
			if strings.Contains(name, "/") || name == hostroom.PoliciesFile {
				t.Fatalf("a file 2.1.3 does not know: %s", name)
			}
		}
	})
}

// What is changed while nothing is hosted belongs to the first room, also right
// after another room was hosted.
func TestRoomsNothingHostedMeansTheFirstRoom(t *testing.T) {
	bubble(t, func(t *testing.T) {
		w := newTwoRooms(t)
		bob := newNode(t, "Bob", nil)
		w.hostIn(t, w.host, first)
		joinRelay(t, w.host, bob, true)
		leave(t, bob, w.host)
		w.hostIn(t, w.host, second)
		leave(t, w.host)
		was := w.data(t, second)

		w.host.e.SetSharePolicy(config.PolicyHost)
		w.host.e.SetMusicPolicy(config.PolicyNobody)
		w.host.e.SetShareUploadLimit(3000)
		if err := w.host.e.SetMemberCanJoinWithoutOwner(bob.e.identKey(), false); err != nil {
			t.Fatal(err)
		}
		st := w.host.cfg.Get()
		if st.SharePolicy != config.PolicyHost || st.MusicPolicy != config.PolicyNobody || st.ShareUploadLimitKbps != 3000 {
			t.Fatalf("settings %+v", st)
		}
		if m, _ := w.host.e.firstMembers().Get(bob.e.identKey()); !m.NeedsOwner {
			t.Fatal("the switch was not saved in the first room")
		}
		w.data(t, second).mustEqual(t, was)
	})
}

// RoomView.Members counts the people of that room's own store, for the question
// before deleting it.
func TestRoomsViewCountsTheMembersOfThatRoom(t *testing.T) {
	bubble(t, func(t *testing.T) {
		w := newTwoRooms(t)
		first, err := w.host.e.homes.First()
		if err != nil {
			t.Fatal(err)
		}
		further, err := w.host.e.homes.Further(w.id[second])
		if err != nil {
			t.Fatal(err)
		}
		add := func(r *hostroom.Room, key byte) {
			t.Helper()
			if err := r.Members().AddIdentity([32]byte{key}, "Guest", nil, time.Now()); err != nil {
				t.Fatal(err)
			}
		}
		add(first, 1)
		add(further, 2)
		add(further, 3)
		list, err := w.host.e.RelayRooms(w.rv.ID)
		if err != nil || len(list) != 2 {
			t.Fatalf("%v %v", list, err)
		}
		if list[0].Members != 0 || list[1].Members != 2 {
			t.Fatalf("members %d and %d, want 0 and 2", list[0].Members, list[1].Members)
		}
	})
}
