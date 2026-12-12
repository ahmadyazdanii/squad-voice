//go:build windows

package screen

import (
	"fmt"
	"image"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	gdi32                = windows.NewLazySystemDLL("gdi32.dll")
	procGetDC            = user32.NewProc("GetDC")
	procReleaseDC        = user32.NewProc("ReleaseDC")
	procPrintWindow      = user32.NewProc("PrintWindow")
	procIsHungAppWindow  = user32.NewProc("IsHungAppWindow")
	procSendMsgTimeout   = user32.NewProc("SendMessageTimeoutW")
	procGetClassLongPtr  = user32.NewProc("GetClassLongPtrW")
	procDrawIconEx       = user32.NewProc("DrawIconEx")
	procCreateCompatDC   = gdi32.NewProc("CreateCompatibleDC")
	procCreateDIBSection = gdi32.NewProc("CreateDIBSection")
	procSelectObject     = gdi32.NewProc("SelectObject")
	procDeleteObject     = gdi32.NewProc("DeleteObject")
	procDeleteDC         = gdi32.NewProc("DeleteDC")
	procBitBlt           = gdi32.NewProc("BitBlt")
	procGdiFlush         = gdi32.NewProc("GdiFlush")
)

const (
	pwRenderFullContent = 2
	srcCopy             = 0x00CC0020
	captureBlt          = 0x40000000
	wmGetIcon           = 0x007F
	iconBig             = 1
	iconSmall2          = 2
	smtoAbortIfHung     = 0x0002
	smtoBlock           = 0x0001
	gclpHIcon           = -14
	gclpHIconSm         = -34
	diNormal            = 0x0003
)

// dib is a top-down 32-bit bitmap in a memory DC that GDI draws into.
type dib struct {
	dc, bmp, old uintptr
	w, h         int
	bits         unsafe.Pointer
}

func newDIB(w, h int) (*dib, error) {
	if w <= 0 || h <= 0 || w > 16384 || h > 16384 {
		return nil, fmt.Errorf("screen: bad bitmap size %dx%d", w, h)
	}
	sdc, _, _ := procGetDC.Call(0)
	if sdc == 0 {
		return nil, fmt.Errorf("screen: GetDC failed")
	}
	defer procReleaseDC.Call(0, sdc)
	dc, _, _ := procCreateCompatDC.Call(sdc)
	if dc == 0 {
		return nil, fmt.Errorf("screen: CreateCompatibleDC failed")
	}
	var bmi [40]byte
	*(*uint32)(unsafe.Pointer(&bmi[0])) = 40
	*(*int32)(unsafe.Pointer(&bmi[4])) = int32(w)
	*(*int32)(unsafe.Pointer(&bmi[8])) = -int32(h) // top-down
	*(*uint16)(unsafe.Pointer(&bmi[12])) = 1
	*(*uint16)(unsafe.Pointer(&bmi[14])) = 32
	d := &dib{dc: dc, w: w, h: h}
	bmp, _, _ := procCreateDIBSection.Call(sdc, uintptr(unsafe.Pointer(&bmi[0])), 0, uintptr(unsafe.Pointer(&d.bits)), 0, 0)
	if bmp == 0 || d.bits == nil {
		procDeleteDC.Call(dc)
		return nil, fmt.Errorf("screen: CreateDIBSection failed")
	}
	d.bmp = bmp
	d.old, _, _ = procSelectObject.Call(dc, bmp)
	return d, nil
}

func (d *dib) close() {
	procSelectObject.Call(d.dc, d.old)
	procDeleteObject.Call(d.bmp)
	procDeleteDC.Call(d.dc)
}

// pix is the bitmap's memory, BGRA.
func (d *dib) pix() []byte {
	procGdiFlush.Call()
	return unsafe.Slice((*byte)(d.bits), d.w*d.h*4)
}

