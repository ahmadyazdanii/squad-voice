//go:build windows

package appaudio

import (
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Direct COM vtable calls, in the style of internal/audio. Every IID and every
// vtable slot below was checked against the Windows SDK headers (mmdeviceapi.h,
// audioclient.h, audiopolicy.h, audioclientactivationparams.h of SDK
// 10.0.26100): the slot numbers count QueryInterface, AddRef and Release as
// 0, 1 and 2.

var (
	clsidMMDeviceEnumerator = windows.GUID{Data1: 0xBCDE0395, Data2: 0xE52F, Data3: 0x467C, Data4: [8]byte{0x8E, 0x3D, 0xC4, 0x57, 0x92, 0x91, 0x69, 0x2E}}
	iidIMMDeviceEnumerator  = windows.GUID{Data1: 0xA95664D2, Data2: 0x9614, Data3: 0x4F35, Data4: [8]byte{0xA7, 0x46, 0xDE, 0x8D, 0xB6, 0x36, 0x17, 0xE6}}
	iidIAudioClient         = windows.GUID{Data1: 0x1CB9AD4C, Data2: 0xDBFA, Data3: 0x4C32, Data4: [8]byte{0xB1, 0x78, 0xC2, 0xF5, 0x68, 0xA7, 0x03, 0xB2}}
	iidIAudioCaptureClient  = windows.GUID{Data1: 0xC8ADBD64, Data2: 0xE71E, Data3: 0x48A0, Data4: [8]byte{0xA4, 0xDE, 0x18, 0x5C, 0x39, 0x5C, 0xD3, 0x17}}

	iidIUnknown = windows.GUID{Data1: 0x00000000, Data2: 0x0000, Data3: 0x0000, Data4: [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}}
	// IAgileObject {94ea2b94-e9cc-49e0-c0ff-ee64ca8f5b90}
	iidIAgileObject = windows.GUID{Data1: 0x94EA2B94, Data2: 0xE9CC, Data3: 0x49E0, Data4: [8]byte{0xC0, 0xFF, 0xEE, 0x64, 0xCA, 0x8F, 0x5B, 0x90}}
	// IActivateAudioInterfaceCompletionHandler {41D949AB-9862-444A-80F6-C261334DA5EB}
	iidActivateHandler = windows.GUID{Data1: 0x41D949AB, Data2: 0x9862, Data3: 0x444A, Data4: [8]byte{0x80, 0xF6, 0xC2, 0x61, 0x33, 0x4D, 0xA5, 0xEB}}
	// IAudioSessionManager2 {77AA99A0-1BD6-484F-8BC7-2C654C9A9B6F}
	iidIAudioSessionManager2 = windows.GUID{Data1: 0x77AA99A0, Data2: 0x1BD6, Data3: 0x484F, Data4: [8]byte{0x8B, 0xC7, 0x2C, 0x65, 0x4C, 0x9A, 0x9B, 0x6F}}
	// IAudioSessionControl2 {bfb7ff88-7239-4fc9-8fa2-07c950be9c6d}
	iidIAudioSessionControl2 = windows.GUID{Data1: 0xBFB7FF88, Data2: 0x7239, Data3: 0x4FC9, Data4: [8]byte{0x8F, 0xA2, 0x07, 0xC9, 0x50, 0xBE, 0x9C, 0x6D}}
	subtypeIEEEFloat         = windows.GUID{Data1: 0x00000003, Data2: 0x0000, Data3: 0x0010, Data4: [8]byte{0x80, 0x00, 0x00, 0xAA, 0x00, 0x38, 0x9B, 0x71}}
)

const (
	eRender  = 0
	eConsole = 0

	deviceStateActive = 0x1
	clsctxAll         = 0x17

	audclntShareModeShared = 0

	// AUDCLNT_STREAMFLAGS_* (audiosessiontypes.h).
	streamFlagsLoopback      = 0x00020000
	streamFlagsEventCallback = 0x00040000

	bufferFlagsSilent = 0x2

	vtBlob = 65 // VT_BLOB

	hrNoInterface   = 0x80004002
	hrInvalidArg    = 0x80070057
	hrUnsupFormat   = 0x88890008 // AUDCLNT_E_UNSUPPORTED_FORMAT
	hrDeviceInvalid = 0x88890004 // AUDCLNT_E_DEVICE_INVALIDATED
)

var (
	ole32     = windows.NewLazySystemDLL("ole32.dll")
	procCoCr  = ole32.NewProc("CoCreateInstance")
	avrt      = windows.NewLazySystemDLL("avrt.dll")
	procAvSet = avrt.NewProc("AvSetMmThreadCharacteristicsW")
	procAvRev = avrt.NewProc("AvRevertMmThreadCharacteristics")
	mmdevapi  = windows.NewLazySystemDLL("mmdevapi.dll")
	procAAIA  = mmdevapi.NewProc("ActivateAudioInterfaceAsync")
)

// comObj is a COM interface pointer.
type comObj struct{ p unsafe.Pointer }

func (c comObj) nil() bool { return c.p == nil }

func (c comObj) fn(i int) uintptr { return (*(**[48]uintptr)(c.p))[i] }

func (c comObj) release() {
	if c.p != nil {
		syscall.Syscall(c.fn(2), 1, uintptr(c.p), 0, 0)
	}
}

// queryInterface asks for another interface of the object.
func (c comObj) queryInterface(iid *windows.GUID) (comObj, error) {
	var out unsafe.Pointer
	r, _, _ := syscall.Syscall(c.fn(0), 3, uintptr(c.p), uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&out)))
	return comObj{out}, hrErr("QueryInterface", r)
}

