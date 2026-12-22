package relay_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"squadvoice/internal/proto"
	"squadvoice/internal/relay"
	"squadvoice/internal/relay/relaytest"
	"squadvoice/internal/server"
)

// fakeSys plays the operating system: who runs the program, who owns the data
// directory, and a record of what was handed over and synced. It lets the rules
// for root and for the wrong user be tested by someone who is neither.
type fakeSys struct {
	mu       sync.Mutex
	euid     int
	uid, gid int
	chowned  []chown
	synced   int
	chownErr error
}

type chown struct {
	path     string
	uid, gid int
}

func (f *fakeSys) Euid() int                        { return f.euid }
func (f *fakeSys) DirOwner(string) (int, int, bool) { return f.uid, f.gid, true }
func (f *fakeSys) SyncDir(string) error             { f.mu.Lock(); f.synced++; f.mu.Unlock(); return nil }
func (f *fakeSys) Chown(p string, uid, gid int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.chownErr != nil {
		return f.chownErr
	}
	f.chowned = append(f.chowned, chown{p, uid, gid})
	return nil
}

// writeEverything saves one of each kind of file and then removes the owner's.
func writeEverything(t *testing.T, st *relay.Store) (writes int) {
	t.Helper()
	k, err := proto.GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	_, claim, err := relay.NewClaim(time.Now(), false)
	if err != nil {
		t.Fatal(err)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		writes++
	}
	must(st.SaveKey(k))
	must(st.SaveConfig(relay.Config{Port: 7788, Public: []string{"203.0.113.1:7788"}, Address: "x"}))
	must(st.SaveClaim(claim))
	must(st.SaveOwner(server.OwnerRecord{X25519: [32]byte{1}, Ed25519: [32]byte{2}, Room: [8]byte{3}, Claimed: time.Now()}))
	must(st.SaveRegistry([]byte("registry")))
	must(st.SaveRules([]byte("rules")))
	must(st.SaveInvites(nil))
	must(st.SavePasses(server.PassState{}))
	return writes
}

// A command run as root writes files that the relay's own user must be able to
// read: they go to the owner and group of the data directory, each one before it
// is put in place. Everyone else's files already belong to the right user.
func TestRootHandsItsFilesToTheDirectoryOwner(t *testing.T) {
	dir := t.TempDir()
	sys := &fakeSys{euid: 0, uid: 1000, gid: 1001}
	st, err := relay.OpenDirWith(dir, sys)
	if err != nil {
		t.Fatal(err)
	}
	n := writeEverything(t, st)
	if len(sys.chowned) != n {
		t.Fatalf("%d files written, %d handed over", n, len(sys.chowned))
	}
	for _, c := range sys.chowned {
		if c.uid != 1000 || c.gid != 1001 || filepath.Dir(c.path) != dir || !strings.Contains(filepath.Base(c.path), ".tmp") {
			t.Fatalf("handed over %+v", c)
		}
	}
	if err := st.ClearOwnerState(); err != nil {
		t.Fatal(err)
	}
	// every rename and every removal is followed by a sync of the directory
	removed := 5
	if sys.synced < n+removed {
		t.Fatalf("directory synced %d times for %d writes and %d removals", sys.synced, n, removed)
	}
	// no temporary file is left behind
	es, _ := os.ReadDir(dir)
	for _, e := range es {
		if strings.Contains(e.Name(), ".tmp") {
			t.Fatalf("leftover %s", e.Name())
		}
	}

	// the owner of the directory itself, and root in a directory of root: nothing to hand over
	for _, s := range []*fakeSys{{euid: 1000, uid: 1000, gid: 1000}, {euid: 0, uid: 0, gid: 0}} {
		st2, err := relay.OpenDirWith(t.TempDir(), s)
		if err != nil {
			t.Fatal(err)
		}
		writeEverything(t, st2)
		if len(s.chowned) != 0 {
			t.Fatalf("euid %d, owner %d: %d files handed over", s.euid, s.uid, len(s.chowned))
		}
	}

	// a failed hand-over fails the write and leaves nothing in place
	bad := &fakeSys{euid: 0, uid: 1000, gid: 1000, chownErr: errors.New("operation not permitted")}
	st3, err := relay.OpenDirWith(t.TempDir(), bad)
	if err != nil {
		t.Fatal(err)
	}
	if err := st3.SaveClaim(&server.ClaimRecord{Created: time.Now(), Expires: time.Now()}); err == nil {
		t.Fatal("a file that could not be handed over was kept")
	}
	if es, _ := os.ReadDir(st3.Dir()); len(es) != 0 {
		t.Fatalf("left behind: %v", es)
	}
}