// rgba copies the rectangle r of the bitmap out as an opaque RGBA picture.
func (d *dib) rgba(r image.Rectangle) *image.RGBA {
	r = r.Intersect(image.Rect(0, 0, d.w, d.h))
	out := image.NewRGBA(image.Rect(0, 0, r.Dx(), r.Dy()))
	src := d.pix()
	for y := 0; y < r.Dy(); y++ {
		si := ((r.Min.Y+y)*d.w + r.Min.X) * 4
		di := y * out.Stride
		for x := 0; x < r.Dx(); x++ {
			out.Pix[di], out.Pix[di+1], out.Pix[di+2], out.Pix[di+3] = src[si+2], src[si+1], src[si], 0xff
			si += 4
			di += 4
		}
	}
	return out
}

// Thumbnail returns a picture of the source at most maxW x maxH, aspect ratio
// kept. A window is copied with PrintWindow(PW_RENDERFULLCONTENT), a display
// with BitBlt from the screen. It is called off the UI goroutine: it skips a
// window whose program hangs (ErrHung), gives up after ThumbTimeout
// (ErrTimeout), runs at most ThumbConcurrency captures at once, and returns
// ErrBlank for a picture that is all black.
func Thumbnail(src Source, maxW, maxH int) (*image.RGBA, error) {
	if src.Kind == KindWindow {
		if r, _, _ := procIsHungAppWindow.Call(src.HWND); r != 0 {
			return nil, ErrHung
		}
		if r, _, _ := procIsWindow.Call(src.HWND); r == 0 {
			return nil, ErrClosed
		}
	}
	return thumbLimiter.run(ThumbTimeout, func() (*image.RGBA, error) {
		var full *image.RGBA
		var err error
		if src.Kind == KindWindow {
			full, err = captureWindow(src.HWND)
		} else {
			full, err = captureMonitor(src.Monitor)
		}
		if err != nil {
			return nil, err
		}
		if IsBlank(full) {
			return nil, ErrBlank
		}
		w, h := ThumbSize(full.Bounds().Dx(), full.Bounds().Dy(), maxW, maxH)
		return Scale(full, w, h), nil
	})
}

func captureWindow(hwnd uintptr) (*image.RGBA, error) {
	var rc rect
	if r, _, _ := procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&rc))); r == 0 {
		return nil, ErrClosed
	}
	w, h := int(rc.Right-rc.Left), int(rc.Bottom-rc.Top)
	d, err := newDIB(w, h)
	if err != nil {
		return nil, err
	}
	defer d.close()
	if r, _, e := procPrintWindow.Call(hwnd, d.dc, pwRenderFullContent); r == 0 {
		return nil, fmt.Errorf("screen: PrintWindow: %w", e)
	}
	// The window rectangle includes the invisible resize border of Windows 10
	// and 11; keep what the user sees (the DWM frame).
	crop := image.Rect(0, 0, w, h)
	var fb rect
	if hr, _, _ := procDwmGetWindowAttribute.Call(hwnd, dwmwaFrameBounds, uintptr(unsafe.Pointer(&fb)), unsafe.Sizeof(fb)); int32(hr) >= 0 {
		c := image.Rect(int(fb.Left-rc.Left), int(fb.Top-rc.Top), int(fb.Right-rc.Left), int(fb.Bottom-rc.Top)).Intersect(crop)
		if c.Dx() > 8 && c.Dy() > 8 {
			crop = c
		}
	}
	return d.rgba(crop), nil
}

