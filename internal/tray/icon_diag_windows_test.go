package tray

import (
	"os"
	"runtime"
	"testing"
	"time"
)

const (
	grGdiObjects  = 0
	grUserObjects = 1
)

var (
	pGetGuiResources   = user32.NewProc("GetGuiResources")
	pGetCurrentProcess = kernel32.NewProc("GetCurrentProcess")
)

func guiCount(kind uintptr) uintptr {
	p, _, _ := pGetCurrentProcess.Call()
	n, _, _ := pGetGuiResources.Call(p, kind)
	return n
}

// SQUADVOICE_DIAG=1 builds the HICON of every state at every size and
// destroys them again, several times; the GDI and USER handle counts must not
// grow. Nothing is written to disk.
func TestDiagHIconsDoNotLeak(t *testing.T) {
	if os.Getenv("SQUADVOICE_DIAG") == "" {
		t.Skip("SQUADVOICE_DIAG not set")
	}
	// Each OS thread that calls user32 gets its own (default IME) window, so
	// stay on one thread to count only our icons.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	round := func() int {
		n := 0
		for _, size := range IconSizes {
			c := newIconCache(size)
			for _, ic := range AllIcons() {
				if c.get(ic) == 0 {
					t.Fatalf("no icon for %s at %d", iconName(ic), size)
				}
				n++
			}
			c.destroy()
		}
		return n
	}
	round() // warm up lazy DLL loading
	gdi, usr := guiCount(grGdiObjects), guiCount(grUserObjects)
	total := 0
	for i := 0; i < 30; i++ {
		total += round()
	}
	if g := guiCount(grGdiObjects); g != gdi {
		t.Errorf("GDI objects %d -> %d", gdi, g)
	}
	if u := guiCount(grUserObjects); u != usr {
		t.Errorf("USER objects %d -> %d", usr, u)
	}
	t.Logf("built and destroyed %d icons; GDI %d, USER %d", total, gdi, usr)
}

func TestSystemIconSize(t *testing.T) {
	s := systemIconSize(0)
	ok := false
	for _, v := range IconSizes {
		ok = ok || v == s
	}
	if !ok {
		t.Fatalf("size %d", s)
	}
}

// SQUADVOICE_DIAG=1 also puts a real icon in the notification area for about
// a second, flips the state quickly, and removes it.
func TestDiagLiveTray(t *testing.T) {
	if os.Getenv("SQUADVOICE_DIAG") == "" {
		t.Skip("SQUADVOICE_DIAG not set")
	}
	tr, err := New("SquadVoiceTrayDiagTest", Callbacks{})
	if err != nil {
		t.Fatal(err)
	}
	defer tr.Close()
	for i := 0; i < 100; i++ {
		tr.SetState(State{InRoom: true, People: 2, Talking: i%2 == 0, Muted: i%30 == 29, Sharing: i%7 == 0})
		time.Sleep(10 * time.Millisecond)
	}
	tr.SetState(State{})
	time.Sleep(300 * time.Millisecond)
	if !tr.Available() {
		t.Log("icon was not added (no taskbar?)")
	}
}
