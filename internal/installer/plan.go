// Package installer contains the platform-independent decisions for the
// per-user Packstring installation flow.
package installer

import (
	"path/filepath"
	"strconv"
	"strings"
)

const (
	InstallFolder = "Packstring"
	Executable    = "packstring.exe"
	ShortcutName  = "Packstring.lnk"
)

type Paths struct {
	InstallDir        string
	InstallExe        string
	DesktopShortcut   string
	StartMenuShortcut string
}

// PathsFor takes the user's Desktop and Start Menu Programs folders as
// Windows reports them (the Desktop is often redirected to OneDrive).
func PathsFor(localAppData, desktopDir, programsDir string) Paths {
	installDir := filepath.Join(localAppData, "Programs", InstallFolder)
	return Paths{
		InstallDir:        installDir,
		InstallExe:        filepath.Join(installDir, Executable),
		DesktopShortcut:   filepath.Join(desktopDir, ShortcutName),
		StartMenuShortcut: filepath.Join(programsDir, ShortcutName),
	}
}

func IsInstalledPath(exe, installed string) bool {
	return exe != "" && installed != "" && strings.EqualFold(filepath.Clean(exe), filepath.Clean(installed))
}

type Plan struct {
	Show             bool
	Update           bool
	ServiceInstalled bool
	Paths            Paths
}

// MakePlan decides what the setup card offers. With no installed copy it
// offers to install unless the user said not to ask again. With one, it only
// speaks up when that copy is older, and a dismissed update stays quiet for
// that running version only, so the next release offers again.
func MakePlan(exe string, paths Paths, installedExists bool, installedVersion, runningVersion string, installDismissed bool, updateDismissedVersion string, serviceInstalled bool) Plan {
	plan := Plan{Paths: paths, ServiceInstalled: serviceInstalled}
	if IsInstalledPath(exe, paths.InstallExe) {
		return plan
	}
	if !installedExists {
		plan.Show = !installDismissed
		return plan
	}
	if IsOlderVersion(installedVersion, runningVersion) && strings.TrimSpace(updateDismissedVersion) != strings.TrimSpace(runningVersion) {
		plan.Show, plan.Update = true, true
	}
	return plan
}

// CompareVersions compares the numeric core and simple prerelease identifiers
// used by Packstring releases. Invalid or development versions are unknown.
func CompareVersions(a, b string) (int, bool) {
	aa, apre, ok := parseVersion(a)
	if !ok {
		return 0, false
	}
	bb, bpre, ok := parseVersion(b)
	if !ok {
		return 0, false
	}
	for len(aa) < len(bb) {
		aa = append(aa, 0)
	}
	for len(bb) < len(aa) {
		bb = append(bb, 0)
	}
	for i := range aa {
		if aa[i] < bb[i] {
			return -1, true
		}
		if aa[i] > bb[i] {
			return 1, true
		}
	}
	if apre == bpre {
		return 0, true
	}
	if apre == "" {
		return 1, true
	}
	if bpre == "" {
		return -1, true
	}
	return comparePrerelease(apre, bpre), true
}

func IsOlderVersion(installed, running string) bool {
	c, ok := CompareVersions(installed, running)
	return ok && c < 0
}

func parseVersion(raw string) ([]int, string, bool) {
	v := strings.TrimSpace(strings.TrimPrefix(raw, "v"))
	if v == "" || v == "dev" {
		return nil, "", false
	}
	v = strings.SplitN(v, "+", 2)[0]
	parts := strings.SplitN(v, "-", 2)
	var pre string
	if len(parts) == 2 {
		pre = parts[1]
	}
	core := strings.Split(parts[0], ".")
	values := make([]int, len(core))
	for i, p := range core {
		if p == "" {
			return nil, "", false
		}
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return nil, "", false
		}
		values[i] = n
	}
	return values, pre, true
}

func comparePrerelease(a, b string) int {
	aa, bb := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(aa) && i < len(bb); i++ {
		an, aerr := strconv.Atoi(aa[i])
		bn, berr := strconv.Atoi(bb[i])
		switch {
		case aerr == nil && berr == nil && an != bn:
			if an < bn {
				return -1
			}
			return 1
		case aerr == nil && berr != nil:
			return -1
		case aerr != nil && berr == nil:
			return 1
		case aa[i] != bb[i]:
			if aa[i] < bb[i] {
				return -1
			}
			return 1
		}
	}
	if len(aa) < len(bb) {
		return -1
	}
	if len(aa) > len(bb) {
		return 1
	}
	return 0
}

// ManagedShortcutPaths filters the persisted list to the two exact shortcut
// paths Packstring owns. This keeps a damaged settings file from widening a
// removal into an arbitrary file delete.
func ManagedShortcutPaths(recorded []string, paths Paths) []string {
	var out []string
	for _, candidate := range recorded {
		if (strings.EqualFold(filepath.Clean(candidate), filepath.Clean(paths.DesktopShortcut)) ||
			strings.EqualFold(filepath.Clean(candidate), filepath.Clean(paths.StartMenuShortcut))) &&
			!containsPath(out, candidate) {
			out = append(out, candidate)
		}
	}
	return out
}

func containsPath(paths []string, candidate string) bool {
	for _, p := range paths {
		if strings.EqualFold(filepath.Clean(p), filepath.Clean(candidate)) {
			return true
		}
	}
	return false
}
