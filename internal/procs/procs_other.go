//go:build !windows

package procs

import (
	"errors"
	"os/exec"
)

func Snapshot() (map[int]Proc, error) { return nil, errors.New("not supported on this OS") }

func CommandLine(int) string { return "" }

func KillTree(int) error { return errors.New("not supported on this OS") }

// HideWindow is a no-op where there are no console windows to hide.
func HideWindow(*exec.Cmd) {}
