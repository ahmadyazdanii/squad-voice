//go:build !windows

package qos

import (
	"net"
	"net/netip"
)

// Manager is a no-op on this platform.
type Manager struct{}

// New returns a Manager.
func New() *Manager { return &Manager{} }

// Add always fails with ErrUnsupported.
func (m *Manager) Add(*net.UDPConn, netip.AddrPort) (*Flow, error) { return nil, ErrUnsupported }

func (m *Manager) remove(*Flow) {}

// Close does nothing.
func (m *Manager) Close() {}

// ErrorCode returns 0.
func ErrorCode(error) uint32 { return 0 }
