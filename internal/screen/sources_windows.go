//go:build windows

package screen

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	user32                    = windows.NewLazySystemDLL("user32.dll")
	dwmapi                    = windows.NewLazySystemDLL("dwmapi.dll")
	procEnumDisplayMonitors   = user32.NewProc("EnumDisplayMonitors")
	procGetMonitorInfo        = user32.NewProc("GetMonitorInfoW")
	procEnumDisplaySettings   = user32.NewProc("EnumDisplaySettingsW")
	procEnumWindows           = user32.NewProc("EnumWindows")
	procIsWindowVisible       = user32.NewProc("IsWindowVisible")
	procIsWindow              = user32.NewProc("IsWindow")
	procIsIconic              = user32.NewProc("IsIconic")
	procGetWindow             = user32.NewProc("GetWindow")
	procGetWindowLongPtr      = user32.NewProc("GetWindowLongPtrW")
	procGetWindowTextLength   = user32.NewProc("GetWindowTextLengthW")
	procGetWindowText         = user32.NewProc("GetWindowTextW")
	procGetClassName          = user32.NewProc("GetClassNameW")
	procGetWindowThreadPID    = user32.NewProc("GetWindowThreadProcessId")
	procGetWindowRect         = user32.NewProc("GetWindowRect")
	procMonitorFromWindow     = user32.NewProc("MonitorFromWindow")
	procSetWindowAffinity     = user32.NewProc("SetWindowDisplayAffinity")
	procDwmGetWindowAttribute = dwmapi.NewProc("DwmGetWindowAttribute")
)

const (
	gwlExStyle         = -20
	wsExToolWindow     = 0x80
	wsExAppWindow      = 0x40000
	gwOwner            = 4
	dwmwaCloaked       = 14
	dwmwaFrameBounds   = 9
	monitorInfoPrimary = 1
	enumCurrentSet     = 0xFFFFFFFF // ENUM_CURRENT_SETTINGS (-1)

	monitorDefaultToNearest = 2
	wdaNone                 = 0x0
	wdaExcludeFromCapture   = 0x11
)

type monitorInfoEx struct {
	Size    uint32
	Monitor rect
	Work    rect
	Flags   uint32
	Device  [32]uint16
}

// enumState carries results out of the EnumDisplayMonitors / EnumWindows
// callbacks. syscall.NewCallback slots are never freed, so the two callbacks
// are created once and share this state under enumMu.
var (
	enumMu       sync.Mutex
	enumMonitors []Source
	enumWindows  []Source
	enumOnce     sync.Once
	monitorCB    uintptr
	windowCB     uintptr
)

func initCallbacks() {
	monitorCB = syscall.NewCallback(func(hmon, hdc, rc, data uintptr) uintptr {
		var mi monitorInfoEx
		mi.Size = uint32(unsafe.Sizeof(mi))
		if r, _, _ := procGetMonitorInfo.Call(hmon, uintptr(unsafe.Pointer(&mi))); r == 0 {
			return 1
		}
		dev := windows.UTF16ToString(mi.Device[:])
		w, h := displaySize(&mi)
		enumMonitors = append(enumMonitors, Source{
			ID: "mon:" + dev, Kind: KindMonitor, Name: dev, Monitor: hmon,
			Primary: mi.Flags&monitorInfoPrimary != 0, Width: w, Height: h,
			Device: dev, Rect: [4]int32{mi.Monitor.Left, mi.Monitor.Top, mi.Monitor.Right, mi.Monitor.Bottom},
		})
		return 1
	})
	windowCB = syscall.NewCallback(func(hwnd, data uintptr) uintptr {
		if s, ok := windowSource(hwnd); ok {
			enumWindows = append(enumWindows, s)
		}
		return 1
	})
}

// displaySize returns the physical resolution of a monitor (not the DPI
// virtualized rectangle).
func displaySize(mi *monitorInfoEx) (int, int) {
	var dm [220]byte
	binary.LittleEndian.PutUint16(dm[68:], 220) // dmSize
	r, _, _ := procEnumDisplaySettings.Call(uintptr(unsafe.Pointer(&mi.Device[0])), enumCurrentSet, uintptr(unsafe.Pointer(&dm[0])))
	if r != 0 {
		w := int(binary.LittleEndian.Uint32(dm[172:]))
		h := int(binary.LittleEndian.Uint32(dm[176:]))
		if w > 0 && h > 0 {
			return w, h
		}
	}
	return int(mi.Monitor.Right - mi.Monitor.Left), int(mi.Monitor.Bottom - mi.Monitor.Top)
}

// Sources lists what can be shared: monitors (primary first) and then the
// application windows that are visible, not cloaked, not tool windows, titled,
// not minimized and not owned by this process.
func Sources() ([]Source, error) {
	enumMu.Lock()
	defer enumMu.Unlock()
	enumOnce.Do(initCallbacks)

	enumMonitors = nil
	procEnumDisplayMonitors.Call(0, 0, monitorCB, 0)
	mons := enumMonitors
	enumMonitors = nil
	sort.SliceStable(mons, func(i, j int) bool { return mons[i].Primary && !mons[j].Primary })
	for i := range mons {
		label := fmt.Sprintf("Screen %d", i+1)
		if mons[i].Primary {
			label += " (main)"
		}
		mons[i].Name = fmt.Sprintf("%s, %dx%d", label, mons[i].Width, mons[i].Height)
	}

	enumWindows = nil
	procEnumWindows.Call(windowCB, 0)
	wins := enumWindows
	enumWindows = nil
	return append(mons, wins...), nil
}

