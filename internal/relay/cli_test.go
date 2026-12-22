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
	"testing/synctest"
	"time"

	"squadvoice/internal/memnet"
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

// A running relay writes its status file as soon as it starts and removes it when it
// stops, and `status` tells a running relay from one that is not. (`run` itself,
// with real sockets, is in smoke_test.go.)
func TestStatusOfARunningRelay(t *testing.T) {
	bubble(t, func(t *testing.T) {
		dir := t.TempDir()
		if c, _, errOut := cli(t, "init", "--public", "127.0.0.1", "--data", dir); c != 0 {
			t.Fatal(errOut)
		}
		var log syncBuf
		ctx, cancel := context.WithCancel(context.Background())
		stopped := make(chan error, 1)
		go func() {
			stopped <- relay.Run(ctx, relay.RunOptions{Dir: dir, Listen: "10.0.0.1:7788", Network: memnet.New(1), Version: "9.9.9-test",
				Logger: slogTo(&log), MaxMbps: 5, LogIPs: true})
		}()
		synctest.Wait()
		if _, err := os.Stat(filepath.Join(dir, relay.StatusFile)); err != nil {
			t.Fatalf("no status file right after the start: %v", err)
		}
		c, o, _ := cli(t, "status", "--data", dir)
		if c != 0 || !strings.Contains(o, "running: yes") || !strings.Contains(o, "9.9.9-test") {
			t.Fatalf("status of a running relay: %d %q", c, o)
		}
		// the status goes stale when nobody refreshes it: the product refreshes it every 2 s
		time.Sleep(3 * productStatus)
		if c, o, _ := cli(t, "status", "--data", dir); c != 0 || !strings.Contains(o, "running: yes") {
			t.Fatalf("status after a minute of running: %d %q", c, o)
		}
		cancel()
		if err := <-stopped; err != nil {
			t.Fatalf("run: %v", err)
		}
		if _, err := os.Stat(filepath.Join(dir, relay.StatusFile)); !os.IsNotExist(err) {
			t.Fatal("the status file stays after the stop")
		}
		if c, o, _ := cli(t, "status", "--data", dir); c != 0 || !strings.Contains(o, "running: no") {
			t.Fatalf("status after the stop: %d %q", c, o)
		}
		s := log.String()
		if !strings.Contains(s, "relay started") || !strings.Contains(s, "relay stopped") {
			t.Fatalf("log: %q", s)
		}
	})
}

// reset-owner through the command line closes a running relay's room.
func TestCLIResetOwnerOnARunningRelay(t *testing.T) {
	bubble(t, func(t *testing.T) {
		g := newRig(t, relaytest.Options{Watch: productWatch, StatusEvery: productStatus})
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
		until(t, productWatch+100*time.Millisecond, "owner forgotten", func() bool { return !g.r.Srv().RelayInfo().OwnerSet })
		n := relaytest.NewOwner(t)
		g.r.ClaimWith(n, code)
	})
}

func TestLogsHoldNoNamesAndNoAddressesUnlessAsked(t *testing.T) {
	bubble(t, func(t *testing.T) {
		deviceIP := netip.MustParseAddr("10.0.1.7")
		for _, logIPs := range []bool{false, true} {
			dir := t.TempDir()
			res, err := relay.Init(relay.InitOptions{Dir: dir, Public: "127.0.0.1"})
			if err != nil {
				t.Fatal(err)
			}
			var log syncBuf
			nw := memnet.New(1)
			r, err := relay.Start(relay.RunOptions{Dir: dir, Listen: "10.0.0.1:7788", Network: nw, LogIPs: logIPs, Logger: slogTo(&log),
				Watch: time.Hour, StatusEvery: time.Hour})
			if err != nil {
				t.Fatal(err)
			}
			st, _ := relay.OpenDir(dir)
			k, _ := st.LoadKey()
			a := relaywire.Address{Key: k.Public, Candidates: []netip.AddrPort{r.Addr}}
			code := res.ClaimCode
			o := relaytest.NewOwner(t)
			c, err := relayctl.Claim(context.Background(), relayctl.DialConfig{Relay: &a, Key: o.Key, Network: nw.Host(deviceIP)}, code, o.Sign, o.Room)
			if err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
			c.Close()
			synctest.Wait()
			r.Stop()
			s := log.String()
			if strings.Contains(s, code) || strings.Contains(s, "SQR1") {
				t.Fatalf("the log shows a secret: %q", s)
			}
			hasIP := strings.Contains(s, deviceIP.String()) // the owner's address
			if hasIP != logIPs {
				t.Fatalf("log-ips=%v but addresses in the log = %v:\n%s", logIPs, hasIP, s)
			}
			for _, want := range []string{"relay started", "relay claimed", "owner connected", "members", "relay stopped"} {
				if !strings.Contains(s, want) {
					t.Fatalf("log-ips=%v: no %q in the log:\n%s", logIPs, want, s)
				}
			}
		}
	})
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
