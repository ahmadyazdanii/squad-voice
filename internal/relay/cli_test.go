package relay_test

import (
	"bytes"
	"context"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"squadvoice/internal/relay"
	"squadvoice/internal/relay/relaytest"
	"squadvoice/internal/relayctl"
	"squadvoice/internal/relaywire"
)

func cli(t *testing.T, args ...string) (code int, out, errOut string) {
	t.Helper()
	var o, e bytes.Buffer
	code = relay.Main(context.Background(), args, &o, &e, "9.9.9-test")
	return code, o.String(), e.String()
}

func TestCLIInitStatusAddressVersionReset(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "data")
	if c, out, _ := cli(t, "version"); c != 0 || !strings.Contains(out, "9.9.9-test") || !strings.Contains(out, "protocol 2") {
		t.Fatalf("version: %d %q", c, out)
	}
	if c, _, _ := cli(t, "status", "--data", dir); c == 0 {
		t.Fatal("status of a missing relay succeeded")
	}
	c, out, errOut := cli(t, "init", "--public", "203.0.113.5", "--port", "9999", "--data", dir)
	if c != 0 {
		t.Fatalf("init: %d %s", c, errOut)
	}
	var addr, code string
	for _, l := range strings.Split(out, "\n") {
		l = strings.TrimSpace(l)
		if strings.HasPrefix(l, "SQR1-") {
			addr = l
		}
		if _, _, err := relaywire.ParseClaimCode(l); err == nil {
			code = l
		}
	}
	a, err := relaywire.DecodeAddress(addr)
	if err != nil || a.Candidates[0].String() != "203.0.113.5:9999" {
		t.Fatalf("address %q: %v", addr, err)
	}
	if code == "" {
		t.Fatalf("no claim code in %q", out)
	}
	if !strings.Contains(out, "9999") || !strings.Contains(out, "UDP") {
		t.Fatalf("the firewall hint is missing: %q", out)
	}
	if fi, err := os.Stat(dir); err != nil || (fi.Mode().Perm()&0o077 != 0 && !isWindows()) {
		t.Fatalf("data dir: %v %v", fi, err)
	}
	// a second init refuses
	if c, _, errOut := cli(t, "init", "--public", "203.0.113.5", "--data", dir); c == 0 || !strings.Contains(errOut, "already") {
		t.Fatalf("second init: %d %q", c, errOut)
	}
	// address prints the same address
	if c, out, _ := cli(t, "address", "--data", dir); c != 0 || strings.TrimSpace(out) != addr {
		t.Fatalf("address: %d %q", c, out)
	}
	// status: no owner, claim pending, and nothing secret
	c, out, _ = cli(t, "status", "--data", dir)
	if c != 0 || !strings.Contains(out, "owner: not set") || !strings.Contains(out, "claim code: pending") || !strings.Contains(out, "running: no") {
		t.Fatalf("status: %d %q", c, out)
	}
	if strings.Contains(out, code) || strings.Contains(out, addr) || strings.Contains(strings.ToLower(out), "private") {
		t.Fatalf("status shows a secret: %q", out)
	}
	// reset-owner gives another code, and the old one is gone
	c, out2, _ := cli(t, "reset-owner", "--data", dir)
	if c != 0 {
		t.Fatalf("reset-owner: %d", c)
	}
	if strings.Contains(out2, code) || !strings.Contains(out2, "-") {
		t.Fatalf("reset-owner output: %q", out2)
	}
	// usage errors
	for _, args := range [][]string{{}, {"nope"}, {"init"}, {"init", "--bogus"}, {"run", "--max-members", "x"}} {
		if c, _, _ := cli(t, args...); c == 0 {
			t.Fatalf("%v succeeded", args)
		}
	}
	if c, _, errOut := cli(t, "run", "--data", dir, "--listen", "bad"); c == 0 || errOut == "" {
		t.Fatalf("run with a bad listen address: %d %q", c, errOut)
	}
	if c, _, _ := cli(t, "run", "--data", dir, "--listen", "127.0.0.1:0", "--max-members", "99"); c == 0 {
		t.Fatal("max-members 99 accepted")
	}
	if c, _, _ := cli(t, "run", "--data", dir, "--listen", "127.0.0.1:0", "--max-mbps", "-1"); c == 0 {
		t.Fatal("negative bandwidth accepted")
	}
}