func hrErr(op string, hr uintptr) error {
	if int32(hr) >= 0 {
		return nil
	}
	return &HRESULTError{Op: op, HR: uint32(hr)}
}

// waveFormatExtensible is WAVEFORMATEXTENSIBLE (40 bytes; WAVEFORMATEX is 18
// packed bytes and the union that follows starts at 18). layout_windows_test.go
// asserts the offsets.
type waveFormatExtensible struct {
	FormatTag      uint16
	Channels       uint16
	SamplesPerSec  uint32
	AvgBytesPerSec uint32
	BlockAlign     uint16
	BitsPerSample  uint16
	CbSize         uint16
	ValidBits      uint16
	ChannelMask    uint32
	SubFormat      windows.GUID
}

// floatFormat is 48 kHz stereo IEEE float, the format of the frames.
func floatFormat() waveFormatExtensible {
	return waveFormatExtensible{
		FormatTag: 0xFFFE, Channels: Channels, SamplesPerSec: SampleRate,
		AvgBytesPerSec: SampleRate * Channels * 4, BlockAlign: Channels * 4, BitsPerSample: 32,
		CbSize: 22, ValidBits: 32, ChannelMask: 0x3, SubFormat: subtypeIEEEFloat,
	}
}

// pcm16Format is 48 kHz stereo 16-bit PCM, plain WAVEFORMATEX (the fallback).
func pcm16Format() waveFormatExtensible {
	return waveFormatExtensible{
		FormatTag: 1, Channels: Channels, SamplesPerSec: SampleRate,
		AvgBytesPerSec: SampleRate * Channels * 2, BlockAlign: Channels * 2, BitsPerSample: 16,
	}
}

// ---- IMMDeviceEnumerator / IMMDeviceCollection / IMMDevice ----

func createEnumerator() (comObj, error) {
	var p unsafe.Pointer
	r, _, _ := procCoCr.Call(uintptr(unsafe.Pointer(&clsidMMDeviceEnumerator)), 0, clsctxAll, uintptr(unsafe.Pointer(&iidIMMDeviceEnumerator)), uintptr(unsafe.Pointer(&p)))
	return comObj{p}, hrErr("CoCreateInstance(MMDeviceEnumerator)", r)
}

func (e comObj) enumAudioEndpoints(flow int) (comObj, error) {
	var coll unsafe.Pointer
	r, _, _ := syscall.Syscall6(e.fn(3), 4, uintptr(e.p), uintptr(flow), deviceStateActive, uintptr(unsafe.Pointer(&coll)), 0, 0)
	return comObj{coll}, hrErr("EnumAudioEndpoints", r)
}

func (c comObj) count() (int, error) {
	var n uint32
	r, _, _ := syscall.Syscall(c.fn(3), 2, uintptr(c.p), uintptr(unsafe.Pointer(&n)), 0)
	return int(n), hrErr("GetCount", r)
}

