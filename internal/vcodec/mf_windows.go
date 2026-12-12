//go:build windows

package vcodec

import (
	"runtime"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Media Foundation through raw COM vtables, same approach as internal/audio.
// Vtable slot numbers follow the Windows SDK headers (mfobjects.h,
// mftransform.h, icodecapi.h): IMFAttributes methods occupy slots 3..32 and
// IMFMediaType, IMFSample, IMFMediaEvent and IMFActivate continue from 33.

type comObj struct{ p unsafe.Pointer }

func (c comObj) isNil() bool { return c.p == nil }

func (c comObj) fn(slot int) uintptr { return (*(**[64]uintptr)(c.p))[slot] }

// call invokes a vtable method. The directive keeps pointers passed as uintptr
// alive and on the heap for the duration of the call.
//
//go:uintptrescapes
func (c comObj) call(slot int, args ...uintptr) uintptr {
	var buf [12]uintptr
	buf[0] = uintptr(c.p)
	n := copy(buf[1:], args)
	r, _, _ := syscall.SyscallN(c.fn(slot), buf[:n+1]...)
	return r
}

func (c comObj) release() {
	if c.p != nil {
		syscall.SyscallN(c.fn(2), uintptr(c.p))
	}
}

func (c comObj) query(iid *windows.GUID) (comObj, error) {
	var out unsafe.Pointer
	r := c.call(0, uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&out)))
	return comObj{out}, hrErr("QueryInterface", r)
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

// fourCC builds the GUID of a video subtype from its FOURCC.
func fourCC(c uint32) windows.GUID {
	return guid(c, 0, 0x10, [8]byte{0x80, 0x00, 0x00, 0xAA, 0x00, 0x38, 0x9B, 0x71})
}

