//go:build windows

package screen

import (
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Direct COM and WinRT vtable calls, in the same style as internal/audio. Slot
// numbers were checked against the Windows SDK headers (d3d11.h, dxgi.h and
// windows.graphics.capture.h); WinRT interfaces start with the six slots of
// IUnknown + IInspectable.

// comObj is a COM interface pointer.
type comObj struct{ p unsafe.Pointer }

func (c comObj) isNil() bool { return c.p == nil }

func (c comObj) fn(slot int) uintptr { return (*(**[160]uintptr)(c.p))[slot] }

// call invokes vtable slot with the object pointer as first argument. The
// directive makes pointers passed as uintptr arguments escape to the heap so
// the garbage collector keeps them valid for the duration of the call.
//
//go:uintptrescapes
func (c comObj) call(slot int, args ...uintptr) uintptr {
	var buf [14]uintptr
	buf[0] = uintptr(c.p)
	n := copy(buf[1:], args)
	r, _, _ := syscall.SyscallN(c.fn(slot), buf[:n+1]...)
	return r
}

// release drops one reference.
func (c comObj) release() {
	if c.p != nil {
		syscall.SyscallN(c.fn(2), uintptr(c.p))
	}
}

// query asks for another interface of the same object.
func (c comObj) query(iid *windows.GUID) (comObj, error) {
	var out unsafe.Pointer
	r := c.call(0, uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&out)))
	return comObj{out}, hrErr("QueryInterface", r)
}

// close calls IClosable::Close if the object implements it, then ignores errors.
func (c comObj) close() {
	if c.p == nil {
		return
	}
	cl, err := c.query(&iidIClosable)
	if err != nil {
		return
	}
	cl.call(6)
	cl.release()
}

func hrErr(op string, hr uintptr) error {
	if int32(hr) >= 0 {
		return nil
	}
	return &HRESULTError{Op: op, HR: uint32(hr)}
}

func guid(d1 uint32, d2, d3 uint16, d4 [8]byte) windows.GUID {
	return windows.GUID{Data1: d1, Data2: d2, Data3: d3, Data4: d4}
}

var (
	iidIClosable                    = guid(0x30D5A829, 0x7FA4, 0x4026, [8]byte{0x83, 0xBB, 0xD7, 0x5B, 0xAE, 0x4E, 0xA9, 0x9E})
	iidIGraphicsCaptureItemInterop  = guid(0x3628E81B, 0x3CAC, 0x4C60, [8]byte{0xB7, 0xF4, 0x23, 0xCE, 0x0E, 0x0C, 0x33, 0x56})
	iidIGraphicsCaptureItem         = guid(0x79C3F95B, 0x31F7, 0x4EC2, [8]byte{0xA4, 0x64, 0x63, 0x2E, 0xF5, 0xD3, 0x07, 0x60})
	iidFramePoolStatics2            = guid(0x589B103F, 0x6BBC, 0x5DF5, [8]byte{0xA9, 0x91, 0x02, 0xE2, 0x8B, 0x3B, 0x66, 0xD5})
	iidCaptureSession2              = guid(0x2C39AE40, 0x7D2E, 0x5044, [8]byte{0x80, 0x4E, 0x8B, 0x67, 0x99, 0xD4, 0xCF, 0x9E})
	iidCaptureSessionStatics        = guid(0x2224A540, 0x5974, 0x49AA, [8]byte{0xB2, 0x32, 0x08, 0x82, 0x53, 0x6F, 0x4C, 0xB5})
	iidIDirect3DDevice              = guid(0xA37624AB, 0x8D5F, 0x4650, [8]byte{0x9D, 0x3E, 0x9E, 0xAE, 0x3D, 0x9B, 0xC6, 0x70})
	iidIDirect3DDxgiInterfaceAccess = guid(0xA9B3D012, 0x3DF2, 0x4EE3, [8]byte{0xB8, 0xD1, 0x86, 0x95, 0xF4, 0x57, 0xD3, 0xC1})
	iidID3D11Texture2D              = guid(0x6F15AAF2, 0xD208, 0x4E89, [8]byte{0x9A, 0xB4, 0x48, 0x95, 0x35, 0xD3, 0x4F, 0x9C})
	iidIDXGIDevice                  = guid(0x54EC77FA, 0x1377, 0x44E6, [8]byte{0x8C, 0x32, 0x88, 0xFD, 0x5F, 0x44, 0xC8, 0x4C})
	iidIDXGIFactory1                = guid(0x770AAE78, 0xF26F, 0x4DBA, [8]byte{0xA8, 0x29, 0x25, 0x3C, 0x83, 0xD1, 0xB3, 0x87})
	iidID3D11VideoDevice            = guid(0x10EC4D5B, 0x975A, 0x4689, [8]byte{0xB9, 0xE4, 0xD0, 0xAA, 0xC3, 0x0F, 0xE3, 0x33})
	iidID3D11VideoContext           = guid(0x61F21C45, 0x3C0E, 0x4A74, [8]byte{0x9C, 0xEA, 0x67, 0x10, 0x0D, 0x9A, 0xD5, 0xE4})
	iidID3D11Multithread            = guid(0x9B7E4E00, 0x342C, 0x4106, [8]byte{0xA1, 0x9F, 0x4F, 0x27, 0x04, 0xF6, 0x89, 0xF0})
	clsNameGraphicsCaptureItem      = "Windows.Graphics.Capture.GraphicsCaptureItem"
	clsNameFramePool                = "Windows.Graphics.Capture.Direct3D11CaptureFramePool"
	clsNameGraphicsCaptureSession   = "Windows.Graphics.Capture.GraphicsCaptureSession"
)

