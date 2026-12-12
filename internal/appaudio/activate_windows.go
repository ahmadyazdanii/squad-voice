//go:build windows

package appaudio

import (
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// virtualDeviceProcessLoopback is VIRTUAL_AUDIO_DEVICE_PROCESS_LOOPBACK
// (audioclientactivationparams.h).
const virtualDeviceProcessLoopback = `VAD\Process_Loopback`

const activateTimeout = 5 * time.Second

// activationParams is AUDIOCLIENT_ACTIVATION_PARAMS with the process loopback
// member of its union: ActivationType (AUDIOCLIENT_ACTIVATION_TYPE_PROCESS_LOOPBACK
// = 1), then AUDIOCLIENT_PROCESS_LOOPBACK_PARAMS { DWORD TargetProcessId;
// PROCESS_LOOPBACK_MODE ProcessLoopbackMode }. Three 4-byte members, 12 bytes;
// the header has no packing pragma and the enums are v1_enum (4 bytes).
type activationParams struct {
	ActivationType      uint32
	TargetProcessID     uint32
	ProcessLoopbackMode uint32
}

const activationTypeProcessLoopback = 1

// propVariantBlob is a PROPVARIANT (24 bytes on 64-bit Windows) holding a
// VT_BLOB: vt and three reserved words, then BLOB { ULONG cbSize; BYTE *pBlob }
// whose pointer is aligned to 8.
type propVariantBlob struct {
	vt       uint16
	reserved [3]uint16
	cbSize   uint32
	_        uint32
	pBlob    unsafe.Pointer
}

// ---- IActivateAudioInterfaceCompletionHandler in pure Go ----

// completionHandler is a COM object: a pointer to a vtable first, then our
// state. The vtable is built from syscall.NewCallback functions, which Windows
// may call on any thread (the runtime attaches foreign threads). The object is
// kept alive in a registry from creation until its last Release, so the
// pointer Windows holds stays valid; Go's heap does not move objects.
type completionHandler struct {
	vtbl  *handlerVtbl // must be the first field
	refs  atomic.Int32
	event windows.Handle // signalled by ActivateCompleted, closed with the last reference
}

// handlerVtbl is the vtable of IActivateAudioInterfaceCompletionHandler:
// IUnknown (QueryInterface, AddRef, Release) then ActivateCompleted.
type handlerVtbl struct {
	queryInterface    uintptr
	addRef            uintptr
	release           uintptr
	activateCompleted uintptr
}

var (
	handlers    sync.Map // *completionHandler -> struct{}: live objects
	handlerOnce sync.Once
	handlerVT   *handlerVtbl
)

func vtable() *handlerVtbl {
	handlerOnce.Do(func() {
		handlerVT = &handlerVtbl{
			queryInterface:    syscall.NewCallback(handlerQueryInterface),
			addRef:            syscall.NewCallback(handlerAddRef),
			release:           syscall.NewCallback(handlerRelease),
			activateCompleted: syscall.NewCallback(handlerActivateCompleted),
		}
	})
	return handlerVT
}

// newCompletionHandler returns a handler holding one reference (the caller's).
func newCompletionHandler() (*completionHandler, error) {
	ev, err := windows.CreateEvent(nil, 1, 0, nil) // manual reset: the waiter may come late
	if err != nil {
		return nil, err
	}
	h := &completionHandler{vtbl: vtable(), event: ev}
	h.refs.Store(1)
	handlers.Store(h, struct{}{})
	return h, nil
}

func (h *completionHandler) unknown() uintptr { return uintptr(unsafe.Pointer(h)) }

// Release drops one reference.
func (h *completionHandler) Release() { handlerRelease(h) }

// wait blocks until ActivateCompleted ran or the timeout passed.
func (h *completionHandler) wait(d time.Duration) bool {
	r, err := windows.WaitForSingleObject(h.event, uint32(d/time.Millisecond))
	return err == nil && r == windows.WAIT_OBJECT_0
}

// handlerQueryInterface answers IUnknown, IActivateAudioInterfaceCompletionHandler
// and IAgileObject. The last one matters: it tells COM the object may be called
// from any apartment without a proxy, which is what makes the completion call
// arrive on the thread that finishes the activation.
func handlerQueryInterface(this *completionHandler, riid *windows.GUID, ppv *unsafe.Pointer) uintptr {
	if ppv == nil {
		return hrInvalidArg
	}
	if riid != nil && (*riid == iidIUnknown || *riid == iidActivateHandler || *riid == iidIAgileObject) {
		this.refs.Add(1)
		*ppv = unsafe.Pointer(this)
		return 0
	}
	*ppv = nil
	return hrNoInterface
}

func handlerAddRef(this *completionHandler) uintptr { return uintptr(this.refs.Add(1)) }

func handlerRelease(this *completionHandler) uintptr {
	n := this.refs.Add(-1)
	if n == 0 {
		handlers.Delete(this)
		windows.CloseHandle(this.event)
	}
	return uintptr(max(n, 0))
}

// handlerActivateCompleted signals the waiting thread. The operation is not
// touched here: the waiter reads the result from the operation it got back
// from ActivateAudioInterfaceAsync.
func handlerActivateCompleted(this *completionHandler, _ uintptr) uintptr {
	windows.SetEvent(this.event)
	return 0
}

// pinned keeps the activation parameters on the heap and referenced until the
// activation is over, whatever Windows does with the pointers meanwhile.
var pinned sync.Map

// activateProcessLoopback creates an IAudioClient that captures the sound of
// the process tree of pid (include) or of everything else (exclude).
func activateProcessLoopback(pid uint32, mode Mode) (comObj, error) {
	params := new(activationParams)
	*params = activationParams{ActivationType: activationTypeProcessLoopback, TargetProcessID: pid, ProcessLoopbackMode: uint32(mode)}
	pv := new(propVariantBlob)
	*pv = propVariantBlob{vt: vtBlob, cbSize: uint32(unsafe.Sizeof(*params)), pBlob: unsafe.Pointer(params)}
	pinned.Store(pv, params)
	defer pinned.Delete(pv)

	h, err := newCompletionHandler()
	if err != nil {
		return comObj{}, err
	}
	defer h.Release() // ours; Windows holds its own while the call is running

	path, err := windows.UTF16PtrFromString(virtualDeviceProcessLoopback)
	if err != nil {
		return comObj{}, err
	}
	var op unsafe.Pointer
	r, _, _ := procAAIA.Call(uintptr(unsafe.Pointer(path)), uintptr(unsafe.Pointer(&iidIAudioClient)),
		uintptr(unsafe.Pointer(pv)), h.unknown(), uintptr(unsafe.Pointer(&op)))
	if err := hrErr("ActivateAudioInterfaceAsync", r); err != nil {
		return comObj{}, err
	}
	operation := comObj{op}
	defer operation.release()
	if !h.wait(activateTimeout) {
		return comObj{}, ErrActivateTimeout
	}
	// IActivateAudioInterfaceAsyncOperation::GetActivateResult (slot 3).
	var hr int32
	var unk unsafe.Pointer
	r, _, _ = syscall.Syscall(operation.fn(3), 3, uintptr(operation.p), uintptr(unsafe.Pointer(&hr)), uintptr(unsafe.Pointer(&unk)))
	if err := hrErr("GetActivateResult", r); err != nil {
		return comObj{}, err
	}
	if hr < 0 {
		return comObj{}, &HRESULTError{Op: "activating the process loopback client", HR: uint32(hr)}
	}
	u := comObj{unk}
	defer u.release()
	client, err := u.queryInterface(&iidIAudioClient)
	if err != nil {
		return comObj{}, err
	}
	return client, nil
}
