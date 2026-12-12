//go:build windows

package appaudio

import (
	"os"
	"runtime"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The Go structs must have exactly the C layout the SDK headers give.
func TestLayoutsMatchTheSDK(t *testing.T) {
	var p activationParams
	if unsafe.Sizeof(p) != 12 || unsafe.Offsetof(p.TargetProcessID) != 4 || unsafe.Offsetof(p.ProcessLoopbackMode) != 8 {
		t.Fatalf("AUDIOCLIENT_ACTIVATION_PARAMS: size %d, pid at %d, mode at %d (want 12, 4, 8)",
			unsafe.Sizeof(p), unsafe.Offsetof(p.TargetProcessID), unsafe.Offsetof(p.ProcessLoopbackMode))
	}
	var v propVariantBlob
	if unsafe.Sizeof(v) != 24 || unsafe.Offsetof(v.cbSize) != 8 || unsafe.Offsetof(v.pBlob) != 16 {
		t.Fatalf("PROPVARIANT(VT_BLOB): size %d, cbSize at %d, pBlob at %d (want 24, 8, 16)",
			unsafe.Sizeof(v), unsafe.Offsetof(v.cbSize), unsafe.Offsetof(v.pBlob))
	}
	var w waveFormatExtensible
	if unsafe.Sizeof(w) != 40 || unsafe.Offsetof(w.CbSize) != 16 || unsafe.Offsetof(w.ValidBits) != 18 ||
		unsafe.Offsetof(w.ChannelMask) != 20 || unsafe.Offsetof(w.SubFormat) != 24 {
		t.Fatalf("WAVEFORMATEXTENSIBLE: size %d", unsafe.Sizeof(w))
	}
	var vt handlerVtbl
	if unsafe.Sizeof(vt) != 4*unsafe.Sizeof(uintptr(0)) || unsafe.Offsetof(vt.activateCompleted) != 3*unsafe.Sizeof(uintptr(0)) {
		t.Fatal("handler vtable layout")
	}
	var h completionHandler
	if unsafe.Offsetof(h.vtbl) != 0 {
		t.Fatal("the vtable pointer must be the first field of the COM object")
	}
	// The GUID values (checked against the SDK headers).
	for _, c := range []struct {
		g    windows.GUID
		want string
	}{
		{iidActivateHandler, "{41D949AB-9862-444A-80F6-C261334DA5EB}"},
		{iidIAgileObject, "{94EA2B94-E9CC-49E0-C0FF-EE64CA8F5B90}"},
		{iidIAudioClient, "{1CB9AD4C-DBFA-4C32-B178-C2F568A703B2}"},
		{iidIAudioCaptureClient, "{C8ADBD64-E71E-48A0-A4DE-185C395CD317}"},
		{iidIAudioSessionManager2, "{77AA99A0-1BD6-484F-8BC7-2C654C9A9B6F}"},
		{iidIAudioSessionControl2, "{BFB7FF88-7239-4FC9-8FA2-07C950BE9C6D}"},
		{iidIUnknown, "{00000000-0000-0000-C000-000000000046}"},
	} {
		if got := c.g.String(); got != c.want {
			t.Errorf("GUID %s, want %s", got, c.want)
		}
	}
	if virtualDeviceProcessLoopback != `VAD\Process_Loopback` {
		t.Fatal("device path")
	}
}

// callVT calls slot i of a COM object the way Windows would: through the
// vtable, with the object pointer as first argument.
func callVT(obj *completionHandler, slot int, args ...uintptr) uintptr {
	vt := (*[4]uintptr)(unsafe.Pointer(obj.vtbl))
	all := append([]uintptr{obj.unknown()}, args...)
	r, _, _ := syscall.SyscallN(vt[slot], all...)
	return r
}

func TestCompletionHandlerIsAProperComObject(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	h, err := newCompletionHandler()
	if err != nil {
		t.Fatal(err)
	}
	if h.refs.Load() != 1 {
		t.Fatal("a new object holds one reference")
	}
	// QueryInterface: the three interfaces it supports, each with an AddRef.
	for i, iid := range []*windows.GUID{&iidIUnknown, &iidActivateHandler, &iidIAgileObject} {
		var out unsafe.Pointer
		if hr := callVT(h, 0, uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&out))); hr != 0 {
			t.Fatalf("QueryInterface #%d: %#x", i, hr)
		}
		if out != unsafe.Pointer(h) {
			t.Fatalf("QueryInterface #%d returned another pointer", i)
		}
		if got := h.refs.Load(); got != int32(2+i) {
			t.Fatalf("after QueryInterface #%d: %d references", i, got)
		}
	}
	// An interface it does not implement (IMarshal): E_NOINTERFACE and a nil out.
	imarshal := windows.GUID{Data1: 0x00000003, Data4: [8]byte{0xC0, 0, 0, 0, 0, 0, 0, 0x46}}
	out := unsafe.Pointer(h)
	if hr := callVT(h, 0, uintptr(unsafe.Pointer(&imarshal)), uintptr(unsafe.Pointer(&out))); hr != hrNoInterface || out != nil {
		t.Fatalf("IMarshal: %#x, out %v", hr, out)
	}
	if got := h.refs.Load(); got != 4 {
		t.Fatalf("a refused QueryInterface changed the count: %d", got)
	}
	// AddRef and Release return the new counts.
	if n := callVT(h, 1); n != 5 {
		t.Fatalf("AddRef returned %d", n)
	}
	if n := callVT(h, 2); n != 4 {
		t.Fatalf("Release returned %d", n)
	}
	// ActivateCompleted signals the event, whatever the operation pointer.
	if h.wait(0) {
		t.Fatal("signalled before ActivateCompleted")
	}
	if hr := callVT(h, 3, 0); hr != 0 {
		t.Fatalf("ActivateCompleted: %#x", hr)
	}
	if !h.wait(time.Second) {
		t.Fatal("ActivateCompleted did not signal")
	}
	// Dropping every reference frees the object: it leaves the registry and
	// the event handle is closed.
	for i := 0; i < 3; i++ {
		callVT(h, 2)
	}
	if _, ok := handlers.Load(h); !ok {
		t.Fatal("freed with a reference left")
	}
	if n := callVT(h, 2); n != 0 {
		t.Fatalf("last Release returned %d", n)
	}
	if _, ok := handlers.Load(h); ok {
		t.Fatal("still registered after the last Release")
	}
	if _, err := windows.WaitForSingleObject(h.event, 0); err == nil {
		t.Fatal("the event handle is still valid after the last Release")
	}
}

