//go:build !windows

package secret

import "errors"

var errUnsupported = errors.New("secret storage needs Windows DPAPI")

func protect([]byte, string) ([]byte, error)   { return nil, errUnsupported }
func unprotect([]byte, string) ([]byte, error) { return nil, errUnsupported }
