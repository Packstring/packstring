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
	// PackageManager names the package manager that installed the running
	// copy ("Scoop" or "winget"), or is empty.
	PackageManager string
	Paths          Paths
}

// PackageManager reports which package manager installed exe: "Scoop",
// "winget", or "" for a download folder. exists checks a file path and is
// os.Stat in production.
//
// Scoop keeps each version in <root>\apps\packstring\<version or current>
// and writes manifest.json beside the exe. winget unpacks a portable zip to
// ...\WinGet\Packages\Packstring.Packstring_<source>, and links the alias
// from ...\WinGet\Links.
func PackageManager(exe string, exists func(string) bool) string {
	if exe == "" {
		return ""
	}
	dir := filepath.Dir(filepath.Clean(exe))
	parts := strings.FieldsFunc(dir, func(r rune) bool { return r == '\\' || r == '/' })
	n := len(parts)
	if n >= 2 && strings.EqualFold(parts[n-1], "Links") && strings.EqualFold(parts[n-2], "WinGet") {
		return "winget"
	}
	if n >= 3 && strings.EqualFold(parts[n-3], "WinGet") && strings.EqualFold(parts[n-2], "Packages") &&
		strings.HasPrefix(strings.ToLower(parts[n-1]), "packstring.packstring_") {
		return "winget"
	}
	if n >= 3 && strings.EqualFold(parts[n-3], "apps") && strings.EqualFold(parts[n-2], "packstring") &&
		exists != nil && exists(filepath.Join(dir, "manifest.json")) {
		return "Scoop"
	}
	return ""
}

// MakePlan decides what the setup card offers. A copy installed by a package
// manager never offers: that manager owns updates and the Start menu entry,
// and a second per-user copy would fall behind it. With no installed copy it
// offers to install unless the user said not to ask again. With one, it only
// speaks up when that copy is older, and a dismissed update stays quiet for
// that running version only, so the next release offers again.
func MakePlan(exe, packageManager string, paths Paths, installedExists bool, installedVersion, runningVersion string, installDismissed bool, updateDismissedVersion string, serviceInstalled bool) Plan {
	plan := Plan{Paths: paths, ServiceInstalled: serviceInstalled, PackageManager: packageManager}
	if packageManager != "" || IsInstalledPath(exe, paths.InstallExe) {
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

// CleanupScript is the PowerShell that removes the installed copy after the
// running Packstring (process pid) has exited, since Windows won't delete a
// running exe. It touches only that exe, its .version file, and the install
// folder if nothing else is left in it.
func CleanupScript(pid int, paths Paths) string {
	q := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
	return "$ErrorActionPreference = 'SilentlyContinue'\n" +
		"Wait-Process -Id " + strconv.Itoa(pid) + " -Timeout 60\n" +
		"foreach ($f in @(" + q(paths.InstallExe) + ", " + q(paths.InstallExe+".version") + ")) {\n" +
		"  for ($i = 0; $i -lt 20 -and (Test-Path -LiteralPath $f); $i++) { Remove-Item -LiteralPath $f -Force; if (Test-Path -LiteralPath $f) { Start-Sleep -Milliseconds 500 } }\n" +
		"}\n" +
		"$dir = " + q(paths.InstallDir) + "\n" +
		"if (-not (Get-ChildItem -LiteralPath $dir -Force)) { Remove-Item -LiteralPath $dir -Force }\n"
}
