//go:build windows

package audio

import (
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Direct COM vtable calls. go-wca is not used: it needs go-ole, which is not in
// go.sum, and its struct layouts would have to be re-verified anyway.

var (
	clsidMMDeviceEnumerator = windows.GUID{Data1: 0xBCDE0395, Data2: 0xE52F, Data3: 0x467C, Data4: [8]byte{0x8E, 0x3D, 0xC4, 0x57, 0x92, 0x91, 0x69, 0x2E}}
	iidIMMDeviceEnumerator  = windows.GUID{Data1: 0xA95664D2, Data2: 0x9614, Data3: 0x4F35, Data4: [8]byte{0xA7, 0x46, 0xDE, 0x8D, 0xB6, 0x36, 0x17, 0xE6}}
	iidIAudioClient         = windows.GUID{Data1: 0x1CB9AD4C, Data2: 0xDBFA, Data3: 0x4C32, Data4: [8]byte{0xB1, 0x78, 0xC2, 0xF5, 0x68, 0xA7, 0x03, 0xB2}}
	iidIAudioCaptureClient  = windows.GUID{Data1: 0xC8ADBD64, Data2: 0xE71E, Data3: 0x48A0, Data4: [8]byte{0xA4, 0xDE, 0x18, 0x5C, 0x39, 0x5C, 0xD3, 0x17}}
	iidIAudioRenderClient   = windows.GUID{Data1: 0xF294ACFC, Data2: 0x3146, Data3: 0x4483, Data4: [8]byte{0xA7, 0xBF, 0xAD, 0xDC, 0xA7, 0xC2, 0x60, 0xE2}}
	subtypeIEEEFloat        = windows.GUID{Data1: 0x00000003, Data2: 0x0000, Data3: 0x0010, Data4: [8]byte{0x80, 0x00, 0x00, 0xAA, 0x00, 0x38, 0x9B, 0x71}}
	// PKEY_Device_FriendlyName {a45c254e-df1c-4efd-8020-67d146a850e0}, 14
	// PKEY_AudioEndpoint_FormFactor {1da5d803-d492-4edd-8c23-e0c0ffee7f0e}, 0
	keyFormFactor   = propertyKey{GUID: windows.GUID{Data1: 0x1DA5D803, Data2: 0xD492, Data3: 0x4EDD, Data4: [8]byte{0x8C, 0x23, 0xE0, 0xC0, 0xFF, 0xEE, 0x7F, 0x0E}}, PID: 0}
	keyFriendlyName = propertyKey{GUID: windows.GUID{Data1: 0xA45C254E, Data2: 0xDF1C, Data3: 0x4EFD, Data4: [8]byte{0x80, 0x20, 0x67, 0xD1, 0x46, 0xA8, 0x50, 0xE0}}, PID: 14}
)

const (
	eRender  = 0
	eCapture = 1
	eConsole = 0

	deviceStateActive = 0x1

	clsctxAll = 0x17

	audclntShareModeShared       = 0
	streamFlagsLoopback          = 0x00020000
	streamFlagsEventCallback     = 0x00040000
	streamFlagsAutoConvertPCM    = 0x80000000
	streamFlagsSrcDefaultQuality = 0x08000000

	bufferFlagsDataDiscontinuity = 0x1
	bufferFlagsSilent            = 0x2

	vtLPWSTR = 31
	vtUI4    = 19

	waitObject0 = 0
	waitTimeout = 0x102
)

type propertyKey struct {
	GUID windows.GUID
	PID  uint32
}

// waveFormatExtensible is WAVEFORMATEXTENSIBLE. Its natural Go layout equals the
// 40-byte C layout (WAVEFORMATEX is 18 packed bytes, so the union starts at 18);
// layout_windows_test.go asserts the offsets.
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

func floatFormat(channels int) waveFormatExtensible {
	mask := uint32(0x4) // FRONT_CENTER
	if channels == 2 {
		mask = 0x3
	}
	return waveFormatExtensible{
		FormatTag:      0xFFFE, // WAVE_FORMAT_EXTENSIBLE
		Channels:       uint16(channels),
		SamplesPerSec:  SampleRate,
		AvgBytesPerSec: uint32(SampleRate * channels * 4),
		BlockAlign:     uint16(channels * 4),
		BitsPerSample:  32,
		CbSize:         22,
		ValidBits:      32,
		ChannelMask:    mask,
		SubFormat:      subtypeIEEEFloat,
	}
}

// propVariant is PROPVARIANT on 64-bit Windows (24 bytes).
type propVariant struct {
	vt   uint16
	_    [3]uint16
	ptr  unsafe.Pointer
	_pad uintptr
}

// comObj is a COM interface pointer. p is held as unsafe.Pointer so that the
// vtable can be read without uintptr->Pointer conversions.
type comObj struct{ p unsafe.Pointer }

func (c comObj) nil() bool { return c.p == nil }

func (c comObj) fn(i int) uintptr { return (*(**[48]uintptr)(c.p))[i] }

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

// ---- IMMDeviceEnumerator ----

func createEnumerator() (comObj, error) {
	var p unsafe.Pointer
	r, _, _ := procCoCreate.Call(uintptr(unsafe.Pointer(&clsidMMDeviceEnumerator)), 0, clsctxAll, uintptr(unsafe.Pointer(&iidIMMDeviceEnumerator)), uintptr(unsafe.Pointer(&p)))
	return comObj{p}, hrErr("CoCreateInstance(MMDeviceEnumerator)", r)
}

func (e comObj) enumAudioEndpoints(flow int) (comObj, error) {
	var coll unsafe.Pointer
	r, _, _ := syscall.Syscall6(e.fn(3), 4, uintptr(e.p), uintptr(flow), deviceStateActive, uintptr(unsafe.Pointer(&coll)), 0, 0)
	return comObj{coll}, hrErr("EnumAudioEndpoints", r)
}

func (e comObj) getDefaultEndpoint(flow int) (comObj, error) {
	var dev unsafe.Pointer
	r, _, _ := syscall.Syscall6(e.fn(4), 4, uintptr(e.p), uintptr(flow), eConsole, uintptr(unsafe.Pointer(&dev)), 0, 0)
	return comObj{dev}, hrErr("GetDefaultAudioEndpoint", r)
}

func (e comObj) getDevice(id *uint16) (comObj, error) {
	var dev unsafe.Pointer
	r, _, _ := syscall.Syscall(e.fn(5), 3, uintptr(e.p), uintptr(unsafe.Pointer(id)), uintptr(unsafe.Pointer(&dev)))
	return comObj{dev}, hrErr("GetDevice", r)
}

// ---- IMMDeviceCollection ----

func (c comObj) count() (int, error) {
	var n uint32
	r, _, _ := syscall.Syscall(c.fn(3), 2, uintptr(c.p), uintptr(unsafe.Pointer(&n)), 0)
	return int(n), hrErr("IMMDeviceCollection.GetCount", r)
}

func (c comObj) item(i int) (comObj, error) {
	var dev unsafe.Pointer
	r, _, _ := syscall.Syscall(c.fn(4), 3, uintptr(c.p), uintptr(i), uintptr(unsafe.Pointer(&dev)))
	return comObj{dev}, hrErr("IMMDeviceCollection.Item", r)
}

// ---- IMMDevice ----

func (d comObj) activate(iid *windows.GUID) (comObj, error) {
	var out unsafe.Pointer
	r, _, _ := syscall.Syscall6(d.fn(3), 5, uintptr(d.p), uintptr(unsafe.Pointer(iid)), clsctxAll, 0, uintptr(unsafe.Pointer(&out)), 0)
	return comObj{out}, hrErr("IMMDevice.Activate", r)
}

func (d comObj) id() (string, error) {
	var s *uint16
	r, _, _ := syscall.Syscall(d.fn(5), 2, uintptr(d.p), uintptr(unsafe.Pointer(&s)), 0)
	if err := hrErr("IMMDevice.GetId", r); err != nil {
		return "", err
	}
	defer windows.CoTaskMemFree(unsafe.Pointer(s))
	return windows.UTF16PtrToString(s), nil
}

// friendlyName is best effort; it returns "" on failure.
func (d comObj) friendlyName() string {
	var ps unsafe.Pointer
	const stgmRead = 0
	r, _, _ := syscall.Syscall(d.fn(4), 3, uintptr(d.p), stgmRead, uintptr(unsafe.Pointer(&ps)))
	if int32(r) < 0 {
		return ""
	}
	store := comObj{ps}
	defer store.release()
	var pv propVariant
	r, _, _ = syscall.Syscall(store.fn(5), 3, uintptr(store.p), uintptr(unsafe.Pointer(&keyFriendlyName)), uintptr(unsafe.Pointer(&pv)))
	if int32(r) < 0 || pv.vt != vtLPWSTR || pv.ptr == nil {
		return ""
	}
	name := windows.UTF16PtrToString((*uint16)(pv.ptr))
	propVariantClear(&pv)
	return name
}

// formFactor reads PKEY_AudioEndpoint_FormFactor (an EndpointFormFactor value).
func (d comObj) formFactor() (FormFactor, error) {
	var ps unsafe.Pointer
	const stgmRead = 0
	r, _, _ := syscall.Syscall(d.fn(4), 3, uintptr(d.p), stgmRead, uintptr(unsafe.Pointer(&ps)))
	if err := hrErr("IMMDevice.OpenPropertyStore", r); err != nil {
		return FormFactorUnknown, err
	}
	store := comObj{ps}
	defer store.release()
	var pv propVariant
	r, _, _ = syscall.Syscall(store.fn(5), 3, uintptr(store.p), uintptr(unsafe.Pointer(&keyFormFactor)), uintptr(unsafe.Pointer(&pv)))
	if err := hrErr("IPropertyStore.GetValue", r); err != nil {
		return FormFactorUnknown, err
	}
	defer propVariantClear(&pv)
	if pv.vt != vtUI4 {
		return FormFactorUnknown, nil
	}
	// A VT_UI4 keeps its value in the first 4 bytes of the union.
	return FormFactor(*(*uint32)(unsafe.Pointer(&pv.ptr))), nil
}

var (
	ole32         = windows.NewLazySystemDLL("ole32.dll")
	procCoCreate  = ole32.NewProc("CoCreateInstance")
	procPropClear = ole32.NewProc("PropVariantClear")
	avrt          = windows.NewLazySystemDLL("avrt.dll")
	procAvSet     = avrt.NewProc("AvSetMmThreadCharacteristicsW")
	procAvRevert  = avrt.NewProc("AvRevertMmThreadCharacteristics")
)

func propVariantClear(pv *propVariant) {
	procPropClear.Call(uintptr(unsafe.Pointer(pv)))
}

// ---- IAudioClient ----

func (a comObj) initialize(flags uint32, durationHNS int64, f *waveFormatExtensible) error {
	r, _, _ := syscall.Syscall9(a.fn(3), 7, uintptr(a.p), audclntShareModeShared, uintptr(flags), uintptr(durationHNS), 0, uintptr(unsafe.Pointer(f)), 0, 0, 0)
	return hrErr("IAudioClient.Initialize", r)
}

func (a comObj) bufferSize() (uint32, error) {
	var n uint32
	r, _, _ := syscall.Syscall(a.fn(4), 2, uintptr(a.p), uintptr(unsafe.Pointer(&n)), 0)
	return n, hrErr("IAudioClient.GetBufferSize", r)
}

func (a comObj) currentPadding() (uint32, error) {
	var n uint32
	r, _, _ := syscall.Syscall(a.fn(6), 2, uintptr(a.p), uintptr(unsafe.Pointer(&n)), 0)
	return n, hrErr("IAudioClient.GetCurrentPadding", r)
}

func (a comObj) start() error {
	r, _, _ := syscall.Syscall(a.fn(10), 1, uintptr(a.p), 0, 0)
	return hrErr("IAudioClient.Start", r)
}

func (a comObj) stop() {
	syscall.Syscall(a.fn(11), 1, uintptr(a.p), 0, 0)
}

func (a comObj) setEventHandle(h windows.Handle) error {
	r, _, _ := syscall.Syscall(a.fn(13), 2, uintptr(a.p), uintptr(h), 0)
	return hrErr("IAudioClient.SetEventHandle", r)
}

func (a comObj) getService(iid *windows.GUID) (comObj, error) {
	var out unsafe.Pointer
	r, _, _ := syscall.Syscall(a.fn(14), 3, uintptr(a.p), uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&out)))
	return comObj{out}, hrErr("IAudioClient.GetService", r)
}

