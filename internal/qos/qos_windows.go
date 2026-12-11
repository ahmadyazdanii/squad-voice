//go:build windows

package qos

import (
	"errors"
	"net"
	"net/netip"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Win32 declarations, from qos2.h (Windows SDK 10.0.26100):
//
//	typedef struct _QOS_VERSION { USHORT MajorVersion; USHORT MinorVersion; } QOS_VERSION;
//	typedef ULONG QOS_FLOWID;
//	QOS_TRAFFIC_TYPE: BestEffort 0, Background 1, ExcellentEffort 2, AudioVideo 3, Voice 4, Control 5
//	#define QOS_NON_ADAPTIVE_FLOW 0x00000002
//	BOOL QOSCreateHandle(PQOS_VERSION Version, PHANDLE QOSHandle);
//	BOOL QOSAddSocketToFlow(HANDLE, SOCKET, PSOCKADDR DestAddr, QOS_TRAFFIC_TYPE, DWORD Flags, PQOS_FLOWID FlowId);
//	BOOL QOSRemoveSocketFromFlow(HANDLE, SOCKET, QOS_FLOWID, DWORD Flags /* reserved */);
//	BOOL QOSCloseHandle(HANDLE);
const (
	trafficTypeVoice = 4
	nonAdaptiveFlow  = 0x00000002
)

type qosVersion struct{ Major, Minor uint16 }

var (
	dll         = windows.NewLazySystemDLL("qwave.dll")
	pCreate     = dll.NewProc("QOSCreateHandle")
	pAddSocket  = dll.NewProc("QOSAddSocketToFlow")
	pRemoveSock = dll.NewProc("QOSRemoveSocketFromFlow")
	pClose      = dll.NewProc("QOSCloseHandle")
)

// Manager owns one qWave handle. Create it with New; it opens the handle on
// first use. Methods are safe for concurrent use and serialize their calls.
type Manager struct {
	mu     sync.Mutex
	h      uintptr
	err    error // sticky failure of QOSCreateHandle
	closed bool
	flows  map[uint32]struct{}
}

// New returns a Manager. Nothing is loaded until the first Add.
func New() *Manager { return &Manager{flows: map[uint32]struct{}{}} }

func (m *Manager) open() error {
	if m.closed {
		return errClosed
	}
	if m.h != 0 {
		return nil
	}
	if m.err != nil {
		return m.err
	}
	if err := dll.Load(); err != nil {
		m.err = err
		return err
	}
	v := qosVersion{1, 0}
	var h uintptr
	r, _, e := pCreate.Call(uintptr(unsafe.Pointer(&v)), uintptr(unsafe.Pointer(&h)))
	if r == 0 {
		m.err = e
		return e
	}
	m.h = h
	return nil
}

func htons(p uint16) uint16 { return p<<8 | p>>8 }

// sockaddr encodes dest as a SOCKADDR_IN or SOCKADDR_IN6. The returned
// pointer is into buf and valid while buf is.
func sockaddr(dest netip.AddrPort, v4 *windows.RawSockaddrInet4, v6 *windows.RawSockaddrInet6) unsafe.Pointer {
	a := dest.Addr()
	if a.Is4() || a.Is4In6() {
		*v4 = windows.RawSockaddrInet4{Family: windows.AF_INET, Port: htons(dest.Port()), Addr: a.Unmap().As4()}
		return unsafe.Pointer(v4)
	}
	*v6 = windows.RawSockaddrInet6{Family: windows.AF_INET6, Port: htons(dest.Port()), Addr: a.As16()}
	return unsafe.Pointer(v6)
}

// Add marks the traffic that conn sends to dest as voice. It returns
// ErrSkipped (and a nil flow) for loopback destinations, and the Win32 error
// otherwise on failure. conn must stay open while the flow exists.
func (m *Manager) Add(conn *net.UDPConn, dest netip.AddrPort) (*Flow, error) {
	if Skip(dest) {
		return nil, ErrSkipped
	}
	rc, err := conn.SyscallConn()
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.open(); err != nil {
		return nil, err
	}
	var v4 windows.RawSockaddrInet4
	var v6 windows.RawSockaddrInet6
	sa := sockaddr(dest, &v4, &v6)
	var flowID uint32 // 0: create a new flow
	var callErr error
	cerr := rc.Control(func(fd uintptr) {
		r, _, e := pAddSocket.Call(m.h, fd, uintptr(sa), trafficTypeVoice, nonAdaptiveFlow, uintptr(unsafe.Pointer(&flowID)))
		if r == 0 {
			callErr = e
		}
	})
	if cerr != nil {
		return nil, cerr
	}
	if callErr != nil {
		return nil, callErr
	}
	m.flows[flowID] = struct{}{}
	return &Flow{m: m, id: flowID, dest: dest}, nil
}

func (m *Manager) remove(f *Flow) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.h == 0 || m.closed {
		return
	}
	if _, ok := m.flows[f.id]; !ok {
		return
	}
	delete(m.flows, f.id)
	// A NULL socket removes the whole flow.
	pRemoveSock.Call(m.h, 0, uintptr(f.id), 0)
}

// Close removes all flows and closes the handle. Flows become no-ops.
func (m *Manager) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return
	}
	m.closed = true
	if m.h != 0 {
		pClose.Call(m.h)
		m.h = 0
	}
	m.flows = nil
}

// ErrorCode extracts the Win32 error number from an error from this
// package, or 0 if it has none.
func ErrorCode(err error) uint32 {
	var e windows.Errno
	if errors.As(err, &e) {
		return uint32(e)
	}
	return 0
}
