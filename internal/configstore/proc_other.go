//go:build !windows

package configstore

import "os/exec"

func hideWindow(*exec.Cmd) {}
