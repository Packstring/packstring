//go:build windows

package installer

import (
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	"github.com/go-ole/go-ole"
	"github.com/go-ole/go-ole/oleutil"
	"golang.org/x/sys/windows"
)

var (
	ErrUnsupported          = errors.New("Packstring installation is only available on Windows")
	ErrInstalledCopyRunning = errors.New("Quit the other Packstring from the tray first")
)

const waitForParentArg = "--wait-for-packstring-pid"

func Supported() bool { return true }

func CopyExecutable(src, dst string) error {
	if strings.EqualFold(filepath.Clean(src), filepath.Clean(dst)) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".packstring-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	removeTemp := true
	defer func() {
		_ = tmp.Close()
		if removeTemp {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := io.Copy(tmp, in); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := replaceFile(tmpName, dst); err != nil {
		if errors.Is(err, windows.ERROR_ACCESS_DENIED) || errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
			return ErrInstalledCopyRunning
		}
		return fmt.Errorf("replace installed copy: %w", err)
	}
	removeTemp = false
	return nil
}

func replaceFile(from, to string) error {
	src, err := windows.UTF16PtrFromString(from)
	if err != nil {
		return err
	}
	dst, err := windows.UTF16PtrFromString(to)
	if err != nil {
		return err
	}
	return windows.MoveFileEx(src, dst, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH)
}

func WriteVersion(exe, version string) error {
	if strings.TrimSpace(version) == "" {
		return nil
	}
	path := exe + ".version"
	tmp, err := os.CreateTemp(filepath.Dir(path), ".packstring-version-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() { _ = tmp.Close(); _ = os.Remove(tmpName) }()
	if _, err := io.WriteString(tmp, strings.TrimSpace(version)+"\n"); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := replaceFile(tmpName, path); err != nil {
		return err
	}
	return nil
}

func ReadVersion(exe string) (string, error) {
	if b, err := os.ReadFile(exe + ".version"); err == nil && strings.TrimSpace(string(b)) != "" {
		return strings.TrimSpace(string(b)), nil
	}
	var zero windows.Handle
	size, err := windows.GetFileVersionInfoSize(exe, &zero)
	if err != nil {
		return "", err
	}
	if size == 0 {
		return "", errors.New("Packstring version resource is missing")
	}
	buf := make([]byte, size)
	if err := windows.GetFileVersionInfo(exe, 0, size, unsafe.Pointer(&buf[0])); err != nil {
		return "", err
	}
	var fixed *windows.VS_FIXEDFILEINFO
	length := uint32(unsafe.Sizeof(*fixed))
	if err := windows.VerQueryValue(unsafe.Pointer(&buf[0]), `\`, unsafe.Pointer(&fixed), &length); err != nil {
		return "", err
	}
	if fixed == nil || length < uint32(unsafe.Sizeof(*fixed)) {
		return "", errors.New("Packstring version resource is missing")
	}
	return fmt.Sprintf("%d.%d.%d.%d", fixed.FileVersionMS>>16, fixed.FileVersionMS&0xffff, fixed.FileVersionLS>>16, fixed.FileVersionLS&0xffff), nil
}

// ShortcutDirs returns the user's Desktop and Start Menu Programs folders as
// Windows knows them, which follows OneDrive or other redirection.
func ShortcutDirs() (desktop, programs string, err error) {
	if desktop, err = windows.KnownFolderPath(windows.FOLDERID_Desktop, 0); err != nil {
		return "", "", fmt.Errorf("Desktop folder: %w", err)
	}
	if programs, err = windows.KnownFolderPath(windows.FOLDERID_Programs, 0); err != nil {
		return "", "", fmt.Errorf("Start Menu folder: %w", err)
	}
	return desktop, programs, nil
}

// CreateShortcut writes (or rewrites) a .lnk pointing at target. The caller
// decides whether an existing file there is Packstring's to replace.
func CreateShortcut(path, target string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return withCOM(func() error {
		unknown, err := oleutil.CreateObject("WScript.Shell")
		if err != nil {
			return fmt.Errorf("create Windows shortcut shell: %w", err)
		}
		defer unknown.Release()
		shell, err := unknown.QueryInterface(ole.IID_IDispatch)
		if err != nil {
			return fmt.Errorf("shortcut shell: %w", err)
		}
		defer shell.Release()
		value, err := oleutil.CallMethod(shell, "CreateShortcut", path)
		if err != nil {
			return fmt.Errorf("create shortcut: %w", err)
		}
		// Clear releases the shortcut object the variant holds; no separate Release.
		defer value.Clear()
		shortcut := value.ToIDispatch()
		if shortcut == nil {
			return errors.New("CreateShortcut returned no shortcut object")
		}
		for name, item := range map[string]string{
			"TargetPath":       target,
			"WorkingDirectory": filepath.Dir(target),
			"Description":      "Packstring",
		} {
			if _, err := oleutil.PutProperty(shortcut, name, item); err != nil {
				return fmt.Errorf("set shortcut %s: %w", name, err)
			}
		}
		if _, err := oleutil.CallMethod(shortcut, "Save"); err != nil {
			return fmt.Errorf("save shortcut: %w", err)
		}
		return nil
	})
}

func RemoveShortcut(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// RemoveInstalled deletes the installed copy. When that copy is the one
// running, it can't delete itself, so a hidden PowerShell waits for this
// process to exit and removes it then; deferred reports that case.
func RemoveInstalled(paths Paths, running string, pid int) (deferred bool, err error) {
	if IsInstalledPath(running, paths.InstallExe) {
		return true, startCleanup(CleanupScript(pid, paths))
	}
	if err := os.Remove(paths.InstallExe); err != nil && !errors.Is(err, os.ErrNotExist) {
		if errors.Is(err, windows.ERROR_ACCESS_DENIED) || errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
			return false, ErrInstalledCopyRunning
		}
		return false, fmt.Errorf("remove installed copy: %w", err)
	}
	if err := os.Remove(paths.InstallExe + ".version"); err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	// Removes the folder only if it is now empty.
	_ = os.Remove(paths.InstallDir)
	return false, nil
}

func startCleanup(script string) error {
	// -EncodedCommand takes UTF-16LE base64, which avoids quoting the paths
	// twice. It runs no script file, so the execution policy doesn't apply.
	u := utf16.Encode([]rune(script))
	b := make([]byte, 2*len(u))
	for i, r := range u {
		b[2*i], b[2*i+1] = byte(r), byte(r>>8)
	}
	root := os.Getenv("SystemRoot")
	if root == "" {
		root = `C:\Windows`
	}
	ps := filepath.Join(root, "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
	cmd := exec.Command(ps, "-NoProfile", "-NonInteractive", "-WindowStyle", "Hidden", "-EncodedCommand", base64.StdEncoding.EncodeToString(b))
	cmd.Dir = root
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start cleanup: %w", err)
	}
	return cmd.Process.Release()
}

func LaunchAfter(target, _ string, parentPID int) error {
	cmd := exec.Command(target, waitForParentArg, strconv.Itoa(parentPID))
	cmd.Dir = filepath.Dir(target)
	return cmd.Start()
}

func WaitForParent(args []string) error {
	for i := 0; i+1 < len(args); i++ {
		if args[i] != waitForParentArg {
			continue
		}
		pid, err := strconv.ParseUint(args[i+1], 10, 32)
		if err != nil || pid == 0 {
			return fmt.Errorf("invalid Packstring handoff process id")
		}
		return waitForProcess(uint32(pid))
	}
	return nil
}

func waitForProcess(pid uint32) error {
	h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, pid)
	if err != nil {
		// Already gone (invalid parameter) or not ours to open (access
		// denied): don't block startup; the single-instance lock still guards.
		return nil
	}
	defer windows.CloseHandle(h)
	const waitLimit = 30 * time.Second
	deadline := time.Now().Add(waitLimit)
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return fmt.Errorf("timed out waiting for the previous Packstring to exit")
		}
		ms := uint32(remaining / time.Millisecond)
		if ms == 0 {
			ms = 1
		}
		result, err := windows.WaitForSingleObject(h, ms)
		if err != nil {
			return err
		}
		switch result {
		case windows.WAIT_OBJECT_0:
			return nil
		case uint32(windows.WAIT_TIMEOUT):
			continue
		default:
			return fmt.Errorf("waiting for the previous Packstring failed")
		}
	}
}

func withCOM(fn func() error) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	const rpcEChangedMode = 0x80010106
	uninit := true
	if err := ole.CoInitializeEx(0, ole.COINIT_APARTMENTTHREADED); err != nil {
		oe, ok := err.(*ole.OleError)
		switch {
		case ok && oe.Code() == 1:
		case ok && uint32(oe.Code()) == rpcEChangedMode:
			uninit = false
		default:
			return fmt.Errorf("COM: %w", err)
		}
	}
	if uninit {
		defer ole.CoUninitialize()
	}
	return fn()
}
