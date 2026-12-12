//go:build windows

package media

import (
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Direct COM and WinRT vtable calls, in the style of internal/appaudio. Every
// IID and vtable slot below was checked against the Windows SDK headers
// (windows.media.control.h, windows.storage.streams.h, asyncinfo.h of SDK
// 10.0.26100). Slot numbers count from 0; IUnknown has 3 methods and IInspectable
// adds GetIids, GetRuntimeClassName and GetTrustLevel, so the first method of a
// WinRT interface is slot 6.

var (
	// IGlobalSystemMediaTransportControlsSessionManagerStatics
	iidManagerStatics = windows.GUID{Data1: 0x2050C4EE, Data2: 0x11A0, Data3: 0x57DE, Data4: [8]byte{0xAE, 0xD7, 0xC9, 0x7C, 0x70, 0x33, 0x82, 0x45}}
	// IAsyncInfo {00000036-0000-0000-C000-000000000046}
	iidAsyncInfo = windows.GUID{Data1: 0x36, Data4: [8]byte{0xC0, 0, 0, 0, 0, 0, 0, 0x46}}
	// IRandomAccessStreamReference {33EE3134-1DD6-4E3A-8067-D1C162E8642B}
	iidStreamRef = windows.GUID{Data1: 0x33EE3134, Data2: 0x1DD6, Data3: 0x4E3A, Data4: [8]byte{0x80, 0x67, 0xD1, 0xC1, 0x62, 0xE8, 0x64, 0x2B}}
	// IRandomAccessStream {905A0FE1-BC53-11DF-8C49-001E4FC686DA}
	iidRandomAccessStream = windows.GUID{Data1: 0x905A0FE1, Data2: 0xBC53, Data3: 0x11DF, Data4: [8]byte{0x8C, 0x49, 0x00, 0x1E, 0x4F, 0xC6, 0x86, 0xDA}}
	// IStream {0000000C-0000-0000-C000-000000000046}
	iidStream = windows.GUID{Data1: 0xC, Data4: [8]byte{0xC0, 0, 0, 0, 0, 0, 0, 0x46}}
)

const managerClass = "Windows.Media.Control.GlobalSystemMediaTransportControlsSessionManager"

var (
	combase                = windows.NewLazySystemDLL("combase.dll")
	procRoGetActivation    = combase.NewProc("RoGetActivationFactory")
	procWindowsCreateStr   = combase.NewProc("WindowsCreateString")
	procWindowsDeleteStr   = combase.NewProc("WindowsDeleteString")
	procWindowsGetStrBuf   = combase.NewProc("WindowsGetStringRawBuffer")
	shcore                 = windows.NewLazySystemDLL("shcore.dll")
	procCreateStreamOverRA = shcore.NewProc("CreateStreamOverRandomAccessStream")
)

// comObj is a COM interface pointer.
type comObj struct{ p unsafe.Pointer }

func (c comObj) fn(i int) uintptr { return (*(**[32]uintptr)(c.p))[i] }

func (c comObj) release() {
	if c.p != nil {
		syscall.Syscall(c.fn(2), 1, uintptr(c.p), 0, 0)
	}
}

func hrErr(op string, hr uintptr) error {
	if int32(hr) >= 0 {
		return nil
	}
	return &HRESULTError{Op: op, HR: uint32(hr)}
}

// HRESULTError is a failed COM call.
type HRESULTError struct {
	Op string
	HR uint32
}

func (e *HRESULTError) Error() string {
	return "media: " + e.Op + " failed: HRESULT 0x" + hex8(e.HR)
}

func hex8(v uint32) string {
	const d = "0123456789ABCDEF"
	var b [8]byte
	for i := 7; i >= 0; i-- {
		b[i] = d[v&15]
		v >>= 4
	}
	return string(b[:])
}

func (c comObj) queryInterface(iid *windows.GUID) (comObj, error) {
	var out unsafe.Pointer
	r, _, _ := syscall.Syscall(c.fn(0), 3, uintptr(c.p), uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&out)))
	return comObj{out}, hrErr("QueryInterface", r)
}

// call1 calls method slot with one out-parameter pointer.
func (c comObj) call1(slot int, op string, out unsafe.Pointer) error {
	r, _, _ := syscall.Syscall(c.fn(slot), 2, uintptr(c.p), uintptr(out), 0)
	return hrErr(op, r)
}

// obj calls a method with one out interface pointer.
func (c comObj) obj(slot int, op string) (comObj, error) {
	var out unsafe.Pointer
	err := c.call1(slot, op, unsafe.Pointer(&out))
	return comObj{out}, err
}

// str calls a method with one out HSTRING (a property getter) and returns it
// as a Go string.
func (c comObj) str(slot int, op string) (string, error) {
	var h uintptr
	if err := c.call1(slot, op, unsafe.Pointer(&h)); err != nil {
		return "", err
	}
	return takeHString(h), nil
}

// takeHString converts and frees an HSTRING.
func takeHString(h uintptr) string {
	if h == 0 {
		return ""
	}
	var n uint32
	p, _, _ := procWindowsGetStrBuf.Call(h, uintptr(unsafe.Pointer(&n)))
	buf := *(*unsafe.Pointer)(unsafe.Pointer(&p)) // the pointer Windows returned, not Go memory
	s := ""
	if buf != nil && n > 0 {
		s = windows.UTF16ToString(unsafe.Slice((*uint16)(buf), n))
	}
	procWindowsDeleteStr.Call(h)
	return s
}

// await polls the IAsyncInfo of an asynchronous operation until it finished
// (status 1, Completed) or the timeout passed. No delegate is involved.
func await(op comObj, timeout time.Duration) error {
	info, err := op.queryInterface(&iidAsyncInfo)
	if err != nil {
		return err
	}
	defer info.release()
	deadline := time.Now().Add(timeout)
	for {
		var status int32
		if err := info.call1(7, "IAsyncInfo.get_Status", unsafe.Pointer(&status)); err != nil {
			return err
		}
		switch status {
		case 0: // Started
			if time.Now().After(deadline) {
				syscall.Syscall(info.fn(9), 1, uintptr(info.p), 0, 0) // Cancel
				return ErrTimeout
			}
			time.Sleep(4 * time.Millisecond)
		case 1:
			return nil
		default:
			var code int32
			info.call1(8, "IAsyncInfo.get_ErrorCode", unsafe.Pointer(&code))
			return &HRESULTError{Op: "asynchronous operation", HR: uint32(code)}
		}
	}
}

// results is IAsyncOperation<T>::GetResults (slot 8) for a pointer result.
func results(op comObj) (comObj, error) { return op.obj(8, "GetResults") }
