package relay_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"squadvoice/internal/relay"
	"squadvoice/internal/relay/relaytest"
)

// closedRig is a claimed relay with a log that can be read and the product's
// watcher: it looks at the data directory every second of virtual time.
func closedRig(t *testing.T) (*rig, *syncBuf) {
	t.Helper()
	logs := &syncBuf{}
	g := newRig(t, relaytest.Options{Watch: productWatch, StatusEvery: productStatus, Logger: slogTo(logs)})
	return g, logs
}

// closed asserts that the relay has closed its room: no owner, the owner's session
// ended, and nobody comes in, not the old owner and not a stranger. The relay must
// have looked at the directory (every productWatch) by then.
func (g *rig) closed(t *testing.T) {
	t.Helper()
	until(t, productWatch+100*time.Millisecond, "the room closes", func() bool { return !g.r.Srv().RelayInfo().OwnerSet })
	if !done(g.oc.Done()) {
		t.Fatal("the owner is still connected")
	}
	for _, d := range []*relaytest.Device{g.owner.Device, relaytest.NewDevice(t)} {
		if c, err := g.r.TryDial(d); err == nil {
			c.Abandon()
			t.Fatal("a closed relay answered")
		}
	}
}

// closedOnce asserts that the relay said that it closed the room exactly once,
// however often it has looked at the directory since: ten seconds of virtual time
// are ten looks.
func closedOnce(t *testing.T, logs *syncBuf) {
	t.Helper()
	time.Sleep(10 * productWatch)
	if n := strings.Count(logs.String(), "closing the room"); n != 1 {
		t.Fatalf("logged %d times:\n%s", n, logs.String())
	}
}

// The owner file is what makes the relay claimed. A relay that finds it gone
// while it still has an owner in memory closes its room, and says so once.
func TestRelayClosesItsRoomWhenTheOwnerFileIsGone(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g, logs := closedRig(t)
		if err := os.Remove(filepath.Join(g.r.Dir, relay.OwnerFile)); err != nil {
			t.Fatal(err)
		}
		g.closed(t)
		closedOnce(t, logs)
	})
}

// If the claim file, in which reset-owner says that the owner must go, cannot be
// read, the relay cannot tell whether it was told to forget its owner. It closes.
func TestRelayClosesItsRoomWhenTheClaimFileCannotBeRead(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g, logs := closedRig(t)
		if err := os.WriteFile(filepath.Join(g.r.Dir, relay.ClaimFile), []byte("{ not json"), 0o600); err != nil {
			t.Fatal(err)
		}
		g.closed(t)
		closedOnce(t, logs)
		// nothing on disk was changed by it: the operator has to look at what is there
		if _, err := os.Stat(filepath.Join(g.r.Dir, relay.OwnerFile)); err != nil {
			t.Fatal("fail-closed removed the owner file")
		}
	})
}

// A reset record that is older than the owner's claim is what is left of a
// reset that was applied long ago. It must not remove the owner who claimed
// since: it is ignored and removed.
func TestOldResetRecordDoesNotRemoveTheCurrentOwner(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g, _ := closedRig(t)
		_, old, err := relay.NewClaim(time.Now().Add(-time.Hour), true)
		if err != nil {
			t.Fatal(err)
		}
		st, err := relay.OpenDir(g.r.Dir)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.SaveClaim(old); err != nil {
			t.Fatal(err)
		}
		until(t, productWatch+100*time.Millisecond, "the old record is removed", func() bool {
			_, err := os.Stat(filepath.Join(g.r.Dir, relay.ClaimFile))
			return os.IsNotExist(err)
		})
		time.Sleep(10 * productWatch)
		if !g.r.Srv().RelayInfo().OwnerSet {
			t.Fatal("an old reset record removed the owner")
		}
		if done(g.oc.Done()) {
			t.Fatal("the owner was disconnected")
		}
		// and a restart does not mistake it for an interrupted reset either
		if err := st.SaveClaim(old); err != nil {
			t.Fatal(err)
		}
		g.oc.Close()
		g.r.Stop()
		state, err := st.Load()
		if err != nil {
			t.Fatal(err)
		}
		if state.Owner == nil {
			t.Fatal("a restart took an old reset record for an interrupted reset")
		}
		if _, err := os.Stat(filepath.Join(g.r.Dir, relay.ClaimFile)); !os.IsNotExist(err) {
			t.Fatal("the old record is still there")
		}
	})
}

// Once a running relay has applied a reset, the flag is cleared on disk: left
// there, it would be mistaken for a new reset by whoever claims next.
func TestResetFlagIsClearedOnceApplied(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g, _ := closedRig(t)
		res, err := relay.ResetOwner(g.r.Dir, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		g.closed(t)
		st, _ := relay.OpenDirReadOnly(g.r.Dir)
		until(t, productWatch+100*time.Millisecond, "the flag is cleared", func() bool {
			c, err := st.LoadClaim()
			return err == nil && c != nil && !c.Reset
		})
		// the new owner claims with the new code and is not removed by the old flag
		g.r.ClaimWith(relaytest.NewOwner(t), res.ClaimCode)
		time.Sleep(10 * productWatch)
		if !g.r.Srv().RelayInfo().OwnerSet {
			t.Fatal("the new owner was removed")
		}
	})
}