// ---- IAudioCaptureClient ----

// getBuffer returns the packet; frames==0 with nil error means empty.
func (c comObj) capGetBuffer(data *unsafe.Pointer, frames, flags *uint32) uintptr {
	r, _, _ := syscall.Syscall6(c.fn(3), 6, uintptr(c.p), uintptr(unsafe.Pointer(data)), uintptr(unsafe.Pointer(frames)), uintptr(unsafe.Pointer(flags)), 0, 0)
	return r
}

// capGetBufferTS is capGetBuffer that also returns the device position and the
// QPC time (100 ns units) of the first frame.
func (c comObj) capGetBufferTS(data *unsafe.Pointer, frames, flags *uint32, devPos, qpc *uint64) uintptr {
	r, _, _ := syscall.Syscall6(c.fn(3), 6, uintptr(c.p), uintptr(unsafe.Pointer(data)), uintptr(unsafe.Pointer(frames)), uintptr(unsafe.Pointer(flags)), uintptr(unsafe.Pointer(devPos)), uintptr(unsafe.Pointer(qpc)))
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

// ---- IAudioRenderClient ----

func (c comObj) renGetBuffer(frames uint32, data *unsafe.Pointer) uintptr {
	r, _, _ := syscall.Syscall(c.fn(3), 3, uintptr(c.p), uintptr(frames), uintptr(unsafe.Pointer(data)))
	return r
}

func (c comObj) renRelease(frames, flags uint32) uintptr {
	r, _, _ := syscall.Syscall(c.fn(4), 3, uintptr(c.p), uintptr(frames), uintptr(flags))
	return r
}

// ---- thread setup ----

// initAudioThread locks the goroutine to its OS thread, joins the COM MTA and
// registers with MMCSS ("Pro Audio"). The returned func undoes all of it.
func initAudioThread() func() {
	runtime.LockOSThread()
	comErr := windows.CoInitializeEx(0, windows.COINIT_MULTITHREADED)
	var task uint32
	var h uintptr
	if name, err := windows.UTF16PtrFromString("Pro Audio"); err == nil {
		h, _, _ = procAvSet.Call(uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(&task)))
	}
	return func() {
		if h != 0 {
			procAvRevert.Call(h)
		}
		if comErr == nil || comErr == syscall.Errno(1) { // S_OK or S_FALSE both need a matching uninit
			windows.CoUninitialize()
		}
		runtime.UnlockOSThread()
	}
}