// Not root and not the owner of the directory: whatever the command wrote would
// be unreadable by the service. Every command that writes refuses and says which
// user to use; the ones that only look do not mind.
func TestWrongUserIsRefusedByEveryWritingCommand(t *testing.T) { // serial: it replaces DefaultSystem
	dir := filepath.Join(t.TempDir(), "data")
	if c, _, e := cli(t, "init", "--public", "203.0.113.5", "--data", dir); c != 0 {
		t.Fatalf("init: %s", e)
	}
	old := relay.DefaultSystem
	relay.DefaultSystem = &fakeSys{euid: 4242, uid: 1000, gid: 1000}
	defer func() { relay.DefaultSystem = old }()
	if _, err := relay.OpenDirWith(dir, relay.DefaultSystem); !errors.Is(err, relay.ErrNotDirOwner) {
		t.Fatalf("OpenDir: %v", err)
	}
	for _, args := range [][]string{
		{"init", "--public", "203.0.113.5", "--data", dir},
		{"reset-owner", "--data", dir},
		{"run", "--data", dir, "--listen", "127.0.0.1:0"},
	} {
		c, _, e := cli(t, args...)
		if c == 0 || !strings.Contains(e, "sudo -u ") || !strings.Contains(e, "1000") && !strings.Contains(e, "belongs to the user") {
			t.Fatalf("%v: exit %d, %q", args[0], c, e)
		}
	}
	// nothing was written by the refused commands
	if st, err := relay.OpenDirReadOnly(dir); err != nil {
		t.Fatal(err)
	} else if c, err := st.LoadClaim(); err != nil || c == nil || c.Reset {
		t.Fatalf("the claim changed: %+v %v", c, err)
	}
	for _, args := range [][]string{{"status", "--data", dir}, {"address", "--data", dir}, {"version"}} {
		if c, _, e := cli(t, args...); c != 0 {
			t.Fatalf("%v failed for the wrong user: %s", args[0], e)
		}
	}
}

func snapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	es, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range es {
		fi, _ := e.Info()
		b, _ := os.ReadFile(filepath.Join(dir, e.Name()))
		out[e.Name()] = string(b) + "|" + fi.Mode().String() + "|" + fi.ModTime().String()
	}
	return out
}

// The status command looks and touches nothing: not the files that are out of
// date or unfinished, not their modes.
func TestStatusNeverChangesAFile(t *testing.T) {
	bubble(t, func(t *testing.T) {
		dir, _ := claimedDir(t)
		st, err := relay.OpenDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		cases := map[string]func(){
			"an interrupted reset": func() {
				_, rec, _ := relay.NewClaim(time.Now().Add(time.Minute), true)
				if err := st.SaveClaim(rec); err != nil {
					t.Fatal(err)
				}
			},
			"an old reset record": func() {
				_, rec, _ := relay.NewClaim(time.Now().Add(-time.Hour), true)
				if err := st.SaveClaim(rec); err != nil {
					t.Fatal(err)
				}
			},
			"a claim left behind": func() {
				_, rec, _ := relay.NewClaim(time.Now(), false)
				if err := st.SaveClaim(rec); err != nil {
					t.Fatal(err)
				}
			},
		}
		if runtime.GOOS != "windows" { // a file that others could read must not be fixed by looking at it
			cases["a loose mode"] = func() {
				if err := os.Chmod(filepath.Join(dir, relay.InvitesFile), 0o644); err != nil {
					t.Fatal(err)
				}
			}
		}
		for name, setup := range cases {
			setup()
			before := snapshot(t, dir)
			if c, out, e := cli(t, "status", "--data", dir); c != 0 && name != "an interrupted reset" || strings.Contains(out, "DAMAGED") {
				t.Fatalf("%s: status exit %d: %s %s", name, c, out, e)
			}
			if after := snapshot(t, dir); len(after) != len(before) {
				t.Fatalf("%s: status changed the set of files: %v -> %v", name, keys(before), keys(after))
			} else {
				for k, v := range before {
					if after[k] != v {
						t.Fatalf("%s: status changed %s", name, k)
					}
				}
			}
		}
		// the interrupted reset is shown as it will be after the next start: no owner
		_, rec, _ := relay.NewClaim(time.Now().Add(time.Minute), true)
		st.SaveClaim(rec)
		if _, out, _ := cli(t, "status", "--data", dir); !strings.Contains(out, "owner: not set") {
			t.Fatalf("status of an interrupted reset: %q", out)
		}
	})
}

