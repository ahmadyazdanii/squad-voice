package main

import (
	"runtime/debug"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	user32                 = windows.NewLazySystemDLL("user32.dll")
	procFindWindow         = user32.NewProc("FindWindowW")
	procShowWindow         = user32.NewProc("ShowWindow")
	procSetForegroundWin   = user32.NewProc("SetForegroundWindow")
	procSetDpiAwareCtx     = user32.NewProc("SetProcessDpiAwarenessContext")
	procSetProcessDPIAware = user32.NewProc("SetProcessDPIAware")
)

// singleInstance takes a named mutex. first is false when another instance
// already holds it.
func singleInstance() (release func(), first bool) {
	name, _ := windows.UTF16PtrFromString(`Local\SquadVoice.SingleInstance`)
	h, err := windows.CreateMutex(nil, false, name)
	if err != nil {
		if h != 0 {
			windows.CloseHandle(h)
		}
		return func() {}, false
	}
	return func() { windows.CloseHandle(h) }, true
}

// focusExisting brings the other instance's window to the front.
func focusExisting(title string) {
	t, _ := windows.UTF16PtrFromString(title)
	hwnd, _, _ := procFindWindow.Call(0, uintptr(unsafe.Pointer(t)))
	if hwnd == 0 {
		return
	}
	const swRestore = 9
	procShowWindow.Call(hwnd, swRestore)
	procSetForegroundWin.Call(hwnd)
}

// setDPIAware opts into per-monitor DPI so text is sharp on scaled displays.
func setDPIAware() {
	const perMonitorV2 = ^uintptr(3) // DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2 = -4
	if r, _, _ := procSetDpiAwareCtx.Call(perMonitorV2); r == 0 {
		procSetProcessDPIAware.Call()
	}
}

func msgBox(title, text string) {
	t, _ := windows.UTF16PtrFromString(title)
	m, _ := windows.UTF16PtrFromString(text)
	windows.MessageBox(0, m, t, windows.MB_OK|windows.MB_ICONERROR)
}

var procEmptyWorkingSet = windows.NewLazySystemDLL("psapi.dll").NewProc("EmptyWorkingSet")

// trimMemory collects garbage and asks Windows to page out idle memory.
func trimMemory() {
	debug.FreeOSMemory()
	h := windows.CurrentProcess()
	procEmptyWorkingSet.Call(uintptr(h))
}
