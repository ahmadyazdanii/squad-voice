//go:build smoke

// Real-socket smoke tests of the relay (docs/13-testing.md, tier 3). They run the
// relay and its clients on the operating system's loopback with the product's
// timings, wait with generous wall-clock timeouts, and never run in parallel.
// Their only job is to prove the layer the in-memory network replaces: real
// sockets, real buffers, real reads. Everything about the relay's behaviour is
// tested on virtual time in the other files.
//
// Run them with: GOFLAGS=-tags=smoke bin/gotest.sh a internal/relay -run Smoke

package relay_test

import (
	"bytes"
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"squadvoice/internal/proto"
	"squadvoice/internal/relay"
	"squadvoice/internal/relay/relaytest"
)

const smokeWait = 30 * time.Second

// A claim, a member that joins and one frame that goes through, over real
// loopback sockets.
func TestSmokeRelayClaimJoinAndOneFrame(t *testing.T) {
	r := relaytest.New(t, relaytest.Options{Product: true})
	owner := relaytest.NewOwner(t)
	oc := r.Claim(owner)
	member := relaytest.NewDevice(t)
	reg := owner.Registry(t, 1, relaytest.Entry(member, "M", true))
	if err := oc.Controller().PushRegistry(context.Background(), reg); err != nil {
		t.Fatal(err)
	}
	mc, err := r.DialMember(member)
	if err != nil {
		t.Fatal(err)
	}
	relaytest.Eventually(t, smokeWait, "member admitted", func() bool { a, _ := mc.Admitted(); return a })

	var got atomic.Int32
	oc.SetRaw(func(pl []byte) {
		if len(pl) > 0 && pl[0] == proto.MsgPairS2C {
			got.Add(1)
		}
	})
	frame := proto.AppendPairC2S(nil, oc.UserID(), bytes.Repeat([]byte{7}, 100))
	relaytest.Eventually(t, smokeWait, "the frame arrives", func() bool {
		_ = mc.SendPayload(frame)
		return got.Load() > 0
	})
	if info := r.Srv().RelayInfo(); info.Members != 2 || !info.OwnerHere {
		t.Fatalf("relay info: %+v", info)
	}
}

// Datagrams bigger than the session's read buffer, from a stranger, over real
// sockets: on Windows such a datagram used to fail the read and end the session.
func TestSmokeOversizedDatagramsDoNotEndASession(t *testing.T) {
	r := relaytest.New(t, relaytest.Options{Product: true})
	owner := relaytest.NewOwner(t)
	oc := r.Claim(owner)
	s, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	to := oc.TestLocalAddr()
	for _, size := range []int{1501, 9000} {
		b := make([]byte, size)
		b[0] = 0x10
		for i := 0; i < 500; i++ {
			if _, err := s.WriteToUDPAddrPort(b, to); err != nil {
				t.Fatal(err)
			}
			if i%10 == 9 {
				time.Sleep(time.Millisecond)
			}
		}
		select {
		case <-oc.Done():
			t.Fatalf("size %d: the owner's session ended: %v", size, oc.Err())
		default:
		}
		// the relay still answers the owner: a control message is acknowledged
		if err := oc.Controller().PushRules(context.Background(), owner.Rules(t, uint32(size), 0, 0, 0, false)); err != nil {
			t.Fatalf("size %d: %v", size, err)
		}
	}
}

// `run` through the command line, on a real socket: it starts, writes the status
// file, `status` sees it, and it stops on cancel.
func TestSmokeCLIRunAndStatus(t *testing.T) {
	dir := t.TempDir()
	if c, _, errOut := cli(t, "init", "--public", "127.0.0.1", "--data", dir); c != 0 {
		t.Fatal(errOut)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	finished := make(chan int, 1)
	var out, errOut syncBuf
	go func() {
		finished <- relay.Main(ctx, []string{"run", "--data", dir, "--listen", "127.0.0.1:0", "--max-mbps", "5", "--log-ips"}, &out, &errOut, "9.9.9-test")
	}()
	relaytest.Eventually(t, smokeWait, "status file", func() bool {
		_, err := os.Stat(filepath.Join(dir, relay.StatusFile))
		return err == nil
	})
	if c, o, _ := cli(t, "status", "--data", dir); c != 0 || !strings.Contains(o, "running: yes") || !strings.Contains(o, "9.9.9-test") {
		t.Fatalf("status of a running relay: %d %q", c, o)
	}
	cancel()
	select {
	case code := <-finished:
		if code != 0 {
			t.Fatalf("run exited with %d: %s", code, errOut.String())
		}
	case <-time.After(smokeWait):
		t.Fatal("run did not stop")
	}
	if _, err := os.Stat(filepath.Join(dir, relay.StatusFile)); !os.IsNotExist(err) {
		t.Fatal("the status file stays after the stop")
	}
	if log := errOut.String(); !strings.Contains(log, "relay started") || !strings.Contains(log, "relay stopped") {
		t.Fatalf("log: %q", log)
	}
}