func isWindows() bool { return os.PathSeparator == '\\' }

// `run` through the command line: starts, writes the status file, stops on cancel.
func TestCLIRunAndStatusOfARunningRelay(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if c, _, errOut := cli(t, "init", "--public", "127.0.0.1", "--data", dir); c != 0 {
		t.Fatal(errOut)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int, 1)
	var out, errOut bytes.Buffer
	go func() {
		done <- relay.Main(ctx, []string{"run", "--data", dir, "--listen", "127.0.0.1:0", "--max-mbps", "5", "--log-ips"}, &out, &errOut, "9.9.9-test")
	}()
	relaytest.Eventually(t, 5*time.Second, "status file", func() bool {
		_, err := os.Stat(filepath.Join(dir, relay.StatusFile))
		return err == nil
	})
	c, o, _ := cli(t, "status", "--data", dir)
	if c != 0 || !strings.Contains(o, "running: yes") || !strings.Contains(o, "9.9.9-test") {
		t.Fatalf("status of a running relay: %d %q", c, o)
	}
	cancel()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("run exited with %d: %s", code, errOut.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("run did not stop")
	}
	if _, err := os.Stat(filepath.Join(dir, relay.StatusFile)); !os.IsNotExist(err) {
		t.Fatal("the status file stays after the stop")
	}
	log := errOut.String()
	if !strings.Contains(log, "relay started") || !strings.Contains(log, "relay stopped") {
		t.Fatalf("log: %q", log)
	}
}

// reset-owner through the command line closes a running relay's room.
func TestCLIResetOwnerOnARunningRelay(t *testing.T) {
	t.Parallel()
	g := newRig(t, relaytest.Options{})
	c, out, _ := cli(t, "reset-owner", "--data", g.r.Dir)
	if c != 0 {
		t.Fatal("reset-owner failed")
	}
	var code string
	for _, l := range strings.Split(out, "\n") {
		if _, _, err := relaywire.ParseClaimCode(strings.TrimSpace(l)); err == nil {
			code = strings.TrimSpace(l)
		}
	}
	relaytest.Eventually(t, 5*time.Second, "owner forgotten", func() bool { return !g.r.Srv().RelayInfo().OwnerSet })
	n := relaytest.NewOwner(t)
	g.r.ClaimWith(n, code)
}

func TestLogsHoldNoNamesAndNoAddressesUnlessAsked(t *testing.T) {
	t.Parallel()
	for _, logIPs := range []bool{false, true} {
		dir := t.TempDir()
		res, err := relay.Init(relay.InitOptions{Dir: dir, Public: "127.0.0.1"})
		if err != nil {
			t.Fatal(err)
		}
		var log syncBuf
		r, err := relay.Start(relay.RunOptions{Dir: dir, Listen: "127.0.0.1:0", Timings: relaytest.Timings(0), LogIPs: logIPs, Logger: slogTo(&log)})
		if err != nil {
			t.Fatal(err)
		}
		st, _ := relay.OpenDir(dir)
		k, _ := st.LoadKey()
		a := relaywire.Address{Key: k.Public, Candidates: []netip.AddrPort{r.Addr}}
		code := res.ClaimCode
		o := relaytest.NewOwner(t)
		c, err := relayctl.Claim(context.Background(), relayctl.DialConfig{Relay: &a, Key: o.Key, HandshakeTimeout: time.Second}, code, o.Sign, o.Room)
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(200 * time.Millisecond)
		c.Close()
		time.Sleep(200 * time.Millisecond)
		r.Stop()
		s := log.String()
		if strings.Contains(s, code) || strings.Contains(s, "SQR1") {
			t.Fatalf("the log shows a secret: %q", s)
		}
		hasIP := strings.Contains(s, "127.0.0.1")
		if hasIP != logIPs {
			t.Fatalf("log-ips=%v but addresses in the log = %v:\n%s", logIPs, hasIP, s)
		}
		for _, want := range []string{"relay started", "relay claimed", "owner connected", "members", "relay stopped"} {
			if !strings.Contains(s, want) {
				t.Fatalf("log-ips=%v: no %q in the log:\n%s", logIPs, want, s)
			}
		}
	}
}

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}
