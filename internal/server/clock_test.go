package server

import (
	"path/filepath"
	"testing"
	"time"

	"squadvoice/internal/client"
	"squadvoice/internal/proto"
)

func clockPeer(t *testing.T, key proto.Keypair, st *proto.Stamper) *client.Session {
	p := newClient(t, client.Config{Key: key, Name: "Dev", Timings: cliTimings(), Bind4: "127.0.0.1:0", Stamper: st})
	t.Cleanup(p.Close)
	return p
}

// A device whose clock went back a day (and that was restarted meanwhile) still
// joins: its Init stamps only go up because the last one is kept in a file. The
// control shows the problem: the same device without the file is refused by the
// host, which remembers the greatest stamp it saw from the key.
func TestDeviceStillJoinsAfterTheClockWentBack(t *testing.T) {
	bubble(t, func(t *testing.T) {
		h := newHost(t, hostOpts{})
		key := kp(t)
		h.mem.Add(key.Public, "dev", time.Now())
		store := proto.FileStamps{Path: filepath.Join(t.TempDir(), "init-stamp")}
		now := time.Now()

		p1 := clockPeer(t, key, proto.NewStamper(store, func() time.Time { return now }))
		if err := p1.ConnectRoom(h.room()); err != nil {
			t.Fatal(err)
		}
		waitState(t, p1, client.StateConnected)
		p1.Close()
		until(t, "the first session ends", func() bool { return len(h.srv.Users()) == 1 })

		back := now.Add(-24 * time.Hour)
		// control: no memory of the last stamp, the clock a day back
		ctl := clockPeer(t, key, proto.NewStamper(nil, func() time.Time { return back }))
		if err := ctl.ConnectRoom(h.room()); err != nil {
			t.Fatal(err)
		}
		waitEnded(t, ctl, client.ReasonUnreachable)

		// the device as it is: a new process reads the file
		p2 := clockPeer(t, key, proto.NewStamper(store, func() time.Time { return back }))
		if err := p2.ConnectRoom(h.room()); err != nil {
			t.Fatal(err)
		}
		waitState(t, p2, client.StateConnected)
	})
}