// windowSource returns the Source for hwnd when it passes the share filters.
func windowSource(hwnd uintptr) (Source, bool) {
	if r, _, _ := procIsWindowVisible.Call(hwnd); r == 0 {
		return Source{}, false
	}
	if r, _, _ := procIsIconic.Call(hwnd); r != 0 {
		return Source{}, false
	}
	var cloaked uint32
	if hr, _, _ := procDwmGetWindowAttribute.Call(hwnd, dwmwaCloaked, uintptr(unsafe.Pointer(&cloaked)), 4); int32(hr) >= 0 && cloaked != 0 {
		return Source{}, false
	}
	exIdx := gwlExStyle // negative index: convert at run time so it sign-extends
	ex, _, _ := procGetWindowLongPtr.Call(hwnd, uintptr(exIdx))
	if ex&wsExToolWindow != 0 && ex&wsExAppWindow == 0 {
		return Source{}, false
	}
	if owner, _, _ := procGetWindow.Call(hwnd, gwOwner); owner != 0 && ex&wsExAppWindow == 0 {
		return Source{}, false
	}
	var pid uint32
	procGetWindowThreadPID.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	if pid == uint32(os.Getpid()) {
		return Source{}, false
	}
	n, _, _ := procGetWindowTextLength.Call(hwnd)
	if n == 0 {
		return Source{}, false
	}
	buf := make([]uint16, n+1)
	procGetWindowText.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), n+1)
	title := windows.UTF16ToString(buf)
	if strings.TrimSpace(title) == "" {
		return Source{}, false
	}
	var cls [256]uint16
	procGetClassName.Call(hwnd, uintptr(unsafe.Pointer(&cls[0])), 256)
	class := windows.UTF16ToString(cls[:])
	if class == "Progman" || class == "WorkerW" {
		return Source{}, false
	}
	w, h := windowSize(hwnd)
	if w <= 1 || h <= 1 {
		return Source{}, false
	}
	image := imagePath(pid)
	exe := ""
	if image != "" {
		exe = filepath.Base(image)
	}
	return Source{
		ID: fmt.Sprintf("win:%x:%d", hwnd, pid), Kind: KindWindow, Name: title, Exe: exe,
		Width: w, Height: h, HWND: hwnd, PID: pid, Class: class, Image: image,
	}, true
}

func windowSize(hwnd uintptr) (int, int) {
	var rc rect
	if hr, _, _ := procDwmGetWindowAttribute.Call(hwnd, dwmwaFrameBounds, uintptr(unsafe.Pointer(&rc)), unsafe.Sizeof(rc)); int32(hr) < 0 {
		if r, _, _ := procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&rc))); r == 0 {
			return 0, 0
		}
	}
	return int(rc.Right - rc.Left), int(rc.Bottom - rc.Top)
}

// imagePath is the full path of the program file of a process ("" if it
// cannot be read).
func imagePath(pid uint32) string {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(h)
	return imagePathOf(h)
}

func imagePathOf(h windows.Handle) string {
	for _, size := range []int{windows.MAX_PATH * 2, 32768} {
		buf := make([]uint16, size)
		n := uint32(len(buf))
		if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &n); err == nil {
			return windows.UTF16ToString(buf[:n])
		}
	}
	return ""
}

// monitorOf returns the monitor a source is on (for adapter selection).
func monitorOf(src Source) uintptr {
	if src.Kind == KindMonitor {
		return src.Monitor
	}
	m, _, _ := procMonitorFromWindow.Call(src.HWND, monitorDefaultToNearest)
	return m
}

// ExcludeFromCapture hides the window from screen capture (including our own
// share) with SetWindowDisplayAffinity(WDA_EXCLUDEFROMCAPTURE). It needs
// Windows 10 2004 or newer and a window of the calling process.
func ExcludeFromCapture(hwnd uintptr) error { return SetCaptureExcluded(hwnd, true) }

// IncludeInCapture undoes ExcludeFromCapture (WDA_NONE): the window can be
// captured and screenshotted normally again.
func IncludeInCapture(hwnd uintptr) error { return SetCaptureExcluded(hwnd, false) }

// SetCaptureExcluded sets the capture affinity of a window of this process:
// excluded=true is WDA_EXCLUDEFROMCAPTURE, false is WDA_NONE.
func SetCaptureExcluded(hwnd uintptr, excluded bool) error {
	aff := uintptr(wdaNone)
	if excluded {
		aff = wdaExcludeFromCapture
	}
	r, _, err := procSetWindowAffinity.Call(hwnd, aff)
	if r == 0 {
		return fmt.Errorf("screen: SetWindowDisplayAffinity: %w", err)
	}
	return nil
}
