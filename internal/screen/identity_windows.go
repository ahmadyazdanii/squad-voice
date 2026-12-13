//go:build windows

package screen

import (
	"golang.org/x/sys/windows"
)

// ProcessIdentity returns what tells a running process apart from any other
// process that may get the same id later: the full path of its program file
// and its creation time (100 ns ticks since 1601, from GetProcessTimes).
func ProcessIdentity(pid uint32) (image string, created uint64, err error) {
	if pid == 0 {
		return "", 0, windows.ERROR_INVALID_PARAMETER
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return "", 0, err
	}
	defer windows.CloseHandle(h)
	var c, e, k, u windows.Filetime
	if err := windows.GetProcessTimes(h, &c, &e, &k, &u); err != nil {
		return "", 0, err
	}
	// A process that has exited keeps its handle valid only for us; the exit
	// time says it is gone.
	if e.HighDateTime != 0 || e.LowDateTime != 0 {
		return "", 0, windows.ERROR_NOT_FOUND
	}
	image = imagePathOf(h)
	if image == "" {
		return "", 0, windows.ERROR_NOT_FOUND
	}
	return image, uint64(c.HighDateTime)<<32 | uint64(c.LowDateTime), nil
}

// WindowAlive reports whether hwnd is a window that still exists.
func WindowAlive(hwnd uintptr) bool {
	r, _, _ := procIsWindow.Call(hwnd)
	return r != 0
}
