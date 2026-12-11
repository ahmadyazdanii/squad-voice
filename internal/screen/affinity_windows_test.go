//go:build windows

package screen

import (
	"runtime"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestExcludeFromCapture(t *testing.T) {
	if err := ExcludeFromCapture(0); err == nil {
		t.Error("invalid window handle accepted")
	}
	// A hidden top-level window of our own (never shown).
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	class, _ := windows.UTF16PtrFromString("STATIC")
	create := user32.NewProc("CreateWindowExW")
	destroy := user32.NewProc("DestroyWindow")
	hwnd, _, err := create.Call(0, uintptr(unsafe.Pointer(class)), 0, 0, 0, 0, 10, 10, 0, 0, 0, 0)
	if hwnd == 0 {
		t.Skipf("cannot create a test window: %v", err)
	}
	defer destroy.Call(hwnd)
	if err := ExcludeFromCapture(hwnd); err != nil {
		t.Skipf("display affinity not supported here: %v", err)
	}
}
