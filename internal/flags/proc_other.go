//go:build !windows

package flags

import "os/exec"

func hideWindow(cmd *exec.Cmd) {}
