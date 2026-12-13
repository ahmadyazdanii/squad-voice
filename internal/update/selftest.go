package update

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// SelfTestFlag is the hidden command-line flag of the new executable.
const SelfTestFlag = "--update-selftest"

const selfTestTimeout = 10 * time.Second

// SelfTestLine is what a program prints for the self-test.
func SelfTestLine(version string) string { return "squadvoice-selftest " + version + "\n" }

// RunSelfTest runs path with the self-test flag and requires exit code 0
// within 10 seconds and the expected version in the output.
func RunSelfTest(ctx context.Context, path, wantVersion string) error {
	ctx, cancel := context.WithTimeout(ctx, selfTestTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, SelfTestFlag)
	var out bytes.Buffer
	cmd.Stdout = &limitedBuffer{b: &out, max: 256}
	hideWindow(cmd)
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return errors.New("update: self-test of the new version timed out")
		}
		return fmt.Errorf("update: self-test of the new version failed: %w", err)
	}
	if strings.TrimSpace(out.String()) != strings.TrimSpace(SelfTestLine(wantVersion)) {
		return errors.New("update: new version reports a different version")
	}
	return nil
}

type limitedBuffer struct {
	b   *bytes.Buffer
	max int
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	if l.b.Len()+len(p) > l.max {
		p = p[:max(0, l.max-l.b.Len())]
	}
	l.b.Write(p)
	return len(p), nil // never fail the child: extra output is just dropped
}
