//go:build windows

package secret

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

func blob(b []byte) *windows.DataBlob {
	if len(b) == 0 {
		return &windows.DataBlob{}
	}
	return &windows.DataBlob{Size: uint32(len(b)), Data: &b[0]}
}

func out(b *windows.DataBlob) []byte {
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(b.Data)))
	return append([]byte(nil), unsafe.Slice(b.Data, b.Size)...)
}

const cryptprotectUIForbidden = 0x1

func protect(plain []byte, purpose string) ([]byte, error) {
	var res windows.DataBlob
	if err := windows.CryptProtectData(blob(plain), nil, blob([]byte(purpose)), 0, nil, cryptprotectUIForbidden, &res); err != nil {
		return nil, err
	}
	return out(&res), nil
}

func unprotect(enc []byte, purpose string) ([]byte, error) {
	var res windows.DataBlob
	if err := windows.CryptUnprotectData(blob(enc), nil, blob([]byte(purpose)), 0, nil, cryptprotectUIForbidden, &res); err != nil {
		return nil, err
	}
	return out(&res), nil
}