var (
	iidIMFTransform          = guid(0xBF94C121, 0x5B05, 0x4E6F, [8]byte{0x80, 0x00, 0xBA, 0x59, 0x89, 0x61, 0x41, 0x4D})
	iidIMFMediaEventGen      = guid(0x2CD0BD52, 0xBCD5, 0x4B89, [8]byte{0xB6, 0x2C, 0xEA, 0xDC, 0x0C, 0x03, 0x1E, 0x7D})
	iidICodecAPI             = guid(0x901DB4C7, 0x31CE, 0x41A2, [8]byte{0x85, 0xDC, 0x8F, 0xA0, 0xBF, 0x41, 0xB8, 0xDA})
	iidID3D11Texture2D       = guid(0x6F15AAF2, 0xD208, 0x4E89, [8]byte{0x9A, 0xB4, 0x48, 0x95, 0x35, 0xD3, 0x4F, 0x9C})
	clsidMSH264Encoder       = guid(0x6CA50344, 0x051A, 0x4DED, [8]byte{0x97, 0x79, 0xA4, 0x33, 0x05, 0x16, 0x5E, 0x35})
	clsidMSH264Decoder       = guid(0x62CE7E72, 0x4C71, 0x4D20, [8]byte{0xB1, 0x5D, 0x45, 0x28, 0x31, 0xA8, 0x7D, 0x9D})
	guidMajorVideo           = guid(0x73646976, 0x0000, 0x0010, [8]byte{0x80, 0x00, 0x00, 0xAA, 0x00, 0x38, 0x9B, 0x71})
	guidSubtypeH264          = fourCC(0x34363248) // 'H264'
	guidSubtypeNV12          = fourCC(0x3231564E) // 'NV12'
	guidCategoryVideoEncoder = guid(0xF79EAC7D, 0xE545, 0x4387, [8]byte{0xBD, 0xEE, 0xD6, 0x47, 0xD7, 0xBD, 0xE4, 0x2A})

	keyAsyncUnlock    = guid(0xE5666D6B, 0x3422, 0x4EB6, [8]byte{0xA4, 0x21, 0xDA, 0x7D, 0xB1, 0xF8, 0xE2, 0x07})
	keyTransformAsync = guid(0xF81A699A, 0x649A, 0x497D, [8]byte{0x8C, 0x73, 0x29, 0xF8, 0xFE, 0xD6, 0xAD, 0x7A})
	keyFriendlyName   = guid(0x314FFBAE, 0x5B41, 0x4C95, [8]byte{0x9C, 0x19, 0x4E, 0x7D, 0x58, 0x6F, 0xAC, 0xE3})
	keyAdapterLUID    = guid(0x1D39518C, 0xE220, 0x4DA8, [8]byte{0xA0, 0x7F, 0xBA, 0x17, 0x25, 0x52, 0xD6, 0xB1})
	keyLowLatency     = guid(0x9C27891A, 0xED7A, 0x40E1, [8]byte{0x88, 0xE8, 0xB2, 0x27, 0x27, 0xA0, 0x24, 0xEE})

	keyMTMajor       = guid(0x48EBA18E, 0xF8C9, 0x4687, [8]byte{0xBF, 0x11, 0x0A, 0x74, 0xC9, 0xF9, 0x6A, 0x8F})
	keyMTSubtype     = guid(0xF7E34C9A, 0x42E8, 0x4714, [8]byte{0xB7, 0x4B, 0xCB, 0x29, 0xD7, 0x2C, 0x35, 0xE5})
	keyMTFrameSize   = guid(0x1652C33D, 0xD6B2, 0x4012, [8]byte{0xB8, 0x34, 0x72, 0x03, 0x08, 0x49, 0xA3, 0x7D})
	keyMTFrameRate   = guid(0xC459A2E8, 0x3D2C, 0x4E44, [8]byte{0xB1, 0x32, 0xFE, 0xE5, 0x15, 0x6C, 0x7B, 0xB0})
	keyMTAvgBitrate  = guid(0x20332624, 0xFB0D, 0x4D9E, [8]byte{0xBD, 0x0D, 0xCB, 0xF6, 0x78, 0x6C, 0x10, 0x2E})
	keyMTInterlace   = guid(0xE2724BB8, 0xE676, 0x4806, [8]byte{0xB4, 0xB2, 0xA8, 0xD6, 0xEF, 0xB4, 0x4C, 0xCD})
	keyMTProfile     = guid(0xAD76A80B, 0x2D5C, 0x4E0B, [8]byte{0xB3, 0x75, 0x64, 0xE5, 0x20, 0x13, 0x70, 0x36})
	keyMTPixelAspect = guid(0xC6376A1E, 0x8D0A, 0x4027, [8]byte{0xBE, 0x45, 0x6D, 0x9A, 0x0A, 0xD3, 0x9B, 0xB6})
	keyMTSeqHeader   = guid(0x3C036DE7, 0x3AD0, 0x4C9E, [8]byte{0x92, 0x16, 0xEE, 0x6D, 0x6A, 0xC2, 0x1C, 0xB3})
	keyMTStride      = guid(0x644B4E48, 0x1E02, 0x4516, [8]byte{0xB0, 0xEB, 0xC0, 0x1C, 0xA9, 0xD4, 0x9A, 0xC6})
	keyMTMinAperture = guid(0xD7388766, 0x18FE, 0x48C6, [8]byte{0xA1, 0x77, 0xEE, 0x89, 0x48, 0x67, 0xC8, 0xC4})

	capiRateControl = guid(0x1C0608E9, 0x370C, 0x4710, [8]byte{0x8A, 0x58, 0xCB, 0x61, 0x81, 0xC4, 0x24, 0x23})
	capiMeanBitrate = guid(0xF7222374, 0x2144, 0x4815, [8]byte{0xB5, 0x50, 0xA3, 0x7F, 0x8E, 0x12, 0xEE, 0x52})
	capiMaxBitrate  = guid(0x9651EAE4, 0x39B9, 0x4EBF, [8]byte{0x85, 0xEF, 0xD7, 0xF4, 0x44, 0xEC, 0x74, 0x65})
	capiBufferSize  = guid(0x0DB96574, 0xB6A4, 0x4C8B, [8]byte{0x81, 0x06, 0x37, 0x73, 0xDE, 0x03, 0x10, 0xCD})
	capiGOPSize     = guid(0x95F31B26, 0x95A4, 0x41AA, [8]byte{0x93, 0x03, 0x24, 0x6A, 0x7F, 0xC6, 0xEE, 0xF1})
	capiBPictures   = guid(0x8D390AAC, 0xDC5C, 0x4200, [8]byte{0xB5, 0x7F, 0x81, 0x4D, 0x04, 0xBA, 0xBA, 0xB2})
	capiForceKey    = guid(0x398C1B98, 0x8353, 0x475A, [8]byte{0x9E, 0xF2, 0x8F, 0x26, 0x5D, 0x26, 0x03, 0x45})
	capiLowLatency  = guid(0x9C27891A, 0xED7A, 0x40E1, [8]byte{0x88, 0xE8, 0xB2, 0x27, 0x27, 0xA0, 0x24, 0xEE})
	capiRealTime    = guid(0x143A0FF6, 0xA131, 0x43DA, [8]byte{0xB8, 0x1E, 0x98, 0xFB, 0xB8, 0xEC, 0x37, 0x8E})
	capiCommonLow   = guid(0x9D3ECD55, 0x89E8, 0x490A, [8]byte{0x97, 0x0A, 0x0C, 0x95, 0x48, 0xD5, 0xA5, 0x6E})
)

