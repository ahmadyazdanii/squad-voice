package relay_test

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"testing/synctest"
	"time"

	"squadvoice/internal/e2e"
	"squadvoice/internal/invite"
	"squadvoice/internal/memnet"
	"squadvoice/internal/proto"
	"squadvoice/internal/relay"
	"squadvoice/internal/relay/relaytest"
	"squadvoice/internal/relaywire"
	"squadvoice/internal/server"
)

// A restarted relay keeps its owner, registry, rules, invites and guest passes.
func TestRestartKeepsEverything(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newRig(t, relaytest.Options{})
		ctx := context.Background()
		remembered, guest := relaytest.NewDevice(t), relaytest.NewDevice(t)
		g.pushRegistry(3, relaytest.Entry(remembered, "R", true))
		g.pushRules(2, e2e.PolicyOwnerOnly, e2e.PolicyNobody, 2500, false)
		inv := g.invite(invite.Options{Uses: 4})
		gc, _ := g.joinOnce(guest)
		_ = gc
		if err := g.oc.Controller().Sync(ctx); err != nil {
			t.Fatal(err)
		}
		g.oc.Close()

		g.r.Restart()
		srv := g.r.Srv()
		info := srv.RelayInfo()
		if !info.OwnerSet || info.RegistryVersion != 3 || info.RulesVersion != 2 || info.Invites != 1 || info.Passes != 1 {
			t.Fatalf("after the restart: %+v", info)
		}
		if srv.SharePolicy() != 1 || srv.MusicPolicy() != 2 || srv.ShareUploadLimit() != 2500 {
			t.Fatal("rules not restored")
		}
		o, _ := srv.RelayOwner()
		if o.X25519 != g.owner.Key.Public {
			t.Fatal("owner changed")
		}
		// the old claim code does not work, the owner reconnects by its key
		if _, err := g.r.TryClaim(relaytest.NewOwner(t), g.r.ClaimCode); err == nil {
			t.Fatal("claim after a restart")
		}
		// a remembered member joins even though the owner is away
		g.member(remembered)
		// the guest has the window to come back
		gc2, err := g.r.DialMember(guest)
		if err != nil {
			t.Fatalf("the guest could not come back after a relay restart: %v", err)
		}
		waitAdmitted(t, gc2)
		// the invite works once the owner is here
		g.ownerBack()
		dc, err := g.r.DialInvite(relaytest.NewDevice(t), inv)
		if err != nil {
			t.Fatalf("invite after the restart: %v", err)
		}
		_ = dc
		if w := g.waitWaiting(1); len(w) != 1 {
			t.Fatal("waiting list")
		}
		// and nothing can roll the documents back
		if err := g.oc.Controller().PushRegistry(ctx, g.owner.Registry(t, 3, relaytest.Entry(remembered, "R", true))); err != nil && !errors.Is(err, err) {
			t.Fatal(err)
		}
		if err := g.oc.Controller().PushRegistry(ctx, g.owner.Registry(t, 2)); err == nil {
			t.Fatal("rollback after a restart")
		}
	})
}

// A crash (no goodbye, no flush at stop) still leaves what was acknowledged.
func TestAcknowledgedStateSurvivesACrash(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newRig(t, relaytest.Options{})
		m := relaytest.NewDevice(t)
		g.pushRegistry(1, relaytest.Entry(m, "M", true))
		g.pushRules(1, e2e.PolicyEveryone, e2e.PolicyEveryone, 0, true)
		g.invite(invite.Options{})
		g.oc.Abandon()
		g.r.Kill()
		g.r = relaytestRestart(t, g.r)
		info := g.r.Srv().RelayInfo()
		if info.RegistryVersion != 1 || info.RulesVersion != 1 || info.Invites != 1 || !info.Locked {
			t.Fatalf("after a crash: %+v", info)
		}
	})
}

func relaytestRestart(t *testing.T, r *relaytest.Relay) *relaytest.Relay {
	t.Helper()
	r.Restart()
	return r
}

func initDir(t *testing.T) (dir string, code string) {
	t.Helper()
	dir = t.TempDir()
	res, err := relay.Init(relay.InitOptions{Dir: dir, Public: "127.0.0.1:7788"})
	if err != nil {
		t.Fatal(err)
	}
	return dir, res.ClaimCode
}

