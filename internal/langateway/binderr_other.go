//go:build !windows

package langateway

import "syscall"

func isAddrInUse(e syscall.Errno) bool    { return e == syscall.EADDRINUSE }
func isAccessDenied(e syscall.Errno) bool { return e == syscall.EACCES }
