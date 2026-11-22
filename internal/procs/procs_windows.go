//go:build windows

package procs

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

// Snapshot lists every process.
func Snapshot() (map[int]Proc, error) {
	h, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(h)
	out := map[int]Proc{}
	var e windows.ProcessEntry32
	e.Size = uint32(unsafe.Sizeof(e))
	for err = windows.Process32First(h, &e); err == nil; err = windows.Process32Next(h, &e) {
		out[int(e.ProcessID)] = Proc{
			PID: int(e.ProcessID), Parent: int(e.ParentProcessID), Exe: windows.UTF16ToString(e.ExeFile[:]),
		}
	}
	return out, nil
}

// CommandLine returns a process's command line, or "" if it can't be read
// (e.g. an elevated process).
func CommandLine(pid int) string {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(h)
	buf := make([]byte, 8192)
	for range 3 {
		var n uint32
		err := windows.NtQueryInformationProcess(h, windows.ProcessCommandLineInformation,
			unsafe.Pointer(&buf[0]), uint32(len(buf)), &n)
		if err == nil {
			us := (*windows.NTUnicodeString)(unsafe.Pointer(&buf[0]))
			return us.String()
		}
		if n <= uint32(len(buf)) {
			return ""
		}
		buf = make([]byte, n)
	}
	return ""
}
