package tray

import (
	"testing"
	"unsafe"
)

// The Win32 struct must match NOTIFYICONDATAW on amd64 exactly.
func TestNotifyIconDataLayout(t *testing.T) {
	var d notifyIconData
	checks := []struct {
		name string
		got  uintptr
		want uintptr
	}{
		{"size", unsafe.Sizeof(d), 976},
		{"hWnd", unsafe.Offsetof(d.HWnd), 8},
		{"uID", unsafe.Offsetof(d.ID), 16},
		{"uFlags", unsafe.Offsetof(d.Flags), 20},
		{"uCallbackMessage", unsafe.Offsetof(d.CallbackMessage), 24},
		{"hIcon", unsafe.Offsetof(d.Icon), 32},
		{"szTip", unsafe.Offsetof(d.Tip), 40},
		{"dwState", unsafe.Offsetof(d.State), 296},
		{"dwStateMask", unsafe.Offsetof(d.StateMask), 300},
		{"szInfo", unsafe.Offsetof(d.Info), 304},
		{"uVersion", unsafe.Offsetof(d.Version), 816},
		{"szInfoTitle", unsafe.Offsetof(d.InfoTitle), 820},
		{"dwInfoFlags", unsafe.Offsetof(d.InfoFlags), 948},
		{"guidItem", unsafe.Offsetof(d.Guid), 952},
		{"hBalloonIcon", unsafe.Offsetof(d.BalloonIcon), 968},
	}
	for _, c := range checks {
		if c.got != c.want {
			t.Errorf("%s: offset/size %d, want %d", c.name, c.got, c.want)
		}
	}
}

func TestWndClassExSize(t *testing.T) {
	if s := unsafe.Sizeof(wndClassEx{}); s != 80 {
		t.Fatalf("WNDCLASSEXW size %d, want 80", s)
	}
	if s := unsafe.Sizeof(msg{}); s != 48 {
		t.Fatalf("MSG size %d, want 48", s)
	}
}
