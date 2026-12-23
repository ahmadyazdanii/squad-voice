package relay_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"squadvoice/internal/proto"
	"squadvoice/internal/relay"
	"squadvoice/internal/relay/relaytest"
	"squadvoice/internal/relayctl"
	"squadvoice/internal/server"
)

// Manage requests and a disk that is slow or fails, and what can happen to the
// relay while one is in work. These tests are serial: they replace DefaultSystem.

// hooked is a System that asks hook before every directory sync.
type hooked struct {
	relay.System
	hook func(dir string) error
}

func (h hooked) SyncDir(dir string) error {
	if err := h.hook(dir); err != nil {
		return err
	}
	return h.System.SyncDir(dir)
}

// gate holds the first goroutine that syncs the rooms directory after shut, so a
// room that is being made is complete on disk and not yet running.
type gate struct {
	c     atomic.Pointer[chan struct{}]
	taken atomic.Bool
}

func (g *gate) shut() {
	c := make(chan struct{}) // made in the bubble of the caller
	g.taken.Store(false)
	g.c.Store(&c)
}

func (g *gate) open() {
	if c := g.c.Swap(nil); c != nil {
		close(*c)
	}
}

func (g *gate) hook(dir string) error {
	if c := g.c.Load(); c != nil && filepath.Base(dir) == relay.RoomsDir && g.taken.CompareAndSwap(false, true) {
		<-*c
		// As on Linux, where a directory that is gone meanwhile cannot be synced;
		// on Windows the sync does nothing.
		_, err := os.Stat(dir)
		return err
	}
	return nil
}

func useSystem(t *testing.T, hook func(dir string) error) {
	t.Helper()
	old := relay.DefaultSystem
	relay.DefaultSystem = hooked{old, hook}
	t.Cleanup(func() { relay.DefaultSystem = old })
}

type created struct {
	key [32]byte
	err error
}

func createLater(m *relayctl.Manager, b byte) <-chan created {
	c := make(chan created, 1)
	go func() {
		key, err := m.Create(context.Background(), roomID(b), 0)
		c <- created{key, err}
	}()
	synctest.Wait()
	return c
}

// A disk that does not answer: the request is not answered either, everything
// else goes on, and the repeated request makes no second room.
func TestManageSlowDisk(t *testing.T) {
	var g0 gate
	useSystem(t, g0.hook)
	bubble(t, func(t *testing.T) {
		g := newRig(t, relaytest.Options{})
		b := addRoom(t, g, roomID(2))
		member := relaytest.NewDevice(t)
		g.pushRegistry(1, relaytest.Entry(member, "M", true))
		m := g.manager()
		g0.shut()
		start := time.Now()
		if _, err := m.Create(context.Background(), roomID(3), 0); !errors.Is(err, relayctl.ErrNoAnswer) || time.Since(start) != 6*time.Second {
			t.Fatalf("create on a stuck disk: %v after %v", err, time.Since(start))
		}
		// Rooms work on: a member comes into the first, the owner pushes to both.
		start = time.Now()
		mc := g.member(member)
		g.pushRules(1, 0, 0, 0, false)
		b.pushRegistry(2)
		if d := time.Since(start); d != 0 {
			t.Fatalf("the rooms took %v", d)
		}
		m2 := g.manager() // the handshake waits for no disk
		time.Sleep(20 * time.Second)
		if done(mc.Done()) || done(g.oc.Done()) || done(b.oc.Done()) || done(m2.Done()) {
			t.Fatal("disconnected")
		}
		g0.open()
		synctest.Wait()
		key, err := m2.Create(context.Background(), roomID(3), 0)
		if err != nil || len(g.r.Run.ListRooms()) != 3 || g.r.Run.RoomServer(key) == nil {
			t.Fatalf("after the disk came back: %v, %d rooms", err, len(g.r.Run.ListRooms()))
		}
	})
}

