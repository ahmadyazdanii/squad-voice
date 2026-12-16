//go:build windows

package udpsock

import "golang.org/x/sys/windows"

func osErrMsgSize() error { return windows.WSAEMSGSIZE }
