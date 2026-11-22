//go:build !windows

package procs

import "errors"

func Snapshot() (map[int]Proc, error) { return nil, errors.New("not supported on this OS") }

func CommandLine(int) string { return "" }
