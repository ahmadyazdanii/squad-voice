package relay_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"squadvoice/internal/e2e"
	"squadvoice/internal/invite"
	"squadvoice/internal/memnet"
	"squadvoice/internal/proto"
	"squadvoice/internal/relay"
	"squadvoice/internal/relay/relaytest"
	"squadvoice/internal/relayctl"
)

// The data directory of a relay with several rooms (docs/14, 14.4).

// tree is every file and directory below dir with its content, the status file
// (and the temporary file it is written through, at any moment) apart.
func tree(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == dir || strings.HasPrefix(d.Name(), relay.StatusFile) {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		if d.IsDir() {
			out[filepath.ToSlash(rel)+"/"] = ""
			return nil
		}
		b, err := os.ReadFile(p)
		out[filepath.ToSlash(rel)] = string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func loadDevice(t *testing.T, keys map[string]string) *relaytest.Device {
	t.Helper()
	var priv [32]byte
	b, err := hex.DecodeString(keys["x25519"])
	if err != nil || len(b) != 32 {
		t.Fatal("bad fixture key")
	}
	copy(priv[:], b)
	kp, err := proto.KeypairFromPrivate(priv)
	if err != nil {
		t.Fatal(err)
	}
	seed, err := hex.DecodeString(keys["ed25519"])
	if err != nil || len(seed) != ed25519.SeedSize {
		t.Fatal("bad fixture key")
	}
	sign := ed25519.NewKeyFromSeed(seed)
	return &relaytest.Device{Key: kp, Sign: sign, ID: e2e.PublicIdentity{X25519: kp.Public, Ed25519: sign.Public().(ed25519.PublicKey)}}
}

// testdata/relay-2.1.3 is a data directory as version 2.1.3 wrote it (made by
// that version's code on a bubble's clock, with throwaway keys). It starts as it
// is, and its room works as before, for the app of that version.
func TestRooms213DataDirectoryStartsUnchanged(t *testing.T) {
	bubble(t, func(t *testing.T) {
		const fixture = "testdata/relay-2.1.3"
		dir := t.TempDir()
		copyDir(t, filepath.Join(fixture, "data"), dir)
		var f struct {
			Owner, Member, Guest         map[string]string
			Room, InviteID, InviteSecret string
		}
		b, err := os.ReadFile(filepath.Join(fixture, "devices.json"))
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(b, &f); err != nil {
			t.Fatal(err)
		}
		before := tree(t, dir)
		nw := memnet.New(1)
		r := newRelay(t, relaytest.Options{Net: nw, Dir: dir})
		synctest.Wait()
		if after := tree(t, dir); !maps.Equal(before, after) {
			t.Fatalf("the start changed the directory: %v, was %v", slices.Sorted(maps.Keys(after)), slices.Sorted(maps.Keys(before)))
		}
		in := r.Srv().RelayInfo()
		if !in.OwnerSet || in.RegistryVersion != 3 || in.RulesVersion != 2 || in.Invites != 1 || in.Passes != 1 || in.MaxMembers != 16 {
			t.Fatalf("loaded: %+v", in)
		}
		g := &rig{t: t, r: r, nw: nw, wire: capture(nw), ctx: context.Background()}
		g.owner = &relaytest.Owner{Device: loadDevice(t, f.Owner)}
		room, err := hex.DecodeString(f.Room)
		if err != nil {
			t.Fatal(err)
		}
		copy(g.owner.Room[:], room)
		g.member(loadDevice(t, f.Member)) // while the owner is away
		g.member(loadDevice(t, f.Guest))
		g.ownerBack()
		var inv relayctl.Invite
		id, _ := hex.DecodeString(f.InviteID)
		secret, _ := hex.DecodeString(f.InviteSecret)
		copy(inv.ID[:], id)
		copy(inv.Secret[:], secret)
		if _, err := r.DialInvite(relaytest.NewDevice(t), &inv); err != nil {
			t.Fatalf("an invite of 2.1.3: %v", err)
		}
		g.waitWaiting(1)
		g.pushRegistry(4)
		if rooms := r.Run.ListRooms(); len(rooms) != 1 || !rooms[0].First || rooms[0].ID != [8]byte(g.owner.Room) || rooms[0].Key != r.Addr.Key {
			t.Fatalf("rooms: %d", len(rooms))
		}
		if _, ok := tree(t, dir)[relay.RoomsDir+"/"]; ok {
			t.Fatal("a relay with one room made a directory for rooms")
		}
	})
}

// Rooms and everything in them are there again after a restart.
func TestRoomsSurviveARestart(t *testing.T) {
	bubble(t, func(t *testing.T) {
		a, b := twoRooms(t, relaytest.Options{})
		m, guest := relaytest.NewDevice(t), relaytest.NewDevice(t)
		b.pushRegistry(3, relaytest.Entry(m, "M", true))
		b.pushRules(2, e2e.PolicyOwnerOnly, e2e.PolicyNobody, 2500, false)
		inv := b.invite(invite.Options{Uses: 4})
		b.joinOnce(guest)
		synctest.Wait()
		list := a.r.Run.ListRooms()
		if len(list) != 2 || !list[0].First || list[1].First || list[1].Members != 2 || list[1].RegistryVersion != 3 || list[1].RulesVersion != 2 {
			t.Fatalf("list: %+v", list)
		}
		a.oc.Close()
		b.oc.Close()
		a.r.Restart()
		srv := b.r.Srv()
		in := srv.RelayInfo()
		if !in.OwnerSet || in.RegistryVersion != 3 || in.RulesVersion != 2 || in.Invites != 1 || in.Passes != 1 || srv.SharePolicy() != 1 {
			t.Fatalf("after the restart: %+v", in)
		}
		if first := a.r.Srv().RelayInfo(); first.RegistryVersion != 0 || first.Invites != 0 || first.Passes != 0 {
			t.Fatalf("the first room has the other's state: %+v", first)
		}
		b.member(m)
		b.member(guest)
		b.ownerBack()
		if _, err := b.r.DialInvite(relaytest.NewDevice(t), inv); err != nil {
			t.Fatal(err)
		}
	})
}

func TestRoomsLimits(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newRig(t, relaytest.Options{})
		for _, capacity := range []int{-1, 1, 17} {
			if _, err := g.r.Run.CreateRoom(roomID(2), capacity); !errors.Is(err, relay.ErrRoomCapacity) {
				t.Fatalf("capacity %d: %v", capacity, err)
			}
		}
		for i := range relay.DefaultMaxRooms - 1 {
			if _, err := g.r.Run.CreateRoom(roomID(byte(2+i)), 2); err != nil {
				t.Fatalf("room %d: %v", i+2, err)
			}
		}
		if _, err := g.r.Run.CreateRoom(roomID(100), 2); !errors.Is(err, relay.ErrTooManyRooms) {
			t.Fatalf("a ninth room: %v", err)
		}
		// Fewer rooms allowed than there are: they all stay, no new one comes.
		g.oc.Close()
		g.r.Opts.MaxRooms = 2
		g.r.Restart()
		if n := len(g.r.Run.ListRooms()); n != relay.DefaultMaxRooms {
			t.Fatalf("%d rooms after lowering the limit", n)
		}
		if _, err := g.r.Run.CreateRoom(roomID(100), 2); !errors.Is(err, relay.ErrTooManyRooms) {
			t.Fatalf("a room beyond the lowered limit: %v", err)
		}
		if err := g.r.Run.DeleteRoom(roomID(2)); err != nil {
			t.Fatal(err)
		}
	})
	for _, bad := range []int{-1, relay.MaxRoomsLimit + 1} {
		dir, _ := initDir(t)
		if _, err := relay.Start(relay.RunOptions{Dir: dir, MaxRooms: bad, Listen: "10.0.0.1:7788", Network: memnet.New(1), Logger: quiet()}); err == nil {
			t.Fatalf("--max-rooms %d accepted", bad)
		}
	}
}