const (
	mfVersion = 0x00020070

	mftEnumHardware      = 0x4
	mftEnumSortAndFilter = 0x40
	mftEnumSyncMFT       = 0x1
	mftEnumAsyncMFT      = 0x2

	mftMsgFlush          = 0x0
	mftMsgDrain          = 0x1
	mftMsgSetD3DManager  = 0x2
	mftMsgBeginStreaming = 0x10000000
	mftMsgEndStreaming   = 0x10000001
	mftMsgEndOfStream    = 0x10000002
	mftMsgStartOfStream  = 0x10000003

	eventNeedInput = 601
	eventHaveOut   = 602
	eventDrainDone = 603

	mfEventNoWait = 1

	outputProvidesSamples = 0x100

	vtBool = 11
	vtUI4  = 19

	hrNeedMoreInput  = 0xC00D6D72
	hrStreamChange   = 0xC00D6D61
	hrNoEvents       = 0xC00D3E80
	hrNotAccepting   = 0xC00D36B5
	hrTypeNotSet     = 0xC00D6D60
	clsctxInproc     = 0x1
	interlaceProgres = 2
)

var (
	mfplat                = windows.NewLazySystemDLL("mfplat.dll")
	procMFStartup         = mfplat.NewProc("MFStartup")
	procMFShutdown        = mfplat.NewProc("MFShutdown")
	procMFCreateAttrs     = mfplat.NewProc("MFCreateAttributes")
	procMFCreateMediaType = mfplat.NewProc("MFCreateMediaType")
	procMFCreateSample    = mfplat.NewProc("MFCreateSample")
	procMFCreateMemBuffer = mfplat.NewProc("MFCreateMemoryBuffer")
	procMFTEnumEx         = mfplat.NewProc("MFTEnumEx")
	procMFTEnum2          = mfplat.NewProc("MFTEnum2")
	procMFCreateDXGIMgr   = mfplat.NewProc("MFCreateDXGIDeviceManager")
	procMFCreateDXGIBuf   = mfplat.NewProc("MFCreateDXGISurfaceBuffer")
	ole32                 = windows.NewLazySystemDLL("ole32.dll")
	procCoCreateInstance  = ole32.NewProc("CoCreateInstance")
)

var (
	mfMu    sync.Mutex
	mfUsers int
)

// startMF initializes Media Foundation (reference counted across encoders and
// decoders). Every successful call must be paired with stopMF.
func startMF() error {
	mfMu.Lock()
	defer mfMu.Unlock()
	if err := mfplat.Load(); err != nil {
		return ErrUnsupported
	}
	if mfUsers == 0 {
		r, _, _ := procMFStartup.Call(mfVersion, 0)
		if int32(r) < 0 {
			return &HRESULTError{Op: "MFStartup", HR: uint32(r)}
		}
	}
	mfUsers++
	return nil
}

func stopMF() {
	mfMu.Lock()
	defer mfMu.Unlock()
	if mfUsers > 0 {
		mfUsers--
		if mfUsers == 0 {
			procMFShutdown.Call()
		}
	}
}

// ---- worker thread ----

// worker runs Media Foundation calls on one OS thread that joined the COM MTA,
// so callers may use encoders and decoders from any goroutine.
type worker struct {
	jobs chan func()
	done chan struct{}
}

func newWorker() *worker {
	w := &worker{jobs: make(chan func()), done: make(chan struct{})}
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		err := windows.CoInitializeEx(0, windows.COINIT_MULTITHREADED)
		for f := range w.jobs {
			f()
		}
		if err == nil || err == syscall.Errno(1) {
			windows.CoUninitialize()
		}
		close(w.done)
	}()
	return w
}

