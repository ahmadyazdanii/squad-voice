// Package screen captures a window or monitor for screen sharing.
//
// Capture uses Windows.Graphics.Capture (WinRT) driven from pure Go through COM
// vtables, so no cgo is needed. Frames are converted on the GPU (BGRA to NV12,
// scaled) with the D3D11 video processor and handed to the caller as a GPU
// texture that can be fed straight to a hardware encoder, or read back to CPU
// NV12 for the software encoder.
//
// The Windows implementation lives in the *_windows.go files; other platforms
// get stubs that report ErrUnsupported so the module still builds everywhere.
package screen

import (
	"errors"
	"fmt"
	"time"
	"unsafe"
)

// ErrUnsupported is returned on platforms or Windows builds without
// Windows.Graphics.Capture support.
var ErrUnsupported = errors.New("screen: capture is not supported on this system")

// ErrClosed is returned when a device or capturer was already closed.
var ErrClosed = errors.New("screen: closed")

// HRESULTError wraps a failed COM call.
type HRESULTError struct {
	Op string
	HR uint32
}

func (e *HRESULTError) Error() string {
	return fmt.Sprintf("screen: %s failed: HRESULT 0x%08X", e.Op, e.HR)
}

// Kind tells what a Source is.
type Kind int

const (
	// KindMonitor is a whole display.
	KindMonitor Kind = iota
	// KindWindow is a single top-level window.
	KindWindow
)

// Source is something that can be shared.
type Source struct {
	// ID is stable for the lifetime of the underlying window or monitor.
	ID   string
	Kind Kind
	// Name is the window title, or a display label for monitors.
	Name string
	// Exe is the executable base name (windows only).
	Exe string
	// Primary is set for the primary monitor.
	Primary bool
	// Width and Height are the current size in pixels (0 when unknown).
	Width, Height int

	// HWND is the window handle (KindWindow).
	HWND uintptr
	// Monitor is the HMONITOR (KindMonitor).
	Monitor uintptr
	// PID is the owning process of a window.
	PID uint32

	// What proves later that a source is still the same one (an update
	// restart resumes a share): Class is the window class and Image the full
	// path of the owning program (windows), Device the display device name
	// such as \\.\DISPLAY1 and Rect its desktop rectangle {left, top, right,
	// bottom} (monitors).
	Class, Image string
	Device       string
	Rect         [4]int32
}

// Options configure a capture.
type Options struct {
	// MaxW and MaxH bound the output size. The output keeps the source aspect
	// ratio, has even dimensions and is never larger than the source.
	MaxW, MaxH int
	// FPS is the polling rate, 1..60.
	FPS int
	// Cursor includes the mouse cursor in the frames.
	Cursor bool
}

// State describes the health of the shared source.
type State int

const (
	// StateRunning means frames are flowing (or the source is simply static).
	StateRunning State = iota
	// StatePaused means the source is minimized or hidden; no new frames arrive.
	StatePaused
	// StateEnded means the window closed or the monitor went away. The capturer
	// stops delivering frames; the owner should call Stop.
	StateEnded
)

func (s State) String() string {
	switch s {
	case StateRunning:
		return "running"
	case StatePaused:
		return "paused"
	default:
		return "ended"
	}
}

// Handler receives capture output. Both callbacks run on the capture thread and
// must not block for long.
type Handler struct {
	// OnFrame gets each converted frame. The frame (and its texture) is only
	// valid until the callback returns.
	OnFrame func(*Frame)
	// OnState reports source state changes; err is non-nil for StateEnded when a
	// cause is known.
	OnState func(State, error)
}

// Stats are counters of a running capture.
type Stats struct {
	// Captured is the number of new frames received from the system.
	Captured uint64
	// Delivered is the number of OnFrame calls (includes repeats).
	Delivered uint64
	// Repeated is the number of re-delivered frames of a static source.
	Repeated uint64
	// Resizes counts output size changes.
	Resizes uint64
}

// Frame is one converted picture.
type Frame struct {
	// Texture is an ID3D11Texture2D* in NV12 of size Width x Height. Valid only
	// during the OnFrame callback. Nil for CPU-only frames.
	Texture unsafe.Pointer
	Width   int
	Height  int
	// Captured is when the frame was produced.
	Captured time.Time
	// Repeat is set when the previous picture is re-delivered because the
	// source is static (an encoder still needs input to emit a keyframe).
	Repeat bool

	dev *Device
}

// Device returns the D3D11 device that owns Texture.
func (f *Frame) Device() *Device { return f.dev }

// NV12Size is the byte size of a tightly packed NV12 image.
func NV12Size(w, h int) int { return w * h * 3 / 2 }

// FitSize returns the output size for a source of srcW x srcH limited to
// maxW x maxH: aspect ratio kept, even dimensions, never upscaled, at least
// 16x16 (unless the source is smaller). maxW or maxH <= 0 mean "no limit".
func FitSize(srcW, srcH, maxW, maxH int) (w, h int) {
	if srcW <= 0 || srcH <= 0 {
		return 0, 0
	}
	w, h = srcW, srcH
	if maxW > 0 && w > maxW {
		h = int(int64(h) * int64(maxW) / int64(w))
		w = maxW
	}
	if maxH > 0 && h > maxH {
		w = int(int64(w) * int64(maxH) / int64(h))
		h = maxH
	}
	w &^= 1
	h &^= 1
	if w < 16 {
		w = 16
	}
	if h < 16 {
		h = 16
	}
	return w, h
}

// LUID identifies a graphics adapter.
type LUID struct {
	Low  uint32
	High int32
}

// Uint64 packs the LUID the way Media Foundation expects it.
func (l LUID) Uint64() uint64 { return uint64(uint32(l.High))<<32 | uint64(l.Low) }

func (l LUID) String() string { return fmt.Sprintf("%08x:%08x", uint32(l.High), l.Low) }