// A room's capacity is its own, and --max-members caps every room.
func TestRoomsCapacity(t *testing.T) {
	for _, operator := range []int{0, 2} {
		bubble(t, func(t *testing.T) {
			g := newRig(t, relaytest.Options{MaxMembers: operator})
			if _, err := g.r.Run.CreateRoom(roomID(2), 3); err != nil {
				t.Fatal(err)
			}
			want := 3
			if operator != 0 {
				want = operator
			}
			list := g.r.Run.ListRooms()
			if got := g.r.In(list[1].Key).Srv().RelayInfo().MaxMembers; got != want {
				t.Fatalf("--max-members %d: capacity %d", operator, got)
			}
		})
	}
}

func TestRoomsNeedAnOwner(t *testing.T) {
	bubble(t, func(t *testing.T) {
		r := newRelay(t, relaytest.Options{})
		if _, err := r.Run.CreateRoom(roomID(2), 0); !errors.Is(err, relay.ErrNoOwner) {
			t.Fatalf("an unclaimed relay made a room: %v", err)
		}
		if len(r.Run.ListRooms()) != 0 {
			t.Fatal("rooms without an owner")
		}
	})
}

// roomsDir is the directory of a claimed relay with three rooms, each with a
// registry, stopped.
func roomsDir(t *testing.T) (dir string, g *rig) {
	t.Helper()
	g = newRig(t, relaytest.Options{})
	g.pushRegistry(1, relaytest.Entry(relaytest.NewDevice(t), "A", true))
	for i := range 2 {
		o := addRoom(t, g, roomID(byte(2+i)))
		o.pushRegistry(1, relaytest.Entry(relaytest.NewDevice(t), "B", true))
		o.pushRules(1, e2e.PolicyEveryone, e2e.PolicyEveryone, 0, false)
		o.invite(invite.Options{})
		synctest.Wait()
		o.oc.Close()
	}
	synctest.Wait()
	g.oc.Close()
	g.r.Stop()
	return g.r.Dir, g
}

