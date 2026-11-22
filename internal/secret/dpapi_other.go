//go:build !windows

package secret

import "errors"

var errUnsupported = errors.New("secret storage needs Windows DPAPI")

func protect([]byte) ([]byte, error)   { return nil, errUnsupported }
func unprotect([]byte) ([]byte, error) { return nil, errUnsupported }