// The callbacks work from a thread Go did not create, which is how Windows
// calls the handler of ActivateAudioInterfaceAsync.
func TestCompletionHandlerFromForeignThread(t *testing.T) {
	h, err := newCompletionHandler()
	if err != nil {
		t.Fatal(err)
	}
	defer h.Release()
	// CreateThread with the vtable's ActivateCompleted as thread procedure:
	// it runs on a fresh native thread and takes its single argument as the
	// first parameter, like the real call (the second parameter is ignored).
	vt := (*[4]uintptr)(unsafe.Pointer(h.vtbl))
	k32 := windows.NewLazySystemDLL("kernel32.dll")
	create := k32.NewProc("CreateThread")
	th, _, e := create.Call(0, 0, vt[3], h.unknown(), 0, 0)
	if th == 0 {
		t.Fatal(e)
	}
	defer windows.CloseHandle(windows.Handle(th))
	if !h.wait(5 * time.Second) {
		t.Fatal("ActivateCompleted on a native thread did not run")
	}
}

func TestSupportedMatchesTheBuild(t *testing.T) {
	v := windows.RtlGetVersion()
	want := v.MajorVersion > 10 || (v.MajorVersion == 10 && v.BuildNumber >= MinBuild)
	t.Logf("Windows %d.%d build %d: Supported() = %v", v.MajorVersion, v.MinorVersion, v.BuildNumber, Supported())
	if want && procAAIA.Find() != nil {
		t.Skip("ActivateAudioInterfaceAsync missing")
	}
	if Supported() != want {
		t.Fatalf("Supported() = %v for build %d", Supported(), v.BuildNumber)
	}
}

func TestStartRejectsBadInput(t *testing.T) {
	if _, err := Start(Config{PID: 1234}); err == nil {
		t.Fatal("no OnFrame accepted")
	}
	if _, err := Start(Config{OnFrame: func(Frame) {}}); err != ErrNoSuchProcess {
		t.Fatalf("PID 0: %v", err)
	}
	if !Supported() {
		t.Skip("process loopback not supported here")
	}
	// A process that does not exist (the highest PIDs are never in use).
	if _, err := Start(Config{PID: 0xFFFFFFF0, Mode: IncludeProcessTree, OnFrame: func(Frame) {}}); err == nil {
		t.Fatal("capturing a missing process succeeded")
	}
}

// ListSessions needs no sound and no user: it must work (maybe with an empty
// list) on any machine with a playback device, and never panic without one.
func TestListSessionsRuns(t *testing.T) {
	list, err := ListSessions()
	if err != nil {
		t.Logf("ListSessions: %v (no playback device?)", err)
		return
	}
	t.Logf("%d sessions", len(list))
	for _, s := range list {
		if s.PID == 0 && !s.System {
			t.Errorf("PID 0 that is not the system sounds: %+v", s)
		}
		if s.DisplayName == "" {
			t.Errorf("session without a display name: %+v", s)
		}
	}
}

func TestExeName(t *testing.T) {
	if got := exeName(uint32(os.Getpid())); got == "" {
		t.Fatal("no exe name for our own process")
	}
	if exeName(0xFFFFFFF0) != "" {
		t.Fatal("exe name of a missing process")
	}
}
