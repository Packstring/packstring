//go:build windows

package main

import (
	"fmt"

	"golang.org/x/sys/windows"
)

func windowsBuild() string {
	v := windows.RtlGetVersion()
	return fmt.Sprintf("%d.%d (build %d)", v.MajorVersion, v.MinorVersion, v.BuildNumber)
}
