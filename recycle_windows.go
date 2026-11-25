//go:build windows

package main

import (
	"fmt"
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
)

// shFileOp is SHFILEOPSTRUCTW. shellapi.h packs it to 1 byte only on 32-bit
// Windows; on 64-bit it has natural alignment, which is Go's layout (56
// bytes, checked by TestShFileOpLayout and by recycling a real folder).
type shFileOp struct {
	hwnd                 uintptr
	function             uint32
	from                 *uint16
	to                   *uint16
	flags                uint16
	anyOperationsAborted int32
	nameMappings         uintptr
	progressTitle        *uint16
}

// recycleBuild uses Explorer's undo-enabled delete so the user can recover a
// build without Packstring needing a second restore workflow.
func recycleBuild(path string) error {
	from, err := windows.UTF16FromString(path)
	if err != nil {
		return err
	}
	from = append(from, 0) // SHFileOperation expects a double-NUL list.
	const (
		foDelete     = 3
		fofSilent    = 0x0004
		fofNoConfirm = 0x0010
		fofAllowUndo = 0x0040
		fofNoErrorUI = 0x0400
	)
	op := shFileOp{function: foDelete, from: &from[0], flags: fofSilent | fofNoConfirm | fofAllowUndo | fofNoErrorUI}
	shell32 := windows.NewLazySystemDLL("shell32.dll")
	proc := shell32.NewProc("SHFileOperationW")
	// SHFileOperationW's return value is the result; the thread's last error
	// may hold an unrelated earlier code, so it isn't checked.
	ret, _, _ := proc.Call(uintptr(unsafe.Pointer(&op)))
	runtime.KeepAlive(from)
	if ret != 0 {
		return fmt.Errorf("move to Recycle Bin failed (code %#x)", ret)
	}
	if op.anyOperationsAborted != 0 {
		return fmt.Errorf("move to Recycle Bin was cancelled")
	}
	return nil
}