func TestManageFailingDisk(t *testing.T) {
	var failRooms, failData atomic.Bool
	var data atomic.Pointer[string]
	useSystem(t, func(dir string) error {
		if (failRooms.Load() && filepath.Base(dir) == relay.RoomsDir) || (failData.Load() && data.Load() != nil && dir == *data.Load()) {
			return errors.New("test: disk error")
		}
		return nil
	})
	bubble(t, func(t *testing.T) {
		ctx := context.Background()
		logs := &syncBuf{}
		g := newRig(t, relaytest.Options{Logger: slogTo(logs)})
		data.Store(&g.r.Dir)
		m := g.manager()
		for _, on := range []*atomic.Bool{&failRooms, &failData} {
			on.Store(true)
			if _, err := m.Create(ctx, roomID(2), 0); !errors.Is(err, relayctl.ErrUnavailable) {
				t.Fatalf("create: %v", err)
			}
			on.Store(false)
			if n := len(g.r.Run.ListRooms()); n != 1 || len(roomDirs(t, g.r.Dir)) != 0 {
				t.Fatalf("a failed create left %d rooms", n)
			}
		}
		if _, err := m.Create(ctx, roomID(2), 0); err != nil {
			t.Fatal(err)
		}
		if _, err := m.Create(ctx, roomID(3), 0); err != nil {
			t.Fatal(err)
		}
		dirs := roomDirs(t, g.r.Dir)

		// The ID cannot be retired: the room stays.
		failData.Store(true)
		if err := m.Delete(ctx, roomID(2)); !errors.Is(err, relayctl.ErrUnavailable) {
			t.Fatalf("delete: %v", err)
		}
		failData.Store(false)
		if n := len(g.r.Run.ListRooms()); n != 3 {
			t.Fatalf("a failed delete left %d rooms", n)
		}
		// The room goes and only the disk's last word is missing: it is deleted.
		failRooms.Store(true)
		if err := m.Delete(ctx, roomID(2)); err != nil {
			t.Fatalf("delete: %v", err)
		}
		failRooms.Store(false)
		if n := len(g.r.Run.ListRooms()); n != 2 {
			t.Fatalf("%d rooms", n)
		}
		text := logs.String()
		if !strings.Contains(text, "a room request failed") || !strings.Contains(text, "not erased yet") {
			t.Fatal("the failures are not logged")
		}
		for _, s := range append(dirs, filepath.Base(g.r.Dir), relay.RoomFile, relay.RoomKeyFile) {
			if strings.Contains(text, s) {
				t.Errorf("a path or a room's directory is in the log")
			}
		}
	})
}