var (
	combase                  = windows.NewLazySystemDLL("combase.dll")
	procRoInitialize         = combase.NewProc("RoInitialize")
	procRoUninitialize       = combase.NewProc("RoUninitialize")
	procRoGetActivation      = combase.NewProc("RoGetActivationFactory")
	procWindowsCreateString  = combase.NewProc("WindowsCreateString")
	procWindowsDeleteString  = combase.NewProc("WindowsDeleteString")
	dxgiDLL                  = windows.NewLazySystemDLL("dxgi.dll")
	procCreateDXGIFactory1   = dxgiDLL.NewProc("CreateDXGIFactory1")
	d3d11DLL                 = windows.NewLazySystemDLL("d3d11.dll")
	procD3D11CreateDevice    = d3d11DLL.NewProc("D3D11CreateDevice")
	procCreateD3DDeviceFromD = d3d11DLL.NewProc("CreateDirect3D11DeviceFromDXGIDevice")
)

const (
	roInitMultithreaded = 1
	rpcEChangedMode     = 0x80010106
	sFalse              = 1
	dxgiErrorNotFound   = 0x887A0002
)

// initThread joins the multithreaded apartment (and the WinRT runtime) on the
// current OS thread. The caller must have locked the goroutine to its thread.
// The returned func undoes it.
func initThread() func() {
	r, _, _ := procRoInitialize.Call(roInitMultithreaded)
	ok := int32(r) >= 0 // S_OK and S_FALSE both need a matching uninitialize
	return func() {
		if ok {
			procRoUninitialize.Call()
		}
	}
}

// hstring is a WinRT string; remember to free it.
type hstring uintptr

func newHString(s string) (hstring, error) {
	u, err := windows.UTF16FromString(s)
	if err != nil {
		return 0, err
	}
	var h hstring
	r, _, _ := procWindowsCreateString.Call(uintptr(unsafe.Pointer(&u[0])), uintptr(len(u)-1), uintptr(unsafe.Pointer(&h)))
	return h, hrErr("WindowsCreateString", r)
}

func (h hstring) free() {
	if h != 0 {
		procWindowsDeleteString.Call(uintptr(h))
	}
}

// activationFactory returns the factory of a runtime class as the given interface.
func activationFactory(class string, iid *windows.GUID) (comObj, error) {
	h, err := newHString(class)
	if err != nil {
		return comObj{}, err
	}
	defer h.free()
	var out unsafe.Pointer
	r, _, _ := procRoGetActivation.Call(uintptr(h), uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&out)))
	return comObj{out}, hrErr("RoGetActivationFactory("+class+")", r)
}
