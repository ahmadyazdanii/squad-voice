//go:build !windows

package identity

import "errors"

var errUnsupported = errors.New("DPAPI is only available on Windows")

func protect([]byte) ([]byte, error)   { return nil, errUnsupported }
func unprotect([]byte) ([]byte, error) { return nil, errUnsupported }

func protectWith(_, _ []byte) ([]byte, error)   { return nil, errUnsupported }
func unprotectWith(_, _ []byte) ([]byte, error) { return nil, errUnsupported }
