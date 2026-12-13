//go:build windows

package identity

import (
	"errors"
	"unsafe"

	"golang.org/x/sys/windows"
)

// cryptProtectUIForbidden is CRYPTPROTECT_UI_FORBIDDEN.
const cryptProtectUIForbidden = 0x1

var entropy = []byte("squadvoice identity v1")

func blob(b []byte) *windows.DataBlob {
	if len(b) == 0 {
		return &windows.DataBlob{}
	}
	return &windows.DataBlob{Size: uint32(len(b)), Data: &b[0]}
}

func protect(plain []byte) ([]byte, error) { return protectWith(entropy, plain) }

func unprotect(data []byte) ([]byte, error) { return unprotectWith(entropy, data) }

func protectWith(entropy, plain []byte) ([]byte, error) {
	var out windows.DataBlob
	err := windows.CryptProtectData(blob(plain), nil, blob(entropy), 0, nil, cryptProtectUIForbidden, &out)
	if err != nil {
		return nil, err
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	return append([]byte(nil), unsafe.Slice(out.Data, out.Size)...), nil
}

func unprotectWith(entropy, data []byte) ([]byte, error) {
	if len(data) == 0 {
		return nil, errors.New("empty file")
	}
	var out windows.DataBlob
	err := windows.CryptUnprotectData(blob(data), nil, blob(entropy), 0, nil, cryptProtectUIForbidden, &out)
	if err != nil {
		return nil, err
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	res := append([]byte(nil), unsafe.Slice(out.Data, out.Size)...)
	clear(unsafe.Slice(out.Data, out.Size))
	return res, nil
}
