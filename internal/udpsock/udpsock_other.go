//go:build !windows

package udpsock

import (
	"errors"
	"net"
	"syscall"
)

func disableConnReset(*net.UDPConn) error { return nil }

func remoteCaused(err error) bool {
	return errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.EMSGSIZE)
}