// A reset-owner of a relay that is running closes every room, erases them, and
// leaves nothing for the next owner.
func TestRoomsResetOwnerRemovesEveryRoom(t *testing.T) {
	bubble(t, func(t *testing.T) {
		a := newRig(t, relaytest.Options{Watch: productWatch, StatusEvery: productStatus})
		b, c := addRoom(t, a, roomID(2)), addRoom(t, a, roomID(3))
		var conns []*relayctl.Conn
		for _, g := range []*rig{a, b, c} {
			d := relaytest.NewDevice(t)
			g.pushRegistry(1, relaytest.Entry(d, "D", true))
			conns = append(conns, g.member(d), g.oc)
		}
		res, err := relay.ResetOwner(a.r.Dir, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if n := len(roomDirs(t, a.r.Dir)); n != 0 {
			t.Fatalf("reset-owner left %d rooms on disk", n)
		}
		until(t, productWatch+100*time.Millisecond, "every room closes", func() bool {
			return !slices.ContainsFunc(conns, func(c *relayctl.Conn) bool { return !done(c.Done()) })
		})
		for _, g := range []*rig{b, c} {
			if a.r.Run.RoomServer(g.r.Addr.Key) != nil {
				t.Fatal("a room is still there")
			}
			g.refused(a.owner.Device)
		}
		owner := relaytest.NewOwner(t)
		a.r.ClaimWith(owner, res.ClaimCode)
		if list := a.r.Run.ListRooms(); len(list) != 1 || list[0].ID != [8]byte(owner.Room) {
			t.Fatalf("the new owner has %d rooms", len(list))
		}
		if _, err := a.r.Run.CreateRoom(roomID(2), 0); err != nil {
			t.Fatal(err)
		}
	})
}

// A relay that fails closed closes every room and leaves the disk as it is; it
// refuses to start on it again.
func TestRoomsFailClosedClosesEveryRoom(t *testing.T) {
	for name, damage := range map[string]func(dir string) error{
		"owner file gone":       func(dir string) error { return os.Remove(filepath.Join(dir, relay.OwnerFile)) },
		"claim file unreadable": func(dir string) error { return os.WriteFile(filepath.Join(dir, relay.ClaimFile), []byte("{"), 0o600) },
	} {
		t.Run(name, func(t *testing.T) {
			bubble(t, func(t *testing.T) {
				a, logs := closedRig(t)
				b := addRoom(t, a, roomID(2))
				d := relaytest.NewDevice(t)
				b.pushRegistry(1, relaytest.Entry(d, "D", true))
				bc := b.member(d)
				if err := damage(a.r.Dir); err != nil {
					t.Fatal(err)
				}
				files := tree(t, a.r.Dir)
				a.closed(t)
				if !done(bc.Done()) || !done(b.oc.Done()) {
					t.Fatal("the second room stayed open")
				}
				b.refused(d)
				b.refused(a.owner.Device)
				if _, err := a.r.Run.CreateRoom(roomID(3), 0); !errors.Is(err, relay.ErrNoOwner) {
					t.Fatalf("a closed relay made a room: %v", err)
				}
				closedOnce(t, logs)
				if !maps.Equal(files, tree(t, a.r.Dir)) {
					t.Fatal("failing closed changed the disk")
				}
				a.r.Stop()
				if err := startErr(a.r.Dir); !errors.Is(err, relay.ErrCorrupt) {
					t.Fatalf("started again: %v", err)
				}
			})
		})
	}
}

// crash is a System that dies at the n-th time a directory is synced, which is
// after every step of a change to the directory.
type crash struct {
	relay.System
	left *atomic.Int64
}

var errCrash = errors.New("test: crash")

func (c crash) SyncDir(dir string) error {
	if c.left.Add(-1) == 0 {
		panic(errCrash)
	}
	return c.System.SyncDir(dir)
}

// crashes runs f, and reports whether it died at the n-th step.
func crashes(left *atomic.Int64, n int, f func()) (died bool) {
	left.Store(int64(n))
	defer func() {
		left.Store(-1 << 40)
		if v := recover(); v != nil {
			if v != errCrash {
				panic(v)
			}
			died = true
		}
	}()
	f()
	return false
}

// Creating, deleting and reset-owner, stopped after every step they take: the
// next start finds whole rooms or none, and no leftovers.
func TestRoomsInterrupted(t *testing.T) { // serial: it replaces DefaultSystem
	var template string
	var owner *relaytest.Owner
	t.Run("template", func(t *testing.T) {
		bubble(t, func(t *testing.T) {
			dir, g := roomsDir(t)
			owner = g.owner
			// The test removes its own directories; keep a copy that outlives it.
			var err error
			if template, err = os.MkdirTemp("", "rooms-template-*"); err != nil {
				t.Fatal(err)
			}
			copyDir(t, dir, template)
		})
	})
	defer os.RemoveAll(template)

	var left atomic.Int64
	left.Store(-1 << 40)
	old := relay.DefaultSystem
	relay.DefaultSystem = crash{old, &left}
	defer func() { relay.DefaultSystem = old }()

	// check starts a relay on the directory and returns its rooms' IDs.
	check := func(t *testing.T, dir string) (ids []e2e.RoomID) {
		t.Helper()
		r := newRelay(t, relaytest.Options{Dir: dir})
		for _, ri := range r.Run.ListRooms() {
			ids = append(ids, ri.ID)
		}
		dirs := roomDirs(t, dir)
		if want := max(len(ids)-1, 0); len(dirs) != want {
			t.Fatalf("%d rooms and the directories %v", len(ids), dirs)
		}
		r.Stop()
		return ids
	}
	for _, op := range []string{"create", "delete", "reset-owner"} {
		t.Run(op, func(t *testing.T) {
			n := 1
			for died := true; died; n++ {
				if n > 40 {
					t.Fatal("it never completes")
				}
				t.Run("", func(t *testing.T) {
					bubble(t, func(t *testing.T) {
						dir := t.TempDir()
						copyDir(t, template, dir)
						if op == "reset-owner" {
							died = crashes(&left, n, func() {
								if _, err := relay.ResetOwner(dir, time.Now()); err != nil {
									t.Fatal(err)
								}
							})
							if ids := check(t, dir); len(ids) != 0 {
								t.Fatalf("step %d: %d rooms after a reset", n, len(ids))
							}
							if _, ok := tree(t, dir)[relay.OwnerFile]; ok {
								t.Fatalf("step %d: the owner is still there", n)
							}
							return
						}
						r := newRelay(t, relaytest.Options{Dir: dir})
						died = crashes(&left, n, func() {
							var err error
							if op == "create" {
								_, err = r.Run.CreateRoom(roomID(9), 0)
							} else {
								err = r.Run.DeleteRoom(roomID(2))
							}
							if err != nil {
								t.Fatal(err)
							}
						})
						r.Kill()
						ids := check(t, dir)
						if len(ids) < 1 || ids[0] != owner.Room || !slices.Contains(ids, roomID(3)) {
							t.Fatalf("step %d: a room that was not touched is gone", n)
						}
						switch {
						case op == "create" && len(ids) != 3 && len(ids) != 4, op == "create" && !died && !slices.Contains(ids, roomID(9)):
							t.Fatalf("step %d: %d rooms", n, len(ids))
						case op == "delete" && len(ids) != 2 && len(ids) != 3, op == "delete" && !died && slices.Contains(ids, roomID(2)):
							t.Fatalf("step %d: %d rooms", n, len(ids))
						}
					})
				})
				if t.Failed() {
					return
				}
			}
			if n < 4 {
				t.Fatalf("only %d steps were tried", n-1)
			}
			t.Logf("%d steps", n-2)
		})
	}
}

// A reset-owner that was interrupted right after it wrote its claim is finished
// by the next start: no room survives it.
func TestRoomsStartFinishesAResetOwner(t *testing.T) {
	for _, ownerGone := range []bool{false, true} {
		bubble(t, func(t *testing.T) {
			dir, _ := roomsDir(t)
			st, err := relay.OpenDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			_, claim, err := relay.NewClaim(time.Now().Add(time.Second), true)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.SaveClaim(claim); err != nil {
				t.Fatal(err)
			}
			if ownerGone {
				for _, f := range []string{relay.RegistryFile, relay.OwnerFile} {
					os.Remove(filepath.Join(dir, f))
				}
			}
			// A status look sees the state after the reset and changes nothing.
			before := tree(t, dir)
			if c, out, e := cli(t, "status", "--data", dir); c != 0 || strings.Contains(out, "rooms:") {
				t.Fatalf("status: %d %s %s", c, out, e)
			}
			if !maps.Equal(before, tree(t, dir)) {
				t.Fatal("status changed the directory")
			}
			if err := startErr(dir); err != nil {
				t.Fatal(err)
			}
			if _, ok := tree(t, dir)[relay.RoomsDir+"/"]; ok {
				t.Fatal("rooms survived the reset")
			}
		})
	}
}

// Rooms of one owner never go to another, also when the owner was changed by a
// version that knows nothing of rooms (2.1.x reset-owner and claim).
func TestRoomsNeverPassToAnotherOwner(t *testing.T) {
	bubble(t, func(t *testing.T) {
		dir, _ := roomsDir(t)
		other := relaytest.NewOwner(t)
		b, err := os.ReadFile(filepath.Join(dir, relay.OwnerFile))
		if err != nil {
			t.Fatal(err)
		}
		var o map[string]any
		if err := json.Unmarshal(b, &o); err != nil {
			t.Fatal(err)
		}
		o["x25519"], o["ed25519"] = hex.EncodeToString(other.Key.Public[:]), hex.EncodeToString(other.ID.Ed25519)
		b, _ = json.Marshal(o)
		os.WriteFile(filepath.Join(dir, relay.OwnerFile), b, 0o600)
		os.Remove(filepath.Join(dir, relay.RegistryFile))
		before := tree(t, dir)
		if err := startErr(dir); !errors.Is(err, relay.ErrCorrupt) || !strings.Contains(err.Error(), "another owner") {
			t.Fatalf("start: %v", err)
		}
		if !maps.Equal(before, tree(t, dir)) {
			t.Fatal("a refused start changed the directory")
		}
		// And a claim brings no room that was left on the disk with it.
		st, err := relay.OpenDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		rec, err := st.LoadOwner()
		if err != nil {
			t.Fatal(err)
		}
		if err := st.SaveOwner(*rec); err != nil {
			t.Fatal(err)
		}
		if len(roomDirs(t, dir)) != 0 {
			t.Fatal("a claim kept old rooms")
		}
	})
}

// Damage in any room keeps the relay from starting, and nothing is changed or
// cleaned up.
func TestRoomsDamageRefusesToStart(t *testing.T) {
	bubble(t, func(t *testing.T) {
		dir, _ := roomsDir(t)
		names := roomDirs(t, dir)
		room := relay.RoomsDir + "/" + names[0] + "/"
		other := relay.RoomsDir + "/" + names[1] + "/"
		read := func(n string) []byte {
			b, err := os.ReadFile(filepath.Join(dir, n))
			if err != nil {
				return nil
			}
			return b
		}
		// A leftover that a good start would remove.
		if err := os.Mkdir(filepath.Join(dir, relay.RoomsDir, strings.Repeat("0", 32)+".deleted"), 0o700); err != nil {
			t.Fatal(err)
		}
		cases := []struct {
			name, file string
			bad        []byte // nil: the file is removed
		}{
			{"key", room + relay.RoomKeyFile, []byte("{")},
			{"no key", room + relay.RoomKeyFile, nil},
			{"the key of another room", room + relay.RoomKeyFile, read(other + relay.RoomKeyFile)},
			{"the relay's key", room + relay.RoomKeyFile, read(relay.KeyFile)},
			{"room file", room + relay.RoomFile, []byte(`{"version":1}`)},
			{"no room file", room + relay.RoomFile, nil},
			{"capacity", room + relay.RoomFile, bytes.Replace(read(room+relay.RoomFile), []byte(`"maxMembers": 16`), []byte(`"maxMembers": 99`), 1)},
			{"registry", room + relay.RegistryFile, []byte("junk")},
			{"another room's registry", room + relay.RegistryFile, read(other + relay.RegistryFile)},
			{"rules", room + relay.RulesFile, []byte("junk")},
			{"invites", room + relay.InvitesFile, []byte("{")},
			{"passes", room + relay.PassesFile, []byte("{")},
			{"a file among the rooms", relay.RoomsDir + "/note", []byte("x")},
			{"a strange name", relay.RoomsDir + "/ABC/x", []byte("x")},
			{"retired rooms", relay.RetiredFile, []byte(`{"version":1,"rooms":["zz"]}`)},
		}
		for _, c := range cases {
			path := filepath.Join(dir, filepath.FromSlash(c.file))
			orig := read(c.file)
			if c.bad == nil {
				os.Remove(path)
			} else {
				os.MkdirAll(filepath.Dir(path), 0o700)
				if err := os.WriteFile(path, c.bad, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			before := tree(t, dir)
			err := startErr(dir)
			if !errors.Is(err, relay.ErrCorrupt) {
				t.Fatalf("%s: %v", c.name, err)
			}
			if !maps.Equal(before, tree(t, dir)) {
				t.Fatalf("%s: a refused start changed the directory", c.name)
			}
			if orig != nil {
				os.WriteFile(path, orig, 0o600)
			} else {
				os.Remove(path)
				os.Remove(filepath.Join(dir, relay.RoomsDir, "ABC"))
			}
		}
		if err := startErr(dir); err != nil {
			t.Fatalf("restored: %v", err)
		}
		if n := len(roomDirs(t, dir)); n != 2 {
			t.Fatalf("%d room directories after a good start", n)
		}
		if c, out, e := cli(t, "status", "--data", dir); c != 0 || !strings.Contains(out, "rooms: 3") || !strings.Contains(out, "invites: 2 active") {
			t.Fatalf("status: %d %s %s", c, out, e)
		}
	})
}

// ownerHash is what a room file says about its owner.
func ownerHash(x25519, ed25519 string) string {
	h := sha256.New()
	h.Write([]byte("squadvoice room owner"))
	for _, k := range []string{x25519, ed25519} {
		b, _ := hex.DecodeString(k)
		h.Write(b)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// The loader of room directories takes any bytes and any names without failing
// in another way than with an error, and what it accepts a relay can hold.
func FuzzRoomDirectory(f *testing.F) {
	const fixture = "testdata/relay-2.1.3/data"
	base := f.TempDir()
	if err := os.CopyFS(base, os.DirFS(fixture)); err != nil {
		f.Fatal(err)
	}
	owner, err := os.ReadFile(filepath.Join(base, relay.OwnerFile))
	if err != nil {
		f.Fatal(err)
	}
	var o struct {
		X25519  string `json:"x25519"`
		Ed25519 string `json:"ed25519"`
	}
	if err := json.Unmarshal(owner, &o); err != nil {
		f.Fatal(err)
	}
	name := strings.Repeat("1", 32)
	key := []byte(`{"version":1,"private":"` + strings.Repeat("42", 32) + `"}`)
	room := []byte(`{"version":1,"room":"0102030405060708","maxMembers":16,"owner":"` + ownerHash(o.X25519, o.Ed25519) + `"}`)
	f.Add(name, key, room, []byte{}, []byte{}, []byte{})
	f.Add(name+".new", []byte("{"), room, []byte("x"), []byte("{}"), []byte("{}"))
	f.Add("x", key, []byte{}, []byte{}, []byte(`{"version":1,"invites":[]}`), []byte(`{"version":1,"active":[],"ended":[]}`))
	f.Fuzz(func(t *testing.T, name string, key, room, registry, invites, passes []byte) {
		if name == "" || name == "." || name == ".." || len(name) > 64 || strings.ContainsAny(name, "/\\:\x00") {
			t.Skip()
		}
		dir := t.TempDir()
		if err := os.CopyFS(dir, os.DirFS(base)); err != nil {
			t.Fatal(err)
		}
		rd := filepath.Join(dir, relay.RoomsDir, name)
		if err := os.MkdirAll(rd, 0o700); err != nil {
			t.Skip() // a name this system cannot hold
		}
		for file, b := range map[string][]byte{relay.RoomKeyFile: key, relay.RoomFile: room, relay.RegistryFile: registry,
			relay.InvitesFile: invites, relay.PassesFile: passes} {
			if len(b) > 0 {
				if err := os.WriteFile(filepath.Join(rd, file), b, 0o600); err != nil {
					t.Skip()
				}
			}
		}
		st, err := relay.OpenDirReadOnly(dir)
		if err != nil {
			t.Fatal(err)
		}
		state, err := st.LoadReadOnly()
		if err != nil {
			return
		}
		for _, r := range state.Rooms {
			if r.ID == ([8]byte{}) || r.ID == state.Owner.Room || r.Key.Public == state.Key.Public || r.MaxMembers < 2 || r.MaxMembers > 16 {
				t.Fatalf("accepted a room that cannot be: capacity %d", r.MaxMembers)
			}
		}
	})
}

// failing is a System whose directory syncs fail while on is set.
type failing struct {
	relay.System
	on *atomic.Bool
}

func (f failing) SyncDir(dir string) error {
	if f.on.Load() && filepath.Base(dir) == relay.RoomsDir {
		return errors.New("test: disk error")
	}
	return f.System.SyncDir(dir)
}

// A disk error in the middle of a deletion: the room is gone at once all the
// same, and is not there after a restart.
func TestRoomsDeleteWithADiskError(t *testing.T) { // serial: it replaces DefaultSystem
	var on atomic.Bool
	old := relay.DefaultSystem
	relay.DefaultSystem = failing{old, &on}
	defer func() { relay.DefaultSystem = old }()
	bubble(t, func(t *testing.T) {
		dir, _ := roomsDir(t)
		r := newRelay(t, relaytest.Options{Dir: dir})
		before := len(r.Run.ListRooms())
		on.Store(true)
		if err := r.Run.DeleteRoom(roomID(2)); err == nil {
			t.Fatal("the disk error was not reported")
		}
		on.Store(false)
		if n := len(r.Run.ListRooms()); n != before-1 {
			t.Fatalf("%d rooms run after the deletion, want %d", n, before-1)
		}
		r.Stop()
		r = newRelay(t, relaytest.Options{Dir: dir})
		if n := len(r.Run.ListRooms()); n != before-1 {
			t.Fatalf("%d rooms after a restart, want %d", n, before-1)
		}
		if n := len(roomDirs(t, dir)); n != before-2 {
			t.Fatalf("%d room directories are left, want %d", n, before-2)
		}
		r.Stop()
	})
}

// A deletion that stopped after it retired the ID is finished by the next start:
// a room with a retired ID never runs again.
func TestRoomsRetiredRoomDoesNotComeBack(t *testing.T) {
	bubble(t, func(t *testing.T) {
		dir, _ := roomsDir(t)
		id := roomID(2)
		b, _ := json.Marshal(map[string]any{"version": 1, "rooms": []string{hex.EncodeToString(id[:])}})
		if err := os.WriteFile(filepath.Join(dir, relay.RetiredFile), b, 0o600); err != nil {
			t.Fatal(err)
		}
		n := len(roomDirs(t, dir))
		r := newRelay(t, relaytest.Options{Dir: dir})
		for _, ri := range r.Run.ListRooms() {
			if ri.ID == id {
				t.Fatal("a deleted room runs again")
			}
		}
		if got := len(roomDirs(t, dir)); got != n-1 {
			t.Fatalf("%d room directories are left, want %d", got, n-1)
		}
		r.Stop()
	})
}

// I7 when the disk fails: the errors of a room's files name no directory.
func TestRoomsI7DiskErrorsNameNoRoom(t *testing.T) {
	bubble(t, func(t *testing.T) {
		logs := &syncBuf{}
		a := newRig(t, relaytest.Options{Logger: slogTo(logs)})
		b := addRoom(t, a, roomID(2))
		dirs := roomDirs(t, a.r.Dir)
		if len(dirs) != 1 {
			t.Fatalf("room directories: %v", dirs)
		}
		if err := os.RemoveAll(filepath.Join(a.r.Dir, relay.RoomsDir, dirs[0])); err != nil {
			t.Fatal(err)
		}
		if err := b.oc.Controller().PushRegistry(context.Background(), b.owner.Registry(t, 1)); err == nil {
			t.Fatal("the registry was saved without a directory")
		}
		if _, err := b.oc.Controller().CreateInvite(context.Background(), &b.r.Addr, b.owner.ID, b.owner.Room, invOpts()); err == nil {
			t.Fatal("the invite was saved without a directory")
		}
		time.Sleep(5 * time.Second)
		synctest.Wait()
		text := logs.String()
		for _, want := range []string{"saving the registry failed", "saving invites failed"} {
			if !strings.Contains(text, want) {
				t.Errorf("%q was not logged", want)
			}
		}
		if strings.Contains(text, dirs[0]) {
			t.Error("a room's directory is in the logs")
		}
	})
}