// A reset-owner while a room is being made: the reset waits for the room and
// removes it with the others.
func TestManageResetOwnerDuringCreate(t *testing.T) {
	var g0 gate
	useSystem(t, g0.hook)
	bubble(t, func(t *testing.T) {
		g := newRig(t, relaytest.Options{Watch: productWatch, StatusEvery: productStatus})
		m := g.manager()
		g0.shut()
		result := createLater(m, 2)
		res, err := relay.ResetOwner(g.r.Dir, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(productWatch) // the watcher is now waiting for the create
		synctest.Wait()
		if !g.r.Srv().RelayInfo().OwnerSet {
			t.Fatal("setup: the reset did not have to wait")
		}
		g0.open()
		until(t, time.Second, "the reset", func() bool { return !g.r.Srv().RelayInfo().OwnerSet })
		// reset-owner removed the directory of the rooms, so the room was not saved.
		// That answer and the end of the session race.
		if r := <-result; !errors.Is(r.err, relayctl.ErrUnavailable) && !errors.Is(r.err, relayctl.ErrEnded) {
			t.Fatalf("create: %v", r.err)
		}
		if !done(m.Done()) || len(roomDirs(t, g.r.Dir)) != 0 {
			t.Fatalf("%d room directories after the reset", len(roomDirs(t, g.r.Dir)))
		}
		owner := relaytest.NewOwner(t)
		g.r.ClaimWith(owner, res.ClaimCode)
		if list := g.r.Run.ListRooms(); len(list) != 1 || list[0].ID != [8]byte(owner.Room) {
			t.Fatalf("the new owner has %d rooms", len(list))
		}
	})
}

// The other order, which must not deadlock: the reset holds the rooms and waits
// for a room's disk when the request arrives.
func TestManageCreateDuringResetOwner(t *testing.T) {
	bubble(t, func(t *testing.T) {
		var hold atomic.Pointer[chan struct{}]
		g := newRig(t, relaytest.Options{Watch: productWatch, StatusEvery: productStatus,
			WrapStore: func(first bool, s server.RelayStore) server.RelayStore {
				if first {
					return s
				}
				return slowStore{s, func() <-chan struct{} {
					if c := hold.Load(); c != nil {
						return *c
					}
					return nil
				}}
			}})
		b := addRoom(t, g, roomID(2))
		m := g.manager()
		c := make(chan struct{})
		hold.Store(&c)
		doc := b.owner.Registry(t, 2)
		go func() { _ = b.oc.Controller().PushRegistry(context.Background(), doc) }()
		synctest.Wait()
		if _, err := relay.ResetOwner(g.r.Dir, time.Now()); err != nil {
			t.Fatal(err)
		}
		time.Sleep(productWatch) // the reset is now closing the second room, which waits for its disk
		synctest.Wait()
		result := createLater(m, 3)
		close(c)
		until(t, time.Second, "the reset", func() bool { return !g.r.Srv().RelayInfo().OwnerSet })
		if r := <-result; !errors.Is(r.err, relayctl.ErrEnded) {
			t.Fatalf("create: %v", r.err)
		}
		if n := len(roomDirs(t, g.r.Dir)); n != 0 {
			t.Fatalf("%d room directories", n)
		}
	})
}

func TestManageFailClosedDuringCreate(t *testing.T) {
	var g0 gate
	useSystem(t, g0.hook)
	bubble(t, func(t *testing.T) {
		g, _ := closedRig(t)
		m := g.manager()
		g0.shut()
		result := createLater(m, 2)
		if err := os.Remove(filepath.Join(g.r.Dir, relay.OwnerFile)); err != nil {
			t.Fatal(err)
		}
		time.Sleep(productWatch)
		synctest.Wait()
		g0.open()
		until(t, time.Second, "closed", func() bool { return !g.r.Srv().RelayInfo().OwnerSet })
		r := <-result
		if r.err != nil && !errors.Is(r.err, relayctl.ErrEnded) {
			t.Fatalf("create: %v", r.err)
		}
		if !done(m.Done()) || (r.err == nil && g.r.Run.RoomServer(r.key) != nil) {
			t.Fatal("something stayed open")
		}
		if _, err := relayctl.DialManage(g.ctx, g.r.DialConfig(g.owner.Device)); !errors.Is(err, relayctl.ErrNoManage) {
			t.Fatalf("a closed relay: %v", err)
		}
		// And a manage Init is not answered at all.
		p := newProbe(t, g, strangerHost)
		p.send(initAt(t, g.owner.Key, g.r.Addr.Key, proto.ModeManage, proto.DefaultStamper.Next()).Datagram())
		p.silent(time.Second, "a closed relay")
	})
}

// Stopping the relay waits for the request in work and drops what follows.
func TestManageStopDuringCreate(t *testing.T) {
	var g0 gate
	useSystem(t, g0.hook)
	bubble(t, func(t *testing.T) {
		g := newRig(t, relaytest.Options{})
		m := g.manager()
		g0.shut()
		result := createLater(m, 2)
		stopped := make(chan struct{})
		go func() { g.r.Run.Stop(); close(stopped) }()
		if done(stopped) {
			t.Fatal("stopped in the middle of a create")
		}
		g0.open()
		if !done(stopped) {
			t.Fatal("did not stop")
		}
		if r := <-result; r.err != nil && !errors.Is(r.err, relayctl.ErrEnded) {
			t.Fatalf("create: %v", r.err)
		}
		if !done(m.Done()) {
			t.Fatal("the manage session was not told")
		}
		g.r.Run = nil
		g.r.Start()
		if n := len(g.r.Run.ListRooms()); n != 2 {
			t.Fatalf("%d rooms after a restart", n)
		}
	})
}