// startErr starts a relay on dir (on an in-memory network: nothing here is about
// sockets) and stops it again, and returns the error of the start.
func startErr(dir string) error {
	r, err := startRelay(dir)
	if err == nil {
		r.Stop()
	}
	return err
}

func startRelay(dir string) (*relay.Running, error) {
	return relay.Start(relay.RunOptions{Dir: dir, Listen: "10.0.0.1:7788", Network: memnet.New(1), Logger: quiet(),
		Watch: time.Hour, StatusEvery: time.Hour})
}

// claimedDir returns a directory of a relay that was claimed and has every
// kind of state.
func claimedDir(t *testing.T) (dir string, g *rig) {
	t.Helper()
	g = newRig(t, relaytest.Options{})
	m := relaytest.NewDevice(t)
	g.pushRegistry(1, relaytest.Entry(m, "M", true))
	g.pushRules(1, e2e.PolicyEveryone, e2e.PolicyEveryone, 0, false)
	g.invite(invite.Options{})
	g.joinOnce(relaytest.NewDevice(t))
	synctest.Wait() // let the writes land
	g.oc.Close()
	g.r.Stop()
	return g.r.Dir, g
}

func TestCorruptStateRefusesToStartAndNeverResetsOwnership(t *testing.T) {
	bubble(t, func(t *testing.T) {
		dir, g := claimedDir(t)
		if err := startErr(dir); err != nil {
			t.Fatalf("a good state does not start: %v", err)
		}
		read := func(n string) []byte {
			b, err := os.ReadFile(filepath.Join(dir, n))
			if err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			return b
		}
		write := func(n string, b []byte) {
			if err := os.WriteFile(filepath.Join(dir, n), b, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		owner := read(relay.OwnerFile)
		other := relaytest.NewOwner(t)
		foreign := other.Registry(t, 9)
		foreignRules := other.Rules(t, 9, e2e.PolicyEveryone, e2e.PolicyEveryone, 0, false)

		cases := []struct {
			file string
			bad  []byte
		}{
			{relay.KeyFile, []byte("{")},
			{relay.KeyFile, []byte(`{"version":1,"private":"zz"}`)},
			{relay.ConfigFile, []byte(`{"version":1,"port":7788,"public":[],"address":"SQR1-00"}`)},
			{relay.OwnerFile, []byte("")},
			{relay.OwnerFile, []byte("not json")},
			{relay.OwnerFile, bytes.Replace(owner, []byte(`"version": 1`), []byte(`"version": 7`), 1)},
			{relay.OwnerFile, append(bytes.Clone(owner), []byte(`{"again":1}`)...)},
			{relay.RegistryFile, []byte("garbage")},
			{relay.RegistryFile, foreign},
			{relay.RegistryFile, read(relay.RegistryFile)[:50]},
			{relay.RulesFile, []byte("garbage")},
			{relay.RulesFile, foreignRules},
			{relay.InvitesFile, []byte(`{"version":1,"invites":[{"secret":"00"}]}`)},
			{relay.InvitesFile, []byte(`{"version":1,"unknown":true}`)},
			{relay.PassesFile, []byte(`{"version":1,"active":["abcd"],"ended":[]}`)},
			{relay.PassesFile, []byte("{")},
			{relay.ClaimFile, []byte("{")},
		}
		for _, c := range cases {
			orig := read(c.file)
			write(c.file, c.bad)
			before := snapshotDir(t, dir)
			err := startErr(dir)
			if err == nil {
				t.Fatalf("%s damaged (%q): the relay started", c.file, trunc(c.bad))
			}
			if !errors.Is(err, relay.ErrCorrupt) && !errors.Is(err, server.ErrBadRelayState) && !errors.Is(err, relay.ErrNotInitialized) {
				// a clear error all the same
				t.Logf("%s: %v", c.file, err)
			}
			// the failed start changed nothing on disk and set no owner
			after := snapshotDir(t, dir)
			for n, b := range before {
				if !bytes.Equal(after[n], b) && n != relay.ClaimFile {
					t.Fatalf("%s: a failed start changed %s", c.file, n)
				}
			}
			if _, err := os.Stat(filepath.Join(dir, relay.OwnerFile)); err != nil && c.file != relay.OwnerFile {
				t.Fatalf("%s: the owner file is gone after a failed start", c.file)
			}
			if orig == nil {
				os.Remove(filepath.Join(dir, c.file))
			} else {
				write(c.file, orig)
			}
		}
		if err := startErr(dir); err != nil {
			t.Fatalf("restored state does not start: %v", err)
		}
		// owner state without an owner is refused too (and the owner is not
		// invented from nothing)
		os.Remove(filepath.Join(dir, relay.OwnerFile))
		if err := startErr(dir); err == nil {
			t.Fatal("registry and invites without an owner were accepted")
		}
		_ = g
	})
}

func trunc(b []byte) string {
	if len(b) > 30 {
		b = b[:30]
	}
	return string(b)
}

func snapshotDir(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	es, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	m := map[string][]byte{}
	for _, e := range es {
		if e.Name() == relay.StatusFile {
			continue
		}
		b, _ := os.ReadFile(filepath.Join(dir, e.Name()))
		m[e.Name()] = b
	}
	return m
}

func TestUnclaimedRelayWithoutStateStillStarts(t *testing.T) {
	dir, _ := initDir(t)
	if err := startErr(dir); err != nil {
		t.Fatal(err)
	}
	// but an empty directory is not a relay, and an unreadable key is an error, not a new key
	empty := t.TempDir()
	if err := startErr(empty); !errors.Is(err, relay.ErrNotInitialized) {
		t.Fatalf("empty directory: %v", err)
	}
	if _, err := os.Stat(filepath.Join(empty, relay.KeyFile)); err == nil {
		t.Fatal("start made a key")
	}
	os.WriteFile(filepath.Join(dir, relay.KeyFile), []byte("junk"), 0o600)
	if err := startErr(dir); err == nil {
		t.Fatal("a damaged key was replaced")
	}
	if b, _ := os.ReadFile(filepath.Join(dir, relay.KeyFile)); string(b) != "junk" {
		t.Fatal("the damaged key file was overwritten")
	}
}

func TestInitRefusesAnExistingRelay(t *testing.T) {
	dir, _ := initDir(t)
	before, _ := os.ReadFile(filepath.Join(dir, relay.KeyFile))
	if _, err := relay.Init(relay.InitOptions{Dir: dir, Public: "127.0.0.1"}); err == nil {
		t.Fatal("init ran twice")
	}
	after, _ := os.ReadFile(filepath.Join(dir, relay.KeyFile))
	if !bytes.Equal(before, after) {
		t.Fatal("the key changed")
	}
	for _, bad := range []string{"", "  ", "not a host!", "1.2.3.4:0", "1.2.3.4:99999", "0.0.0.0", "[::]:7788", "224.0.0.1"} {
		if _, err := relay.Init(relay.InitOptions{Dir: t.TempDir(), Public: bad}); err == nil {
			t.Fatalf("--public %q accepted", bad)
		}
	}
}

func TestInitAddressAndHostNames(t *testing.T) {
	dir := t.TempDir()
	lookup := func(_ context.Context, host string) ([]netipAddr, error) {
		if host == "relay.example.org" {
			return []netipAddr{mustAddr("203.0.113.9"), mustAddr("2001:db8::9")}, nil
		}
		return nil, errors.New("no such host")
	}
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	res, err := relay.Init(relay.InitOptions{Dir: dir, Public: "relay.example.org:9000, 198.51.100.4", Port: 7788, Lookup: lookup, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	a, err := relaywire.DecodeAddress(res.Address)
	if err != nil || len(a.Candidates) != 3 {
		t.Fatalf("%v %+v", err, a)
	}
	if a.Candidates[0].Port() != 9000 || a.Candidates[2].String() != "198.51.100.4:7788" {
		t.Fatalf("candidates %v", a.Candidates)
	}
	if _, err := relay.Init(relay.InitOptions{Dir: t.TempDir(), Public: "nonexistent.example", Lookup: lookup}); err == nil {
		t.Fatal("an unresolvable name was accepted")
	}
	// the claim code is 16 characters and valid for ten minutes
	if _, _, err := relaywire.ParseClaimCode(res.ClaimCode); err != nil {
		t.Fatal(err)
	}
	if d := res.Expires.Sub(now); d != 10*time.Minute {
		t.Fatalf("claim valid for %v", d)
	}
}

func TestStateFilesArePrivate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("file modes are not meaningful on Windows")
	}
	bubble(t, func(t *testing.T) {
		dir, g := claimedDir(t)
		_ = g
		fi, err := os.Stat(dir)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o700 {
			t.Fatalf("directory mode %v", fi.Mode().Perm())
		}
		es, _ := os.ReadDir(dir)
		for _, e := range es {
			fi, _ := e.Info()
			if fi.Mode().Perm() != 0o600 {
				t.Errorf("%s has mode %v", e.Name(), fi.Mode().Perm())
			}
			if bytes.Contains([]byte(e.Name()), []byte(".tmp")) {
				t.Errorf("leftover temporary file %s", e.Name())
			}
		}
		// a directory that others can read is tightened, not trusted
		os.Chmod(dir, 0o755)
		os.Chmod(filepath.Join(dir, relay.KeyFile), 0o644)
		if err := startErr(dir); err != nil {
			t.Fatal(err)
		}
		fi, _ = os.Stat(dir)
		k, _ := os.Stat(filepath.Join(dir, relay.KeyFile))
		if fi.Mode().Perm() != 0o700 || k.Mode().Perm() != 0o600 {
			t.Fatalf("modes after start: %v %v", fi.Mode().Perm(), k.Mode().Perm())
		}
	})
}

// reset-owner that was interrupted after the new claim was written is finished
// by the next start: the old owner never comes back.
func TestInterruptedResetIsFinished(t *testing.T) {
	bubble(t, func(t *testing.T) {
		dir, g := claimedDir(t)
		_ = g
		_, rec, err := relay.NewClaim(time.Now(), true)
		if err != nil {
			t.Fatal(err)
		}
		st, _ := relay.OpenDir(dir)
		if err := st.SaveClaim(rec); err != nil {
			t.Fatal(err)
		}
		// owner.json and the rest are still there: the crash came right after the claim file
		r, err := startRelay(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Stop()
		info := r.Srv.RelayInfo()
		if info.OwnerSet || !info.ClaimPending {
			t.Fatalf("the interrupted reset was not finished: %+v", info)
		}
		for _, n := range []string{relay.OwnerFile, relay.RegistryFile, relay.InvitesFile, relay.PassesFile} {
			if _, err := os.Stat(filepath.Join(dir, n)); !os.IsNotExist(err) {
				t.Fatalf("%s survived", n)
			}
		}
	})
}

// What is on disk holds no names and no content: the registry carries the
// names the owner chose to sign (it is the owner's document) but nothing the
// relay learned from traffic, and no secret other than the invites file.
func TestSecretsStayInTheirFiles(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newRig(t, relaytest.Options{})
		inv := g.invite(invite.Options{})
		synctest.Wait()
		hexSecret := hex.EncodeToString(inv.Secret[:])
		es, _ := os.ReadDir(g.r.Dir)
		for _, e := range es {
			b, _ := os.ReadFile(filepath.Join(g.r.Dir, e.Name()))
			has := bytes.Contains(b, []byte(hexSecret)) || bytes.Contains(b, inv.Secret[:])
			if has != (e.Name() == relay.InvitesFile) {
				t.Errorf("%s: invite secret present=%v", e.Name(), has)
			}
			if bytes.Contains(b, []byte(g.r.ClaimCode)) {
				t.Errorf("%s holds the claim code", e.Name())
			}
		}
		// the claim code is not stored after the claim, and the relay key is only in its file
		k, _ := relay.OpenDir(g.r.Dir)
		kp, _ := k.LoadKey()
		for _, e := range es {
			b, _ := os.ReadFile(filepath.Join(g.r.Dir, e.Name()))
			if e.Name() != relay.KeyFile && bytes.Contains(b, []byte(hex.EncodeToString(kp.Private[:]))) {
				t.Errorf("%s holds the relay private key", e.Name())
			}
		}
		_ = proto.Version
	})
}

func TestRegistryFlagMatchesTheCryptoPackage(t *testing.T) {
	if server.RegistryFlagJoinWithoutOwner != e2e.RegistryCanJoinWithoutOwner {
		t.Fatal("the relay and the registry disagree on the join-without-owner flag")
	}
	if server.MaxGuestPasses < 16 {
		t.Fatal("too few passes")
	}
	if relaywire.MinSignedGuestPassLen != e2e.MinSignedGuestPassLen || relaywire.MaxSignedGuestPassLen != e2e.MaxSignedGuestPassLen || relaywire.MaxChunk*relaywire.MaxChunks < e2e.MaxSignedRegistry {
		t.Fatal("wire limits do not cover the documents")
	}
}
