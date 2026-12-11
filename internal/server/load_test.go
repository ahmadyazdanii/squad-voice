package server

import (
	"encoding/binary"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"sort"
	"sync"
	"testing"
	"time"

	"squadvoice/internal/client"
	"squadvoice/internal/sched"
)

// TestBusyChild is the CPU hog the load test starts: it spins until killed. It
// only runs when the parent asks for it.
func TestBusyChild(t *testing.T) {
	if os.Getenv("SQUADVOICE_BUSY") != "1" {
		t.Skip("helper process of TestRelayDelayUnderCPULoad")
	}
	for x := 0; ; x++ {
		if x < 0 {
			return
		}
	}
}

func startBusy(t *testing.T, n int) (stop func()) {
	t.Helper()
	var cmds []*exec.Cmd
	for i := 0; i < n; i++ {
		c := exec.Command(os.Args[0], "-test.run=^TestBusyChild$", "-test.timeout=0")
		c.Env = append(os.Environ(), "SQUADVOICE_BUSY=1")
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		cmds = append(cmds, c)
	}
	return func() {
		for _, c := range cmds {
			_ = c.Process.Kill() // our own children only
			_, _ = c.Process.Wait()
		}
	}
}

type delayStats struct {
	n, lost       int
	p50, p99, max time.Duration
}

// relayDelay sends senders*each voice packets through a real relay over
// loopback, every one stamped with its send time, and measures send to
// receive.
func relayDelay(t *testing.T, senders, each int) delayStats {
	h := newHost(t, hostOpts{})
	var mu sync.Mutex
	var delays []time.Duration
	t0 := time.Now()
	h.cli.Close() // replaced below by a listener that timestamps
	ps := make([]*peer, senders)
	for i := range ps {
		ps[i] = newPeer(t, fmt.Sprintf("S%d", i))
		h.join(t, ps[i], false)
	}
	rx := client.New(client.Config{
		Key: kp(t), Name: "Rx", Timings: cliTimings(), Bind4: "127.0.0.1:0",
		OnVoice: func(_ uint8, _ uint16, _ byte, opus []byte) {
			d := time.Since(t0) - time.Duration(binary.BigEndian.Uint64(opus))
			mu.Lock()
			delays = append(delays, d)
			mu.Unlock()
		},
	})
	t.Cleanup(rx.Close)
	h.joinPlain(t, rx)
	var wg sync.WaitGroup
	for _, p := range ps {
		wg.Add(1)
		go func() {
			defer wg.Done()
			opus := make([]byte, 100)
			next := time.Now()
			for i := 0; i < each; i++ {
				binary.BigEndian.PutUint64(opus, uint64(time.Since(t0)))
				_ = p.SendVoice(uint16(i), 0, opus)
				next = next.Add(12 * time.Millisecond) // 83 packets/s, under the 100/s limit
				time.Sleep(time.Until(next))
			}
		}()
	}
	wg.Wait()
	time.Sleep(300 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	sort.Slice(delays, func(i, j int) bool { return delays[i] < delays[j] })
	st := delayStats{n: len(delays), lost: senders*each - len(delays)}
	if len(delays) > 0 {
		st.p50, st.p99, st.max = delays[len(delays)/2], delays[len(delays)*99/100], delays[len(delays)-1]
	}
	return st
}

// joinPlain admits a plain client.
func (h *host) joinPlain(t *testing.T, c *client.Session) {
	t.Helper()
	code := h.invite(t, invOpts())
	if err := c.ConnectInvite(code); err != nil {
		t.Fatal(err)
	}
	pend := waitPending(t, h, 1)
	if err := h.srv.Allow(pend[0].ID, false); err != nil {
		t.Fatal(err)
	}
	waitState(t, c, client.StateConnected)
}

// TestRelayDelayUnderCPULoad measures the send-to-receive delay of 12,000
// voice packets through the relay while every core is kept busy by other
// processes at normal priority, with and without the room priority boost. Run
// with SQUADVOICE_LOAD=1 (it takes a few minutes and loads the whole machine).
func TestRelayDelayUnderCPULoad(t *testing.T) {
	if os.Getenv("SQUADVOICE_LOAD") != "1" {
		t.Skip("set SQUADVOICE_LOAD=1 to run the CPU-load measurement")
	}
	const senders, each = 4, 3000
	stop := startBusy(t, runtime.NumCPU())
	defer stop()
	time.Sleep(time.Second)
	rep := func(name string, s delayStats) {
		t.Logf("%-28s delivered %d, lost %d, delay p50 %v p99 %v max %v", name, s.n, s.lost, s.p50.Round(10*time.Microsecond), s.p99.Round(10*time.Microsecond), s.max.Round(10*time.Microsecond))
	}
	for round := 1; round <= 2; round++ {
		sched.Restore()
		rep(fmt.Sprintf("normal priority (round %d)", round), relayDelay(t, senders, each))
		sched.Boost()
		rep(fmt.Sprintf("room boost (round %d)", round), relayDelay(t, senders, each))
	}
	sched.Restore()
}
