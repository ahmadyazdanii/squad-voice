//go:build !windows

package udpsock

import "syscall"

func osErrMsgSize() error { return syscall.EMSGSIZE }
