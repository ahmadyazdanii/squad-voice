//go:build windows

package appaudio

import (
	"os"
	"sync"
	"testing"
	"time"
)

// Diagnostics against the real audio system; they play nothing and touch no
// window. Run with SQUADVOICE_DIAG=1 go test ./internal/appaudio -run Diag -v

func diag(t *testing.T) {
	t.Helper()
	if os.Getenv("SQUADVOICE_DIAG") != "1" {
		t.Skip("set SQUADVOICE_DIAG=1 to run the real-device diagnostics")
	}
	if !Supported() {
		t.Skip("process loopback capture needs Windows 10 2004 or newer")
	}
}

func TestDiagListSessions(t *testing.T) {
	diag(t)
	list, err := ListSessions()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d audio sessions:", len(list))
	for _, s := range list {
		t.Logf("  pid %-6d active=%-5v system=%-5v exe=%-24q name=%q", s.PID, s.Active, s.System, s.Exe, s.DisplayName)
	}
}

// captureFor runs a capture for d and reports what arrived.
func captureFor(t *testing.T, cfg Config, d time.Duration) Stats {
	t.Helper()
	var mu sync.Mutex
	var first, last time.Time
	var frames int
	var badLen int
	cfg.OnFrame = func(f Frame) {
		mu.Lock()
		defer mu.Unlock()
		if len(f.Samples) != FrameValues {
			badLen++
		}
		if first.IsZero() {
			first = f.At
		}
		last = f.At
		frames++
	}
	states := make(chan string, 16)
	cfg.OnState = func(s State, err error) { states <- s.String() }
	c, err := Start(cfg)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	time.Sleep(d)
	c.Stop()
	st := c.Stats()
	mu.Lock()
	span := last.Sub(first)
	mu.Unlock()
	t.Logf("mode=%v pid=%d: %d frames in %v (%d flagged silent), %d packets, peak %.4f, restarts %d, frame clock spans %v, bad frame sizes %d, states %d",
		cfg.Mode, cfg.PID, st.Frames, d, st.SilentFrames, st.Packets, st.Peak, st.Restarts, span.Round(time.Millisecond), badLen, len(states))
	if badLen != 0 {
		t.Errorf("%d frames with the wrong length", badLen)
	}
	// 20 ms frames: 3 s must give about 150 whatever is playing.
	if want := int(d / FrameDuration); st.Frames < uint64(want*8/10) || st.Frames > uint64(want*12/10) {
		t.Errorf("%d frames in %v, want about %d", st.Frames, d, want)
	}
	select {
	case <-c.Done():
	default:
		t.Error("Done is not closed after Stop")
	}
	if c.Err() != nil {
		t.Errorf("Err after Stop: %v", c.Err())
	}
	return st
}

func TestDiagExcludeOwnProcess(t *testing.T) {
	diag(t)
	captureFor(t, Config{PID: uint32(os.Getpid()), Mode: ExcludeProcessTree}, 3*time.Second)
}

func TestDiagIncludeActiveSession(t *testing.T) {
	diag(t)
	list, err := ListSessions()
	if err != nil {
		t.Fatal(err)
	}
	act := Producing(list)
	if len(act) == 0 {
		t.Skip("no application is producing sound right now")
	}
	s := act[0]
	t.Logf("capturing pid %d (%s)", s.PID, s.Exe)
	captureFor(t, Config{PID: s.PID, Mode: IncludeProcessTree}, 3*time.Second)
}

// Capturing an idle process we own still works and yields silent frames at the
// right cadence: a process of ours (this test) never plays anything.
func TestDiagIncludeOwnProcessIsSilent(t *testing.T) {
	diag(t)
	st := captureFor(t, Config{PID: uint32(os.Getpid()), Mode: IncludeProcessTree}, 2*time.Second)
	if st.Peak != 0 {
		t.Errorf("our own silent process produced peak %.4f", st.Peak)
	}
}

// Start and Stop in a loop: no leak, no deadlock.
func TestDiagStartStopLoop(t *testing.T) {
	diag(t)
	for i := 0; i < 10; i++ {
		c, err := Start(Config{PID: uint32(os.Getpid()), Mode: ExcludeProcessTree, OnFrame: func(Frame) {}})
		if err != nil {
			t.Fatalf("round %d: %v", i, err)
		}
		time.Sleep(50 * time.Millisecond)
		c.Stop()
		c.Stop()
	}
}

// The capture of a process that exits ends with ErrTargetExited.
func TestDiagTargetExit(t *testing.T) {
	diag(t)
	pid, kill := spawnSleeper(t)
	ended := make(chan error, 1)
	c, err := Start(Config{PID: pid, Mode: IncludeProcessTree, OnFrame: func(Frame) {},
		OnState: func(s State, err error) {
			if s == StateEnded {
				ended <- err
			}
		}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Stop()
	time.Sleep(300 * time.Millisecond)
	kill()
	select {
	case err := <-ended:
		if err != ErrTargetExited {
			t.Fatalf("ended with %v", err)
		}
		t.Logf("capture ended with %v after the process exited", err)
	case <-time.After(5 * time.Second):
		t.Fatal("capture did not end after the process exited")
	}
	select {
	case <-c.Done():
	case <-time.After(time.Second):
		t.Fatal("Done not closed")
	}
	if c.Err() != ErrTargetExited {
		t.Fatalf("Err: %v", c.Err())
	}
}
