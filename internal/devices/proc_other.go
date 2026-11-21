//go:build !windows

package devices

import "os/exec"

func hideWindow(*exec.Cmd) {}