// do runs f on the worker thread and waits for it. It reports false when the
// worker is already stopped.
func (w *worker) do(f func()) (ok bool) {
	defer func() {
		if recover() != nil { // send on closed channel after stop
			ok = false
		}
	}()
	fin := make(chan struct{})
	w.jobs <- func() { defer close(fin); f() }
	<-fin
	return true
}

func (w *worker) stop() {
	close(w.jobs)
	<-w.done
}

// ---- attribute and media type helpers ----

func createAttributes(n int) (comObj, error) {
	var p unsafe.Pointer
	r, _, _ := procMFCreateAttrs.Call(uintptr(unsafe.Pointer(&p)), uintptr(n))
	return comObj{p}, hrErr("MFCreateAttributes", r)
}

func (c comObj) setU32(key *windows.GUID, v uint32) error {
	return hrErr("SetUINT32", c.call(21, uintptr(unsafe.Pointer(key)), uintptr(v)))
}

func (c comObj) setU64(key *windows.GUID, v uint64) error {
	return hrErr("SetUINT64", c.call(22, uintptr(unsafe.Pointer(key)), uintptr(v)))
}

func (c comObj) setGUID(key, v *windows.GUID) error {
	return hrErr("SetGUID", c.call(24, uintptr(unsafe.Pointer(key)), uintptr(unsafe.Pointer(v))))
}

func (c comObj) setBlob(key *windows.GUID, b []byte) error {
	if len(b) == 0 {
		return nil
	}
	return hrErr("SetBlob", c.call(26, uintptr(unsafe.Pointer(key)), uintptr(unsafe.Pointer(&b[0])), uintptr(len(b))))
}

func (c comObj) getU32(key *windows.GUID) (uint32, error) {
	var v uint32
	r := c.call(7, uintptr(unsafe.Pointer(key)), uintptr(unsafe.Pointer(&v)))
	return v, hrErr("GetUINT32", r)
}

func (c comObj) getU64(key *windows.GUID) (uint64, error) {
	var v uint64
	r := c.call(8, uintptr(unsafe.Pointer(key)), uintptr(unsafe.Pointer(&v)))
	return v, hrErr("GetUINT64", r)
}

// getBlob returns a copy of a blob attribute.
func (c comObj) getBlob(key *windows.GUID) ([]byte, error) {
	var n uint32
	if err := hrErr("GetBlobSize", c.call(14, uintptr(unsafe.Pointer(key)), uintptr(unsafe.Pointer(&n)))); err != nil {
		return nil, err
	}
	if n == 0 || n > 1<<20 {
		return nil, nil
	}
	b := make([]byte, n)
	var got uint32
	if err := hrErr("GetBlob", c.call(15, uintptr(unsafe.Pointer(key)), uintptr(unsafe.Pointer(&b[0])), uintptr(n), uintptr(unsafe.Pointer(&got)))); err != nil {
		return nil, err
	}
	return b[:got], nil
}

// getString reads an allocated string attribute ("" when missing).
func (c comObj) getString(key *windows.GUID) string {
	var s *uint16
	var n uint32
	if c.call(13, uintptr(unsafe.Pointer(key)), uintptr(unsafe.Pointer(&s)), uintptr(unsafe.Pointer(&n))) != 0 || s == nil {
		return ""
	}
	defer windows.CoTaskMemFree(unsafe.Pointer(s))
	return windows.UTF16PtrToString(s)
}

func pack(hi, lo uint32) uint64 { return uint64(hi)<<32 | uint64(lo) }

// newVideoType builds a video media type.
func newVideoType(subtype *windows.GUID, w, h, fps int) (comObj, error) {
	var p unsafe.Pointer
	r, _, _ := procMFCreateMediaType.Call(uintptr(unsafe.Pointer(&p)))
	if err := hrErr("MFCreateMediaType", r); err != nil {
		return comObj{}, err
	}
	t := comObj{p}
	if w > 0 && h > 0 {
		t.setU64(&keyMTFrameSize, pack(uint32(w), uint32(h)))
	}
	if err := firstErr(
		t.setGUID(&keyMTMajor, &guidMajorVideo),
		t.setGUID(&keyMTSubtype, subtype),
		t.setU64(&keyMTFrameRate, pack(uint32(fps), 1)),
		t.setU64(&keyMTPixelAspect, pack(1, 1)),
		t.setU32(&keyMTInterlace, interlaceProgres),
	); err != nil {
		t.release()
		return comObj{}, err
	}
	return t, nil
}

