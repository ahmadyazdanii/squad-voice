package relay_test

import (
	"context"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"squadvoice/internal/relay"
	"squadvoice/internal/relay/relaytest"
	"squadvoice/internal/relayctl"
	"squadvoice/internal/relaywire"
)

// ownedRelay is a claimed relay with a log that can be read and a watcher that
// looks at the data directory every 20 ms.
type ownedRelay struct {
	dir   string
	run   *relay.Running
	logs  *syncBuf
	owner *relaytest.Owner
	conn  *relayctl.Conn
	addr  relaywire.Address
}

func newOwnedRelay(t *testing.T) *ownedRelay {
	t.Helper()
	o := &ownedRelay{dir: t.TempDir(), logs: &syncBuf{}, owner: relaytest.NewOwner(t)}
	res, err := relay.Init(relay.InitOptions{Dir: o.dir, Public: "127.0.0.1:7788"})
	if err != nil {
		t.Fatal(err)
	}
	o.run, err = relay.Start(relay.RunOptions{Dir: o.dir, Listen: "127.0.0.1:0", Version: "test",
		Logger: slogTo(o.logs), Timings: relaytest.Timings(0),
		Watch: 20 * time.Millisecond, StatusEvery: 50 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(o.run.Stop)
	st, err := relay.OpenDirReadOnly(o.dir)
	if err != nil {
		t.Fatal(err)
	}
	k, err := st.LoadKey()
	if err != nil {
		t.Fatal(err)
	}
	o.addr = relaywire.Address{Key: k.Public, Candidates: []netip.AddrPort{o.run.Addr}}
	o.conn, err = relayctl.Claim(context.Background(), relaytest.Patient(o.cfg(o.owner.Device)), res.ClaimCode, o.owner.Sign, o.owner.Room)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(o.conn.Abandon)
	return o
}

func (o *ownedRelay) cfg(d *relaytest.Device) relayctl.DialConfig {
	a := o.addr
	return relayctl.DialConfig{Relay: &a, Key: d.Key, HandshakeTimeout: 900 * time.Millisecond, PingEvery: 100 * time.Millisecond}
}

func (o *ownedRelay) closed(t *testing.T) {
	t.Helper()
	relaytest.Eventually(t, 5*time.Second, "the room closes", func() bool { return !o.run.Srv.RelayInfo().OwnerSet })
	select {
	case <-o.conn.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("the owner is still connected")
	}
	// nobody comes in: not the old owner, not a stranger
	for _, d := range []*relaytest.Device{o.owner.Device, relaytest.NewDevice(t)} {
		if c, err := relayctl.Dial(context.Background(), o.cfg(d)); err == nil {
			c.Abandon()
			t.Fatal("a closed relay answered")
		}
	}
}

// The owner file is what makes the relay claimed. A relay that finds it gone
// while it still has an owner in memory closes its room, and says so once.
func TestRelayClosesItsRoomWhenTheOwnerFileIsGone(t *testing.T) {
	t.Parallel()
	o := newOwnedRelay(t)
	if err := os.Remove(filepath.Join(o.dir, relay.OwnerFile)); err != nil {
		t.Fatal(err)
	}
	o.closed(t)
	time.Sleep(300 * time.Millisecond) // many more looks at the directory
	if n := strings.Count(o.logs.String(), "closing the room"); n != 1 {
		t.Fatalf("logged %d times:\n%s", n, o.logs.String())
	}
}

// If the claim file, in which reset-owner says that the owner must go, cannot be
// read, the relay cannot tell whether it was told to forget its owner. It closes.
func TestRelayClosesItsRoomWhenTheClaimFileCannotBeRead(t *testing.T) {
	t.Parallel()
	o := newOwnedRelay(t)
	if err := os.WriteFile(filepath.Join(o.dir, relay.ClaimFile), []byte("{ not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	o.closed(t)
	time.Sleep(300 * time.Millisecond)
	if n := strings.Count(o.logs.String(), "closing the room"); n != 1 {
		t.Fatalf("logged %d times:\n%s", n, o.logs.String())
	}
	// nothing on disk was changed by it: the operator has to look at what is there
	if _, err := os.Stat(filepath.Join(o.dir, relay.OwnerFile)); err != nil {
		t.Fatal("fail-closed removed the owner file")
	}
}

// A reset record that is older than the owner's claim is what is left of a
// reset that was applied long ago. It must not remove the owner who claimed
// since: it is ignored and removed.
func TestOldResetRecordDoesNotRemoveTheCurrentOwner(t *testing.T) {
	t.Parallel()
	o := newOwnedRelay(t)
	_, old, err := relay.NewClaim(time.Now().Add(-time.Hour), true)
	if err != nil {
		t.Fatal(err)
	}
	st, err := relay.OpenDir(o.dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SaveClaim(old); err != nil {
		t.Fatal(err)
	}
	relaytest.Eventually(t, 5*time.Second, "the old record is removed", func() bool {
		_, err := os.Stat(filepath.Join(o.dir, relay.ClaimFile))
		return os.IsNotExist(err)
	})
	time.Sleep(200 * time.Millisecond)
	if !o.run.Srv.RelayInfo().OwnerSet {
		t.Fatal("an old reset record removed the owner")
	}
	select {
	case <-o.conn.Done():
		t.Fatal("the owner was disconnected")
	default:
	}
	// and a restart does not mistake it for an interrupted reset either
	if err := st.SaveClaim(old); err != nil {
		t.Fatal(err)
	}
	o.conn.Close()
	o.run.Stop()
	state, err := st.Load()
	if err != nil {
		t.Fatal(err)
	}
	if state.Owner == nil {
		t.Fatal("a restart took an old reset record for an interrupted reset")
	}
	if _, err := os.Stat(filepath.Join(o.dir, relay.ClaimFile)); !os.IsNotExist(err) {
		t.Fatal("the old record is still there")
	}
}

// Once a running relay has applied a reset, the flag is cleared on disk: left
// there, it would be mistaken for a new reset by whoever claims next.
func TestResetFlagIsClearedOnceApplied(t *testing.T) {
	t.Parallel()
	o := newOwnedRelay(t)
	res, err := relay.ResetOwner(o.dir, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	o.closed(t)
	st, _ := relay.OpenDirReadOnly(o.dir)
	relaytest.Eventually(t, 5*time.Second, "the flag is cleared", func() bool {
		c, err := st.LoadClaim()
		return err == nil && c != nil && !c.Reset
	})
	// the new owner claims with the new code and is not removed by the old flag
	n := relaytest.NewOwner(t)
	c, err := relayctl.Claim(context.Background(), relaytest.Patient(o.cfg(n.Device)), res.ClaimCode, n.Sign, n.Room)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Abandon()
	time.Sleep(300 * time.Millisecond)
	if !o.run.Srv.RelayInfo().OwnerSet {
		t.Fatal("the new owner was removed")
	}
}
