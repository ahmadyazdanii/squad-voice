//go:build windows

package sched

import (
	"testing"

	"golang.org/x/sys/windows"
)

func TestBoostAndRestore(t *testing.T) {
	class0, ctl0, st0, err := current()
	if err != nil {
		t.Skipf("cannot query the process: %v", err)
	}
	if class0 != windows.NORMAL_PRIORITY_CLASS {
		t.Skipf("test process runs at class %#x", class0)
	}
	t.Cleanup(Restore)
	Boost()
	Boost() // idempotent
	class, ctl, st, err := current()
	if err != nil {
		t.Fatal(err)
	}
	if class != windows.ABOVE_NORMAL_PRIORITY_CLASS {
		t.Fatalf("class %#x, want ABOVE_NORMAL", class)
	}
	if ctl&powerThrottlingExecSpeed == 0 || st&powerThrottlingExecSpeed != 0 {
		t.Fatalf("power throttling control %#x state %#x: execution-speed throttling is not opted out", ctl, st)
	}
	Restore()
	Restore()
	class, ctl, st, _ = current()
	if class != class0 || ctl != ctl0 || st != st0 {
		t.Fatalf("not restored: class %#x control %#x state %#x", class, ctl, st)
	}
	if Boosted() {
		t.Fatal("still boosted")
	}
}
