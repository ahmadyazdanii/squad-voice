//go:build windows

package music

import (
	"os"
	"sync/atomic"
	"testing"
	"time"

	"squadvoice/internal/appaudio"
)

// Diagnostic against the real audio system: it lists the sessions that make
// sound and captures one of them for two seconds through the default music
// capture. It plays nothing, touches no window and writes no file. Run with
// SQUADVOICE_DIAG=1 go test ./internal/music -run Diag -v

func TestDiagCaptureOfAnActiveSession(t *testing.T) {
	if os.Getenv("SQUADVOICE_DIAG") != "1" {
		t.Skip("set SQUADVOICE_DIAG=1 to run the real-system diagnostics")
	}
	if !CaptureSupported() {
		t.Skip("process loopback capture needs Windows 10 2004 or newer")
	}
	list, err := appaudio.ListSessions()
	if err != nil {
		t.Fatal(err)
	}
	var prod []appaudio.Session
	for _, s := range appaudio.Producing(list) {
		if s.PID != uint32(os.Getpid()) { // SquadVoice never lists itself
			prod = append(prod, s)
		}
	}
	t.Logf("%d sessions, %d producing sound now:", len(list), len(prod))
	for _, s := range prod {
		t.Logf("  pid %-6d exe=%-22q name=%q", s.PID, s.Exe, s.DisplayName)
	}
	if len(prod) == 0 {
		t.Log("no application is producing sound: nothing to capture")
		return
	}
	var frames, silent, bad atomic.Int32
	c, err := DefaultCapture(prod[0].PID, func(f Frame) {
		frames.Add(1)
		if f.Silent {
			silent.Add(1)
		}
		if len(f.Samples) != 1920 {
			bad.Add(1)
		}
	}, nil)
	if err != nil {
		t.Fatalf("capture of %s: %v", prod[0].Exe, err)
	}
	time.Sleep(2 * time.Second)
	c.Stop()
	t.Logf("captured %s: %d frames in 2 s (%d silent), bad sizes %d", prod[0].Exe, frames.Load(), silent.Load(), bad.Load())
	if frames.Load() < 80 || bad.Load() != 0 {
		t.Fatalf("frames %d, bad %d", frames.Load(), bad.Load())
	}
}