func captureMonitor(hmon uintptr) (*image.RGBA, error) {
	var mi monitorInfoEx
	mi.Size = uint32(unsafe.Sizeof(mi))
	if r, _, _ := procGetMonitorInfo.Call(hmon, uintptr(unsafe.Pointer(&mi))); r == 0 {
		return nil, ErrClosed
	}
	x, y := int(mi.Monitor.Left), int(mi.Monitor.Top)
	w, h := int(mi.Monitor.Right-mi.Monitor.Left), int(mi.Monitor.Bottom-mi.Monitor.Top)
	d, err := newDIB(w, h)
	if err != nil {
		return nil, err
	}
	defer d.close()
	sdc, _, _ := procGetDC.Call(0)
	if sdc == 0 {
		return nil, fmt.Errorf("screen: GetDC failed")
	}
	defer procReleaseDC.Call(0, sdc)
	if r, _, e := procBitBlt.Call(d.dc, 0, 0, uintptr(w), uintptr(h), sdc, uintptr(int32(x)), uintptr(int32(y)), srcCopy|captureBlt); r == 0 {
		return nil, fmt.Errorf("screen: BitBlt: %w", e)
	}
	return d.rgba(image.Rect(0, 0, w, h)), nil
}

// Icon returns the window's program icon at size x size pixels (windows only;
// ErrNoIcon for a window without one). The icon is drawn on a black and on a
// white bitmap to recover its transparency.
func Icon(src Source, size int) (*image.RGBA, error) {
	if src.Kind != KindWindow || size <= 0 {
		return nil, ErrNoIcon
	}
	if r, _, _ := procIsHungAppWindow.Call(src.HWND); r != 0 {
		return nil, ErrHung
	}
	return thumbLimiter.run(ThumbTimeout, func() (*image.RGBA, error) {
		ic := windowIcon(src.HWND)
		if ic == 0 {
			return nil, ErrNoIcon
		}
		return drawIcon(ic, size)
	})
}

// windowIcon finds an icon handle: the window's own big icon, its small one,
// then the class icons. The messages are sent with a short timeout so that a
// slow program cannot hold us.
func windowIcon(hwnd uintptr) uintptr {
	for _, kind := range []uintptr{iconBig, iconSmall2} {
		var res uintptr
		r, _, _ := procSendMsgTimeout.Call(hwnd, wmGetIcon, kind, 0, smtoAbortIfHung|smtoBlock, 150, uintptr(unsafe.Pointer(&res)))
		if r != 0 && res != 0 {
			return res
		}
	}
	for _, idx := range []int{gclpHIcon, gclpHIconSm} {
		if h, _, _ := procGetClassLongPtr.Call(hwnd, uintptr(idx)); h != 0 {
			return h
		}
	}
	return 0
}

func drawIcon(ic uintptr, size int) (*image.RGBA, error) {
	var layers [2][]byte
	for i, bg := range []byte{0x00, 0xff} {
		d, err := newDIB(size, size)
		if err != nil {
			return nil, err
		}
		pix := d.pix()
		for j := range pix {
			pix[j] = bg
		}
		if r, _, e := procDrawIconEx.Call(d.dc, 0, 0, ic, uintptr(size), uintptr(size), 0, 0, diNormal); r == 0 {
			d.close()
			return nil, fmt.Errorf("screen: DrawIconEx: %w", e)
		}
		layers[i] = append([]byte(nil), d.pix()...)
		d.close()
	}
	return composeIcon(layers[0], layers[1], size), nil
}

// composeIcon rebuilds a transparent icon from its rendering on black (b) and
// on white (w), both BGRA: a pixel of colour c and alpha a gives a*c on black
// and a*c+(1-a) on white.
func composeIcon(b, w []byte, size int) *image.RGBA {
	out := image.NewRGBA(image.Rect(0, 0, size, size))
	for i := 0; i < size*size; i++ {
		o := i * 4
		// Alpha from how much the background shows through, averaged over channels.
		d := 3*255 - (int(w[o]) - int(b[o])) - (int(w[o+1]) - int(b[o+1])) - (int(w[o+2]) - int(b[o+2]))
		a := d / 3
		if a <= 0 {
			continue
		}
		a = min(a, 255)
		un := func(v byte) uint8 { return uint8(min(int(v)*255/a, 255)) }
		out.Pix[o], out.Pix[o+1], out.Pix[o+2], out.Pix[o+3] = un(b[o+2]), un(b[o+1]), un(b[o]), uint8(a)
	}
	return out
}
