// Package qos asks Windows to mark a socket's voice traffic with a voice
// priority (DSCP/802.1p, which Wi-Fi uses to put it in the voice queue) via
// the qWave API in qwave.dll. Everything here is best effort: when qWave is
// missing, the QWAVE service is off, the network ignores it, or the platform
// is not Windows, the calls return an error and the caller carries on.
//
// The calls can take milliseconds (they talk to a system service), so they
// must never run on the voice path.
package qos

import (
	"errors"

	"net/netip"
)

// Errors.
var (
	// ErrSkipped means marking makes no sense for this destination
	// (loopback or unspecified).
	ErrSkipped = errors.New("qos: destination not marked")
	// ErrUnsupported means this platform has no qWave.
	ErrUnsupported = errors.New("qos: not supported on this platform")
	errClosed      = errors.New("qos: manager closed")
)

// Skip reports whether traffic to dest is left unmarked: loopback and
// unspecified addresses never leave the machine.
func Skip(dest netip.AddrPort) bool {
	a := dest.Addr().Unmap()
	return !a.IsValid() || a.IsLoopback() || a.IsUnspecified()
}

// Flow is one socket-to-destination marking. The zero value and nil are
// valid and do nothing.
type Flow struct {
	m    *Manager
	id   uint32
	dest netip.AddrPort
}

// Dest returns the destination the flow was created for.
func (f *Flow) Dest() netip.AddrPort {
	if f == nil {
		return netip.AddrPort{}
	}
	return f.dest
}

// Close removes the flow. It is safe on nil and after the Manager closed.
func (f *Flow) Close() {
	if f == nil || f.m == nil {
		return
	}
	f.m.remove(f)
}
