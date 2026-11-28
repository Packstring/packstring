//go:build windows

package service

import (
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The GPU memory and engine counters need the counter names under
// HKLM\SOFTWARE\Microsoft\Windows NT\CurrentVersion\Perflib, which the
// service's virtual account can't read (PDH fails with 0xC0000BC8).
// Performance Monitor Users is Windows' read-only group for exactly that.
const perfMonitorUsersSID = "S-1-5-32-558"

var (
	netapi32                    = windows.NewLazySystemDLL("netapi32.dll")
	procNetLocalGroupAddMembers = netapi32.NewProc("NetLocalGroupAddMembers")
	procNetLocalGroupDelMembers = netapi32.NewProc("NetLocalGroupDelMembers")
)

const (
	errMemberNotInAlias = 1377 // ERROR_MEMBER_NOT_IN_ALIAS
	errMemberInAlias    = 1378 // ERROR_MEMBER_IN_ALIAS
)

// setPerfMonitorMember adds (or removes) the service account to the
// Performance Monitor Users group. Already being (or not being) a member is
// not an error. It must run elevated, while the service exists.
func setPerfMonitorMember(add bool) error {
	group, err := windows.StringToSid(perfMonitorUsersSID)
	if err != nil {
		return err
	}
	// The group's name is localised, so look it up from the well-known SID.
	groupName, _, _, err := group.LookupAccount("")
	if err != nil {
		return fmt.Errorf("look up Performance Monitor Users: %w", err)
	}
	account, _, _, err := windows.LookupSID("", AccountName)
	if err != nil {
		return fmt.Errorf("look up %s: %w", AccountName, err)
	}
	name, err := windows.UTF16PtrFromString(groupName)
	if err != nil {
		return err
	}
	// LOCALGROUP_MEMBERS_INFO_0 is just the member's SID.
	member := struct{ sid *windows.SID }{account}
	proc, benign := procNetLocalGroupDelMembers, uintptr(errMemberNotInAlias)
	if add {
		proc, benign = procNetLocalGroupAddMembers, uintptr(errMemberInAlias)
	}
	r, _, _ := proc.Call(0, uintptr(unsafe.Pointer(name)), 0, uintptr(unsafe.Pointer(&member)), 1)
	if r != 0 && r != benign {
		return windows.Errno(r)
	}
	return nil
}
