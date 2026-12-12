package tray

import (
	"errors"
	"image"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	gdi32 = windows.NewLazySystemDLL("gdi32.dll")

	pCreateIconIndirect     = user32.NewProc("CreateIconIndirect")
	pDestroyIcon            = user32.NewProc("DestroyIcon")
	pGetDpiForWindow        = user32.NewProc("GetDpiForWindow")
	pGetSystemMetricsForDpi = user32.NewProc("GetSystemMetricsForDpi")
	pGetSystemMetrics       = user32.NewProc("GetSystemMetrics")
	pCreateDIBSection       = gdi32.NewProc("CreateDIBSection")
	pCreateBitmap           = gdi32.NewProc("CreateBitmap")
	pDeleteObject           = gdi32.NewProc("DeleteObject")
)

const smCxSmIcon = 49

type bitmapInfoHeader struct {
	Size          uint32
	Width, Height int32
	Planes, Bits  uint16
	Compression   uint32
	SizeImage     uint32
	XPels, YPels  int32
	ClrUsed       uint32
	ClrImportant  uint32
}

// iconInfo mirrors ICONINFO on 64-bit Windows.
type iconInfo struct {
	FIcon        uint32
	XHot, YHot   uint32
	_            uint32
	Mask, Colour uintptr
}

// newHIcon builds an HICON from a straight-alpha image: a 32-bit ARGB DIB
// section for the colour and a 1-bit mask (set where the pixel is clear). The
// caller owns the icon and must DestroyIcon it. The bitmaps are freed here
// (CreateIconIndirect copies them).
func newHIcon(im *image.NRGBA) (uintptr, error) {
	w, h := im.Bounds().Dx(), im.Bounds().Dy()
	bmi := bitmapInfoHeader{Size: uint32(unsafe.Sizeof(bitmapInfoHeader{})), Width: int32(w), Height: -int32(h), Planes: 1, Bits: 32}
	var bits unsafe.Pointer
	colour, _, err := pCreateDIBSection.Call(0, uintptr(unsafe.Pointer(&bmi)), 0, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if colour == 0 || bits == nil {
		return 0, errors.New("tray: CreateDIBSection: " + err.Error())
	}
	defer pDeleteObject.Call(colour)
	dst := unsafe.Slice((*byte)(bits), w*h*4)
	stride := (w + 15) / 16 * 2 // mask rows are 16-bit aligned
	mask := make([]byte, stride*h)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			c := im.NRGBAAt(x, y)
			o := (y*w + x) * 4
			dst[o], dst[o+1], dst[o+2], dst[o+3] = c.B, c.G, c.R, c.A
			if c.A < 128 {
				mask[y*stride+x/8] |= 0x80 >> (x % 8)
			}
		}
	}
	m, _, err := pCreateBitmap.Call(uintptr(w), uintptr(h), 1, 1, uintptr(unsafe.Pointer(&mask[0])))
	if m == 0 {
		return 0, errors.New("tray: CreateBitmap: " + err.Error())
	}
	defer pDeleteObject.Call(m)
	ii := iconInfo{FIcon: 1, Mask: m, Colour: colour}
	h2, _, err := pCreateIconIndirect.Call(uintptr(unsafe.Pointer(&ii)))
	if h2 == 0 {
		return 0, errors.New("tray: CreateIconIndirect: " + err.Error())
	}
	return h2, nil
}

// iconCache holds one HICON per picture at one size. It is used from the tray
// thread only.
type iconCache struct {
	size int
	m    map[Icon]uintptr
}

func newIconCache(size int) *iconCache { return &iconCache{size: size, m: map[Icon]uintptr{}} }

// get returns the icon for ic, building it on first use; 0 if it cannot be built.
func (c *iconCache) get(ic Icon) uintptr {
	if h, ok := c.m[ic]; ok {
		return h
	}
	im, err := ComposeIcon(ic, c.size)
	if err != nil {
		return 0
	}
	h, err := newHIcon(im)
	if err != nil {
		return 0
	}
	c.m[ic] = h
	return h
}

// destroy frees every icon. The shell keeps its own copy of the icon it shows.
func (c *iconCache) destroy() {
	for k, h := range c.m {
		pDestroyIcon.Call(h)
		delete(c.m, k)
	}
}

// systemIconSize returns the variant to use for the DPI of the window: the
// size of a small icon (SM_CXSMICON) at that DPI, rounded to a built size.
func systemIconSize(hwnd uintptr) int {
	dpi := uintptr(96)
	if pGetDpiForWindow.Find() == nil && hwnd != 0 {
		if r, _, _ := pGetDpiForWindow.Call(hwnd); r != 0 {
			dpi = r
		}
	}
	var m uintptr
	if pGetSystemMetricsForDpi.Find() == nil {
		m, _, _ = pGetSystemMetricsForDpi.Call(smCxSmIcon, dpi)
	} else {
		m, _, _ = pGetSystemMetrics.Call(smCxSmIcon)
	}
	if m == 0 {
		m = 16 * dpi / 96
	}
	return pickIconSize(int(m))
}
