//go:build !windows

package procs

import "os"

// KillOnClose returns a function that kills p. Without Job Objects, p is not
// killed if this process dies first.
func KillOnClose(p *os.Process) (func(), error) {
	return func() { _ = p.Kill() }, nil
}
