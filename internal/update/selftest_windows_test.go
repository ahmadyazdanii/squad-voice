//go:build windows

package update

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Builds the real program the way build.ps1 does and runs the updater's checks
// on it: PE/GUI check and the --update-selftest handshake.
func TestRealBinarySelfTestAndPECheck(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the program")
	}
	out := filepath.Join(t.TempDir(), "SquadVoice.exe")
	cmd := exec.Command("go", "build", "-trimpath", "-ldflags", "-H windowsgui -s -w -X main.version=9.9.9", "-o", out, "squadvoice/cmd/squadvoice")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=windows")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, b)
	}
	if err := CheckExecutable(out); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if err := RunSelfTest(context.Background(), out, "9.9.9"); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("self-test took %v", d)
	}
	if err := RunSelfTest(context.Background(), out, "9.9.8"); err == nil || !strings.Contains(err.Error(), "different version") {
		t.Fatalf("version mismatch accepted: %v", err)
	}
	// It must not have created anything next to itself or a data folder.
	ents, _ := os.ReadDir(filepath.Dir(out))
	if len(ents) != 1 {
		t.Fatalf("self-test left files: %v", ents)
	}
	// Something that is not our program fails the check.
	bad := filepath.Join(filepath.Dir(out), "bad.exe")
	_ = os.WriteFile(bad, []byte("MZ"), 0o700)
	if RunSelfTest(context.Background(), bad, "9.9.9") == nil {
		t.Fatal("fake accepted")
	}
}
