//go:build windows

package screen

import (
	"os"
	"runtime"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

// TestCaptureAffinityDiag sets the capture affinity of a hidden window of our
// own to excluded and back to none, and reads it back from Windows. Run with
//
//	SQUADVOICE_DIAG=1 go test ./internal/screen -run TestCaptureAffinityDiag -v -count=1
func TestCaptureAffinityDiag(t *testing.T) {
	if os.Getenv("SQUADVOICE_DIAG") != "1" {
		t.Skip("set SQUADVOICE_DIAG=1 to run the display affinity diagnostic")
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	class, _ := windows.UTF16PtrFromString("STATIC")
	create := user32.NewProc("CreateWindowExW")
	destroy := user32.NewProc("DestroyWindow")
	get := user32.NewProc("GetWindowDisplayAffinity")
	// A top-level window that is never shown, far off screen.
	off := int32(-32000)
	hwnd, _, err := create.Call(0, uintptr(unsafe.Pointer(class)), 0, 0, uintptr(off), uintptr(off), 10, 10, 0, 0, 0, 0)
	if hwnd == 0 {
		t.Fatalf("cannot create a test window: %v", err)
	}
	defer destroy.Call(hwnd)

	read := func() uint32 {
		var a uint32
		if r, _, err := get.Call(hwnd, uintptr(unsafe.Pointer(&a))); r == 0 {
			t.Fatalf("GetWindowDisplayAffinity: %v", err)
		}
		return a
	}
	if a := read(); a != wdaNone {
		t.Fatalf("new window affinity = %#x, want WDA_NONE", a)
	}
	if err := SetCaptureExcluded(hwnd, true); err != nil {
		t.Skipf("display affinity not supported here: %v", err)
	}
	if a := read(); a != wdaExcludeFromCapture {
		t.Fatalf("after exclude: affinity = %#x, want %#x", a, wdaExcludeFromCapture)
	}
	if err := IncludeInCapture(hwnd); err != nil {
		t.Fatal(err)
	}
	if a := read(); a != wdaNone {
		t.Fatalf("after include: affinity = %#x, want WDA_NONE", a)
	}
	if err := ExcludeFromCapture(hwnd); err != nil || read() != wdaExcludeFromCapture {
		t.Fatalf("ExcludeFromCapture: err %v, affinity %#x", err, read())
	}
	if err := SetCaptureExcluded(hwnd, false); err != nil || read() != wdaNone {
		t.Fatalf("SetCaptureExcluded(false): err %v, affinity %#x", err, read())
	}
	t.Logf("affinity round trip ok on %#x", hwnd)
}