func keys(m map[string]string) []string {
	var l []string
	for k := range m {
		l = append(l, k)
	}
	return l
}

// reset-owner tells the operator what a running relay did: it confirms that the
// relay has no owner, or says that the old owner may still be in control.
func TestResetOwnerReportsWhatTheRunningRelayDid(t *testing.T) {
	bubble(t, func(t *testing.T) {
		// a running relay (it looks at its claim file every second) confirms
		g := newRig(t, relaytest.Options{Watch: productWatch, StatusEvery: productStatus})
		// An operator runs reset-owner some time after the claim. On virtual time the
		// claim takes no time at all, and the status the relay wrote at its start (no
		// owner yet, same millisecond) would look like a confirmation.
		time.Sleep(productStatus + time.Second)
		start := time.Now()
		c, out, errOut := cli(t, "reset-owner", "--data", g.r.Dir)
		if c != 0 || !strings.Contains(out, "has confirmed that it has no owner") || errOut != "" {
			t.Fatalf("running relay: exit %d\n%s\n%s", c, out, errOut)
		}
		if g.r.Srv().RelayInfo().OwnerSet {
			t.Fatal("the relay still has its owner after it confirmed")
		}
		if d := time.Since(start); d > productWatch+100*time.Millisecond {
			t.Fatalf("the confirmation took %v of virtual time, more than one look at the claim file", d)
		}

		// no relay is running
		dir := filepath.Join(t.TempDir(), "data")
		cli(t, "init", "--public", "203.0.113.5", "--data", dir)
		start = time.Now()
		c, out, errOut = cli(t, "reset-owner", "--data", dir)
		if c != 0 || !strings.Contains(out, "No running relay") {
			t.Fatalf("no relay: exit %d\n%s\n%s", c, out, errOut)
		}
		if d := time.Since(start); d != 0 {
			t.Fatalf("no relay: waited %v", d)
		}

		// a relay that is there (its status is fresh) and says it still has an owner
		writeStatus := func() {
			s := relay.StatusJSON{Version: 1, PID: 4321, Updated: time.Now().Unix(), UpdatedMs: time.Now().UnixMilli(), Started: time.Now().Unix(), OwnerSet: true}
			b, _ := json.Marshal(s)
			if err := os.WriteFile(filepath.Join(dir, relay.StatusFile), b, 0o600); err != nil {
				t.Error(err)
			}
		}
		// The first status is there before reset-owner looks: it looks at once, and
		// file I/O is not ordered by virtual time.
		writeStatus()
		stop := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				case <-time.After(time.Second):
					writeStatus()
				}
			}
		}()
		start = time.Now()
		c, out, errOut = cli(t, "reset-owner", "--data", dir)
		close(stop)
		wg.Wait()
		if c == 0 || !strings.Contains(errOut, "may still be in control") || !strings.Contains(errOut, "restart") || !strings.Contains(errOut, "4321") {
			t.Fatalf("an unconfirmed reset: exit %d\n%s\n%s", c, out, errOut)
		}
		if !strings.Contains(out, "Claim the relay again") {
			t.Fatalf("the new claim code is not shown: %q", out)
		}
		// it waited for the whole of ResetWait, in virtual time
		if d := time.Since(start); d < relay.ResetWait || d > relay.ResetWait+100*time.Millisecond {
			t.Fatalf("reset-owner waited %v, want %v", d, relay.ResetWait)
		}
	})
}
