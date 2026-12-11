package ui

import (
	"unsafe"

	"gioui.org/app"
	"gioui.org/io/event"
	"golang.org/x/sys/windows"
)

var (
	user32                  = windows.NewLazySystemDLL("user32.dll")
	procIsIconic            = user32.NewProc("IsIconic")
	procGetForeground       = user32.NewProc("GetForegroundWindow")
	procGetWindowRect       = user32.NewProc("GetWindowRect")
	procSetWindowPos        = user32.NewProc("SetWindowPos")
	procMonitorFrom         = user32.NewProc("MonitorFromRect")
	procShowWindow          = user32.NewProc("ShowWindow")
	procSetForegroundWindow = user32.NewProc("SetForegroundWindow")
)

// winRect is a window rectangle in screen pixels.
type winRect struct{ L, T, R, B int32 }

// viewHandle extracts the native window handle from a view event.
func viewHandle(e event.Event) (uintptr, bool) {
	if v, ok := e.(app.Win32ViewEvent); ok {
		return v.HWND, v.Valid()
	}
	return 0, false
}

// iconic reports whether the window is minimized. Gio reports minimized
// windows as ordinary windowed ones, so ask Windows directly.
func iconic(hwnd uintptr) bool {
	r, _, _ := procIsIconic.Call(hwnd)
	return r != 0
}

// foreground reports whether hwnd is the foreground window.
func foreground(hwnd uintptr) bool {
	r, _, _ := procGetForeground.Call()
	return r == hwnd
}

// rememberRect stores the window's current rectangle for the next window.
func (a *App) rememberRect() {
	h := uintptr(a.hwnd.Load())
	if h == 0 || iconic(h) {
		return
	}
	var r winRect
	if ok, _, _ := procGetWindowRect.Call(h, uintptr(unsafe.Pointer(&r))); ok != 0 && r.R-r.L >= 200 && r.B-r.T >= 200 {
		a.lastRect = r
	}
}

// restoreRect puts a new window where the previous one was, if that place is
// still on a monitor.
func (a *App) restoreRect() {
	r := a.lastRect
	h := uintptr(a.hwnd.Load())
	if h == 0 || r == (winRect{}) {
		return
	}
	if m, _, _ := procMonitorFrom.Call(uintptr(unsafe.Pointer(&r)), 0); m == 0 {
		return // monitor gone: keep the default placement
	}
	const swpNoZOrder, swpNoActivate = 0x4, 0x10
	procSetWindowPos.Call(h, 0, uintptr(r.L), uintptr(r.T), uintptr(r.R-r.L), uintptr(r.B-r.T), swpNoZOrder|swpNoActivate)
}

// Raise restores and focuses the window if it exists.
func (a *App) Raise() {
	h := uintptr(a.hwnd.Load())
	if h == 0 {
		return
	}
	const swRestore = 9
	procShowWindow.Call(h, swRestore)
	procSetForegroundWindow.Call(h)
}
