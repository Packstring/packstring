//go:build windows

package firewall

import (
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// shellExecuteInfo is SHELLEXECUTEINFOW.
type shellExecuteInfo struct {
	cbSize       uint32
	fMask        uint32
	hwnd         windows.Handle
	lpVerb       *uint16
	lpFile       *uint16
	lpParameters *uint16
	lpDirectory  *uint16
	nShow        int32
	hInstApp     windows.Handle
	lpIDList     uintptr
	lpClass      *uint16
	hkeyClass    windows.Handle
	dwHotKey     uint32
	hIcon        windows.Handle
	hProcess     windows.Handle
}

const (
	seeMaskNoCloseProcess = 0x00000040
	seeMaskNoAsync        = 0x00000100
	swHide                = 0
	errorCancelled        = 1223
)

var procShellExecuteExW = windows.NewLazySystemDLL("shell32.dll").NewProc("ShellExecuteExW")

// ErrCancelled means the user said no at the UAC prompt.
var ErrCancelled = errors.New("the administrator prompt was cancelled")

// RunElevated runs a narrowly selected executable as administrator and waits
// for it. Service install/uninstall reuses this same UAC path as firewall
// changes, so the caller sees the real result rather than a detached prompt.
func RunElevated(fileName string, args []string) error {
	quoted := make([]string, len(args))
	for i, arg := range args {
		quoted[i] = `"` + strings.ReplaceAll(arg, `"`, `\"`) + `"`
	}
	verb, _ := windows.UTF16PtrFromString("runas")
	file, err := windows.UTF16PtrFromString(fileName)
	if err != nil {
		return err
	}
	params, err := windows.UTF16PtrFromString(strings.Join(quoted, " "))
	if err != nil {
		return err
	}
	info := shellExecuteInfo{
		fMask:        seeMaskNoCloseProcess | seeMaskNoAsync,
		lpVerb:       verb,
		lpFile:       file,
		lpParameters: params,
		nShow:        swHide,
	}
	info.cbSize = uint32(unsafe.Sizeof(info))
	r, _, e := procShellExecuteExW.Call(uintptr(unsafe.Pointer(&info)))
	// info and the strings it points to must outlive the call.
	runtime.KeepAlive(&info)
	runtime.KeepAlive(verb)
	runtime.KeepAlive(file)
	runtime.KeepAlive(params)
	if r == 0 {
		if errno, ok := e.(syscall.Errno); ok && errno == errorCancelled {
			return ErrCancelled
		}
		return e
	}
	if info.hProcess == 0 {
		return nil
	}
	defer windows.CloseHandle(info.hProcess)
	if _, err := windows.WaitForSingleObject(info.hProcess, windows.INFINITE); err != nil {
		return err
	}
	var code uint32
	if err := windows.GetExitCodeProcess(info.hProcess, &code); err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("%s failed (exit code %d)", fileName, code)
	}
	return nil
}

// shellElevated runs netsh as administrator for the firewall APIs below.
func shellElevated(args []string) error { return RunElevated("netsh.exe", args) }

func Add(port int) error {
	args, err := AddArgs(port)
	if err != nil {
		return err
	}
	return shellElevated(args)
}

// SetPort points the existing rule at port.
func SetPort(port int) error {
	args, err := SetArgs(port)
	if err != nil {
		return err
	}
	return shellElevated(args)
}

func Remove() error { return shellElevated(RemoveArgs()) }

// Exists reports whether the rule is there. netsh exits 1 when no rule
// matches. Reading rules needs no elevation.
func Exists() (bool, error) {
	cmd := exec.Command("netsh.exe", ShowArgs()...)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}
