//go:build !windows

package service

import "os"

func replaceFile(from, to string) error { return os.Rename(from, to) }
