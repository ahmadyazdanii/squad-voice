//go:build windows

package appaudio

import (
	"os/exec"
	"testing"
)

// spawnSleeper starts a harmless process that waits (ping to an address that
// does not answer, for a while) and returns its PID and a function that ends it.
func spawnSleeper(t *testing.T) (uint32, func()) {
	t.Helper()
	cmd := exec.Command("ping", "-n", "30", "127.0.0.1")
	if err := cmd.Start(); err != nil {
		t.Skipf("cannot start a helper process: %v", err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	return uint32(cmd.Process.Pid), func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }
}