func firstErr(errs ...error) error {
	for _, e := range errs {
		if e != nil {
			return e
		}
	}
	return nil
}

// ---- ICodecAPI ----

// variant is a 24-byte VARIANT holding a 32-bit value.
type variant struct {
	vt  uint16
	_   [3]uint16
	val uint64
	_   uint64
}

func (c comObj) capiSetU32(key *windows.GUID, v uint32) error {
	vr := variant{vt: vtUI4, val: uint64(v)}
	return hrErr("ICodecAPI.SetValue", c.call(9, uintptr(unsafe.Pointer(key)), uintptr(unsafe.Pointer(&vr))))
}

func (c comObj) capiSetBool(key *windows.GUID, v bool) error {
	vr := variant{vt: vtBool}
	if v {
		vr.val = 0xFFFF // VARIANT_TRUE
	}
	return hrErr("ICodecAPI.SetValue", c.call(9, uintptr(unsafe.Pointer(key)), uintptr(unsafe.Pointer(&vr))))
}

// ---- samples and buffers ----

// newSample wraps a fresh memory buffer of the given capacity in a sample.
func newSample(capacity int) (sample, buf comObj, err error) {
	var p unsafe.Pointer
	r, _, _ := procMFCreateSample.Call(uintptr(unsafe.Pointer(&p)))
	if err = hrErr("MFCreateSample", r); err != nil {
		return
	}
	sample = comObj{p}
	p = nil
	r, _, _ = procMFCreateMemBuffer.Call(uintptr(capacity), uintptr(unsafe.Pointer(&p)))
	if err = hrErr("MFCreateMemoryBuffer", r); err != nil {
		sample.release()
		return comObj{}, comObj{}, err
	}
	buf = comObj{p}
	if err = hrErr("AddBuffer", sample.call(42, uintptr(buf.p))); err != nil {
		sample.release()
		buf.release()
		return comObj{}, comObj{}, err
	}
	return sample, buf, nil
}

func (s comObj) setTimes(ts, dur int64) {
	s.call(36, uintptr(ts)) // SetSampleTime
	s.call(38, uintptr(dur))
}

// lock maps a media buffer. Callers must unlock.
func (b comObj) lock() (ptr unsafe.Pointer, maxLen, curLen uint32, err error) {
	r := b.call(3, uintptr(unsafe.Pointer(&ptr)), uintptr(unsafe.Pointer(&maxLen)), uintptr(unsafe.Pointer(&curLen)))
	return ptr, maxLen, curLen, hrErr("IMFMediaBuffer.Lock", r)
}

func (b comObj) unlock() { b.call(4) }

func (b comObj) setLen(n int) { b.call(6, uintptr(n)) }

// contiguous returns the single media buffer of a sample (a new reference).
func (s comObj) contiguous() (comObj, error) {
	var p unsafe.Pointer
	r := s.call(41, uintptr(unsafe.Pointer(&p)))
	return comObj{p}, hrErr("ConvertToContiguousBuffer", r)
}

// outputBuffer is MFT_OUTPUT_DATA_BUFFER.
type outputBuffer struct {
	StreamID uint32
	Sample   unsafe.Pointer
	Status   uint32
	Events   unsafe.Pointer
}

// streamInfo is MFT_OUTPUT_STREAM_INFO.
type streamInfo struct {
	Flags     uint32
	Size      uint32
	Alignment uint32
}

// processOutput runs IMFTransform::ProcessOutput once. sample may be nil when
// the transform provides its own. It returns the produced sample (a new
// reference, nil when none) and the raw HRESULT.
func processOutput(t comObj, sample comObj) (comObj, uint32) {
	ob := outputBuffer{Sample: sample.p}
	var status uint32
	r := t.call(25, 0, 1, uintptr(unsafe.Pointer(&ob)), uintptr(unsafe.Pointer(&status)))
	if ob.Events != nil {
		comObj{ob.Events}.release()
	}
	return comObj{ob.Sample}, uint32(r)
}
