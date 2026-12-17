//go:build windows

package udpsock

import (
	"errors"
	"net"

	"golang.org/x/sys/windows"
)

// sioUDPConnReset is _WSAIOW(IOC_VENDOR, 12).
const sioUDPConnReset = 0x9800000C

func disableConnReset(c *net.UDPConn) error {
	rc, err := c.SyscallConn()
	if err != nil {
		return err
	}
	var ioErr error
	err = rc.Control(func(fd uintptr) {
		var off uint32 // FALSE
		var ret uint32
		ioErr = windows.WSAIoctl(windows.Handle(fd), sioUDPConnReset,
			(*byte)(unsafePtr(&off)), 4, nil, 0, &ret, nil, 0)
	})
	if err != nil {
		return err
	}
	return ioErr
}

func remoteCaused(err error) bool {
	return errors.Is(err, windows.WSAECONNRESET) || errors.Is(err, windows.WSAECONNREFUSED) || errors.Is(err, windows.WSAEMSGSIZE)
}
