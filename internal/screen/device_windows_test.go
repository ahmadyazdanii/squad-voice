//go:build windows

package screen

import (
	"bytes"
	"os"
	"runtime"
	"runtime/pprof"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

var procGetProcessHandleCount = kernel32.NewProc("GetProcessHandleCount")
var procGetGuiResources = user32.NewProc("GetGuiResources")

// resourceCounts returns kernel handles, GDI objects and USER objects of this process.
func resourceCounts() (handles, gdi, usr uint32) {
	h, _ := windows.GetCurrentProcess()
	procGetProcessHandleCount.Call(uintptr(h), uintptr(unsafe.Pointer(&handles)))
	g, _, _ := procGetGuiResources.Call(uintptr(h), 0)
	u, _, _ := procGetGuiResources.Call(uintptr(h), 1)
	return handles, uint32(g), uint32(u)
}

// handlesPerGoThread is what a thread of the Go runtime holds on Windows (the
// thread, its events and timers), measured.
const handlesPerGoThread = 6

// goThreads is the number of threads the Go runtime has started so far.
func goThreads() int { return pprof.Lookup("threadcreate").Count() }

func requireDevice(t *testing.T) *Device {
	t.Helper()
	runtime.LockOSThread()
	t.Cleanup(runtime.UnlockOSThread)
	undo := initThread()
	t.Cleanup(undo)
	d, err := OpenDefaultDevice()
	if err != nil {
		t.Skipf("no usable GPU/video processor: %v", err)
	}
	t.Cleanup(d.Close)
	return d
}

func TestSourcesWindows(t *testing.T) {
	srcs, err := Sources()
	if err != nil {
		t.Fatal(err)
	}
	mons := 0
	seen := map[string]bool{}
	for i, s := range srcs {
		if s.ID == "" || seen[s.ID] {
			t.Errorf("source %d has empty or duplicate ID %q", i, s.ID)
		}
		seen[s.ID] = true
		switch s.Kind {
		case KindMonitor:
			mons++
			if mons == 1 && !s.Primary {
				t.Errorf("first monitor %q is not primary", s.Name)
			}
			if s.Width <= 0 || s.Height <= 0 {
				t.Errorf("monitor %q has size %dx%d", s.Name, s.Width, s.Height)
			}
		case KindWindow:
			if mons == 0 {
				t.Error("window listed before monitors")
			}
			if s.Name == "" || s.HWND == 0 || s.PID == uint32(os.Getpid()) {
				t.Errorf("bad window source %+v", s)
			}
		}
	}
	if mons == 0 {
		t.Skip("no monitors in this session")
	}
	t.Logf("%d sources, %d monitors", len(srcs), mons)
}

func TestUploadReadbackRoundTrip(t *testing.T) {
	d := requireDevice(t)
	t.Logf("adapter %q vendor %#x luid %s", d.AdapterName(), d.VendorID(), d.LUID())
	for _, sz := range [][2]int{{64, 48}, {320, 180}, {1280, 720}, {854, 480}} {
		src := NewSyntheticSource(sz[0], sz[1]).Fill(nil, 3)
		f, err := d.UploadNV12(src, sz[0], sz[1])
		if err != nil {
			t.Fatalf("upload %v: %v", sz, err)
		}
		got, err := f.ReadNV12(nil)
		if err != nil {
			t.Fatalf("read %v: %v", sz, err)
		}
		if !bytes.Equal(got, src) {
			t.Errorf("%v: readback differs from upload", sz)
		}
	}
}

// bgraTexture makes a solid colour BGRA texture usable as converter input.
func bgraTexture(t *testing.T, d *Device, w, h int, b, g, r byte) comObj {
	t.Helper()
	pix := make([]byte, w*h*4)
	for i := 0; i < len(pix); i += 4 {
		pix[i], pix[i+1], pix[i+2], pix[i+3] = b, g, r, 255
	}
	init := subresourceData{Mem: unsafe.Pointer(&pix[0]), RowPitch: uint32(w * 4)}
	tex, err := d.createTexture(w, h, dxgiFormatB8G8R8A8, d3dUsageDefault, bindShaderResource|bindRenderTarget, 0, &init)
	if err != nil {
		t.Skipf("cannot create BGRA texture: %v", err)
	}
	return tex
}

func TestConverterColorAndScale(t *testing.T) {
	d := requireDevice(t)
	cases := []struct {
		name    string
		b, g, r byte
		y, u, v int // BT.709 limited range
	}{
		{"red", 0, 0, 255, 63, 102, 240},
		{"green", 0, 255, 0, 173, 42, 26},
		{"white", 255, 255, 255, 235, 128, 128},
		{"black", 0, 0, 0, 16, 128, 128},
	}
	for _, tc := range cases {
		src := bgraTexture(t, d, 640, 360, tc.b, tc.g, tc.r)
		conv, err := newConverter(d, 640, 360, 320, 180, 2)
		if err != nil {
			src.release()
			t.Skipf("video processor unavailable: %v", err)
		}
		tg, err := conv.convert(src.p, 640, 360)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		f := &Frame{Texture: tg.tex.p, Width: 320, Height: 180, dev: d}
		nv, err := f.ReadNV12(nil)
		if err != nil {
			t.Fatal(err)
		}
		y := int(nv[160*320+160])
		u := int(nv[320*180+45*320+160])
		v := int(nv[320*180+45*320+161])
		near := func(a, b int) bool { return a-b <= 4 && b-a <= 4 }
		if !near(y, tc.y) || !near(u, tc.u) || !near(v, tc.v) {
			t.Errorf("%s: YUV = (%d,%d,%d), want about (%d,%d,%d)", tc.name, y, u, v, tc.y, tc.u, tc.v)
		}
		conv.close()
		src.release()
	}
}

func TestDeviceConverterCyclesDoNotLeak(t *testing.T) {
	d0 := requireDevice(t)
	_ = d0
	run := func() {
		d, err := OpenDefaultDevice()
		if err != nil {
			t.Skip(err)
		}
		src := bgraTexture(t, d, 320, 180, 10, 20, 30)
		conv, err := newConverter(d, 320, 180, 160, 90, 4)
		if err != nil {
			src.release()
			d.Close()
			t.Skip(err)
		}
		for i := 0; i < 3; i++ {
			if _, err := conv.convert(src.p, 320, 180); err != nil {
				t.Fatal(err)
			}
		}
		fr, err := d.UploadNV12(NewSyntheticSource(160, 90).Fill(nil, 0), 160, 90)
		if err == nil {
			fr.ReadNV12(nil)
		}
		conv.close()
		src.release()
		d.Close()
	}
	run() // warm up lazily loaded DLLs and driver state
	runtime.GC()
	h0, g0, u0 := resourceCounts()
	m0 := goThreads()
	for i := 0; i < 20; i++ {
		run()
	}
	runtime.GC()
	h1, g1, u1 := resourceCounts()
	threads := goThreads() - m0
	t.Logf("handles %d -> %d, GDI %d -> %d, USER %d -> %d, %d new Go threads", h0, h1, g0, g1, u0, u1, threads)
	// A leak of one handle per cycle is 20. Threads the Go runtime starts in the
	// meantime (it keeps them) are not a leak: they are counted apart.
	if h1 > h0+10+uint32(threads)*handlesPerGoThread || g1 > g0+2 || u1 > u0+2 {
		t.Errorf("resource growth over 20 cycles: handles %d->%d GDI %d->%d USER %d->%d", h0, h1, g0, g1, u0, u1)
	}
}
