//go:build windows

package langateway

import (
	"syscall"

	"golang.org/x/sys/windows"
)

func isAddrInUse(e syscall.Errno) bool { return e == windows.WSAEADDRINUSE }

// WSAEACCES is what bind returns for a port in an excluded port range.
func isAccessDenied(e syscall.Errno) bool { return e == windows.WSAEACCES }