func (c comObj) item(i int) (comObj, error) {
	var dev unsafe.Pointer
	r, _, _ := syscall.Syscall(c.fn(4), 3, uintptr(c.p), uintptr(i), uintptr(unsafe.Pointer(&dev)))
	return comObj{dev}, hrErr("IMMDeviceCollection.Item", r)
}

// activate is IMMDevice::Activate (slot 3).
func (d comObj) activate(iid *windows.GUID) (comObj, error) {
	var out unsafe.Pointer
	r, _, _ := syscall.Syscall6(d.fn(3), 5, uintptr(d.p), uintptr(unsafe.Pointer(iid)), clsctxAll, 0, uintptr(unsafe.Pointer(&out)), 0)
	return comObj{out}, hrErr("IMMDevice.Activate", r)
}

// ---- IAudioClient (slots 3..14) ----

func (a comObj) initialize(flags uint32, durationHNS int64, f *waveFormatExtensible) error {
	r, _, _ := syscall.Syscall9(a.fn(3), 7, uintptr(a.p), audclntShareModeShared, uintptr(flags), uintptr(durationHNS), 0, uintptr(unsafe.Pointer(f)), 0, 0, 0)
	return hrErr("IAudioClient.Initialize", r)
}

func (a comObj) start() error {
	r, _, _ := syscall.Syscall(a.fn(10), 1, uintptr(a.p), 0, 0)
	return hrErr("IAudioClient.Start", r)
}

func (a comObj) stop() { syscall.Syscall(a.fn(11), 1, uintptr(a.p), 0, 0) }

func (a comObj) setEventHandle(h windows.Handle) error {
	r, _, _ := syscall.Syscall(a.fn(13), 2, uintptr(a.p), uintptr(h), 0)
	return hrErr("IAudioClient.SetEventHandle", r)
}

func (a comObj) getService(iid *windows.GUID) (comObj, error) {
	var out unsafe.Pointer
	r, _, _ := syscall.Syscall(a.fn(14), 3, uintptr(a.p), uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&out)))
	return comObj{out}, hrErr("IAudioClient.GetService", r)
}

// ---- IAudioCaptureClient (slots 3..5) ----

func (c comObj) capGetBuffer(data *unsafe.Pointer, frames, flags *uint32) uintptr {
	r, _, _ := syscall.Syscall6(c.fn(3), 6, uintptr(c.p), uintptr(unsafe.Pointer(data)), uintptr(unsafe.Pointer(frames)), uintptr(unsafe.Pointer(flags)), 0, 0)
	return r
}

func (c comObj) capRelease(frames uint32) uintptr {
	r, _, _ := syscall.Syscall(c.fn(4), 2, uintptr(c.p), uintptr(frames), 0)
	return r
}

func (c comObj) nextPacketSize(n *uint32) uintptr {
	r, _, _ := syscall.Syscall(c.fn(5), 2, uintptr(c.p), uintptr(unsafe.Pointer(n)), 0)
	return r
}

// ---- thread setup ----

// initThread locks the goroutine to its OS thread, joins the COM MTA and
// registers with MMCSS ("Pro Audio"), like the audio threads of the voice
// path. The returned func undoes all of it.
func initThread() func() {
	runtime.LockOSThread()
	comErr := windows.CoInitializeEx(0, windows.COINIT_MULTITHREADED)
	var task uint32
	var h uintptr
	if name, err := windows.UTF16PtrFromString("Pro Audio"); err == nil {
		h, _, _ = procAvSet.Call(uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(&task)))
	}
	return func() {
		if h != 0 {
			procAvRev.Call(h)
		}
		if comErr == nil || comErr == syscall.Errno(1) { // S_OK or S_FALSE both need a matching uninit
			windows.CoUninitialize()
		}
		runtime.UnlockOSThread()
	}
}

// Supported reports whether per-process capture works on this system:
// Windows 10 build 19041 or newer, with ActivateAudioInterfaceAsync present.
func Supported() bool {
	v := windows.RtlGetVersion()
	if v.MajorVersion < 10 || (v.MajorVersion == 10 && v.BuildNumber < MinBuild) {
		return false
	}
	return procAAIA.Find() == nil
}
