//go:build windows

package service

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	fileListDirectory  = 0x0001 // FILE_LIST_DIRECTORY
	fileReadAttributes = 0x0080 // FILE_READ_ATTRIBUTES
)

// GrantServiceAccess lets the service account read what the config needs
// (see AccessPaths). The installer calls it elevated; the GUI calls it again,
// unelevated, when the config changes: the user owns these files, so adding a
// read entry for the service needs no UAC. Paths already granted are skipped.
func GrantServiceAccess(binary, configPath string) error {
	src, err := os.ReadFile(configPath)
	if err != nil {
		return err
	}
	sid, err := windows.StringToSid(ServiceSID(ServiceName))
	if err != nil {
		return err
	}
	stat := func(p string) (bool, bool) {
		st, err := os.Stat(p)
		if err != nil {
			return false, false
		}
		return st.IsDir(), true
	}
	var errs []error
	for _, g := range AccessPaths(binary, configPath, string(src), stat) {
		if err := grant(g, sid); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", g.Path, err))
		}
	}
	return errors.Join(errs...)
}

func grant(g Grant, sid *windows.SID) error {
	mask := windows.ACCESS_MASK(windows.GENERIC_READ | windows.GENERIC_EXECUTE)
	inherit := uint32(windows.SUB_CONTAINERS_AND_OBJECTS_INHERIT)
	switch g.Kind {
	case GrantFile:
		mask, inherit = windows.GENERIC_READ, windows.NO_INHERITANCE
	case GrantList:
		mask, inherit = fileListDirectory|fileReadAttributes|windows.SYNCHRONIZE, windows.NO_INHERITANCE
	}
	sd, err := windows.GetNamedSecurityInfo(g.Path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	if hasExplicitAllow(dacl, sid, mapGeneric(mask), aceFlags(inherit)) {
		return nil
	}
	acl, err := windows.ACLFromEntries([]windows.EXPLICIT_ACCESS{{
		AccessPermissions: mask,
		AccessMode:        windows.GRANT_ACCESS,
		Inheritance:       inherit,
		Trustee: windows.TRUSTEE{
			TrusteeForm:  windows.TRUSTEE_IS_SID,
			TrusteeType:  windows.TRUSTEE_IS_WELL_KNOWN_GROUP,
			TrusteeValue: windows.TrusteeValueFromSID(sid),
		},
	}}, dacl)
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(g.Path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION, nil, nil, acl, nil)
}

// File-specific rights the generic ones map to, as stored in ACEs.
func mapGeneric(m windows.ACCESS_MASK) windows.ACCESS_MASK {
	out := m &^ (windows.GENERIC_READ | windows.GENERIC_EXECUTE)
	if m&windows.GENERIC_READ != 0 {
		out |= windows.FILE_GENERIC_READ
	}
	if m&windows.GENERIC_EXECUTE != 0 {
		out |= windows.FILE_GENERIC_EXECUTE
	}
	return out
}

func aceFlags(inherit uint32) uint8 {
	if inherit == windows.SUB_CONTAINERS_AND_OBJECTS_INHERIT {
		return windows.OBJECT_INHERIT_ACE | windows.CONTAINER_INHERIT_ACE
	}
	return 0
}

// hasExplicitAllow: the DACL already has a non-inherited allow entry for sid
// with at least mask and these inheritance flags, so nothing needs writing
// (writing a folder's DACL re-applies inheritance to everything inside it).
func hasExplicitAllow(dacl *windows.ACL, sid *windows.SID, mask windows.ACCESS_MASK, flags uint8) bool {
	if dacl == nil {
		return false
	}
	for i := uint32(0); i < uint32(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if windows.GetAce(dacl, i, &ace) != nil {
			continue
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE || ace.Header.AceFlags&windows.INHERITED_ACE != 0 {
			continue
		}
		aceSID := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		if aceSID.Equals(sid) && mapGeneric(ace.Mask)&mask == mask &&
			ace.Header.AceFlags&(windows.OBJECT_INHERIT_ACE|windows.CONTAINER_INHERIT_ACE) == flags {
			return true
		}
	}
	return false
}

// secureDataDir makes %ProgramData%\Packstring writable only by SYSTEM,
// Administrators and the service, readable by the installing user, and owned
// by Administrators. ProgramData lets any user create folders there, so a
// folder made before install could otherwise be owned (and controlled) by a
// normal user.
func secureDataDir(dir, userSID string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return secureTree(dir, "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;0x1301bf;;;"+ServiceSID(ServiceName)+")(A;OICI;FR;;;"+userSID+")")
}

// secureProgramDir: the service's own copy of Packstring.exe. Only
// Administrators and SYSTEM may change it; everyone may run it.
func secureProgramDir(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return secureTree(dir, "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;0x1200a9;;;BU)(A;OICI;0x1200a9;;;"+ServiceSID(ServiceName)+")")
}

func secureTree(dir, sddl string) error {
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	admins, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(filepath.Clean(dir), windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		admins, nil, dacl, nil)
}

// protectGatewayFile removes the installing user's inherited read ACE from
// the service's hashed LAN-key state. The service still needs full access to
// replace this file when the GUI pushes new settings.
func protectGatewayFile(path string) error {
	sddl := "D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;FA;;;" + ServiceSID(ServiceName) + ")"
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(filepath.Clean(path), windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		nil, nil, dacl, nil)
}

// requirePrivileges limits the service to the one privilege it needs.
// Service accounts otherwise get SeImpersonatePrivilege, which known exploits
// turn into SYSTEM; llama-swap runs what the user's config says, so the
// service must hold nothing a normal user doesn't.
func requirePrivileges(h windows.Handle, privs ...string) error {
	var multi []uint16
	for _, p := range privs {
		u, err := windows.UTF16FromString(p)
		if err != nil {
			return err
		}
		multi = append(multi, u...)
	}
	multi = append(multi, 0)
	info := struct{ privileges *uint16 }{&multi[0]}
	return windows.ChangeServiceConfig2(h, windows.SERVICE_CONFIG_REQUIRED_PRIVILEGES_INFO, (*byte)(unsafe.Pointer(&info)))
}
