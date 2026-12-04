package installer

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestPathsForUsesPerUserWindowsLocations(t *testing.T) {
	programs := `C:\Users\me\AppData\Roaming\Microsoft\Windows\Start Menu\Programs`
	got := PathsFor(`C:\Users\me\AppData\Local`, `C:\Users\me\OneDrive\Desktop`, programs)
	want := Paths{
		InstallDir:        filepath.Join(`C:\Users\me\AppData\Local`, "Programs", "Packstring"),
		InstallExe:        filepath.Join(`C:\Users\me\AppData\Local`, "Programs", "Packstring", "packstring.exe"),
		DesktopShortcut:   filepath.Join(`C:\Users\me\OneDrive\Desktop`, "Packstring.lnk"),
		StartMenuShortcut: filepath.Join(programs, "Packstring.lnk"),
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("PathsFor = %#v, want %#v", got, want)
	}
}

func TestMakePlan(t *testing.T) {
	paths := Paths{InstallExe: `C:\Users\me\AppData\Local\Programs\Packstring\packstring.exe`}
	const zip = `C:\download\packstring.exe`
	tests := []struct {
		name, exe, installed, running, updateDismissed string
		exists, installDismissed, show, update         bool
	}{
		{"zip shows install", zip, "", "1.2.0", "", false, false, true, false},
		{"install dismissed stays quiet", zip, "", "1.2.0", "", false, true, false, false},
		{"older copy offers update", zip, "1.1.9", "1.2.0", "", true, false, true, true},
		// Installing must not silence later updates.
		{"update offered after install dismissed", zip, "1.1.9", "1.2.0", "", true, true, true, true},
		{"same version says nothing", zip, "1.2.0", "1.2.0", "", true, false, false, false},
		{"newer installed copy says nothing", zip, "1.3.0", "1.2.0", "", true, false, false, false},
		{"update dismissed for this version", zip, "1.1.9", "1.2.0", "1.2.0", true, false, false, false},
		{"next release offers again", zip, "1.1.9", "1.3.0", "1.2.0", true, false, true, true},
		{"installed path never asks", paths.InstallExe, "1.1.9", "1.2.0", "", true, false, false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := MakePlan(tt.exe, "", paths, tt.exists, tt.installed, tt.running, tt.installDismissed, tt.updateDismissed, false)
			if got.Show != tt.show || got.Update != tt.update {
				t.Fatalf("plan = show %v/update %v, want %v/%v", got.Show, got.Update, tt.show, tt.update)
			}
		})
	}
}

func TestMakePlanPackageManagerNeverOffers(t *testing.T) {
	paths := Paths{InstallExe: `C:\Users\me\AppData\Local\Programs\Packstring\packstring.exe`}
	// Even with an older per-user copy present, Scoop owns this one.
	got := MakePlan(`C:\Users\me\scoop\apps\packstring\current\packstring.exe`, "Scoop", paths, true, "1.1.9", "1.2.0", false, "", false)
	if got.Show || got.Update || got.PackageManager != "Scoop" {
		t.Fatalf("plan = %#v, want no offer from Scoop", got)
	}
}

func TestPackageManager(t *testing.T) {
	scoopFiles := map[string]bool{
		filepath.Join(filepath.FromSlash("C:/Users/me/scoop/apps/packstring/current"), "manifest.json"): true,
		filepath.Join(filepath.FromSlash("D:/Scoop/apps/packstring/0.1.33"), "manifest.json"):           true,
	}
	exists := func(p string) bool { return scoopFiles[p] }
	for _, tt := range []struct{ exe, want string }{
		{"C:/Users/me/scoop/apps/packstring/current/packstring.exe", "Scoop"},
		{"D:/Scoop/apps/packstring/0.1.33/packstring.exe", "Scoop"},
		// An apps\packstring folder without Scoop's manifest is just a folder.
		{"C:/apps/packstring/current/packstring.exe", ""},
		{"C:/Users/me/AppData/Local/Microsoft/WinGet/Packages/Packstring.Packstring_Microsoft.Winget.Source_8wekyb3d8bbwe/packstring.exe", "winget"},
		{"C:/Program Files/WinGet/Packages/Packstring.Packstring_Microsoft.Winget.Source_8wekyb3d8bbwe/packstring.exe", "winget"},
		{"C:/Users/me/AppData/Local/Microsoft/WinGet/Links/packstring.exe", "winget"},
		{"C:/Users/me/AppData/Local/Microsoft/WinGet/Packages/Other.App_x/packstring.exe", ""},
		{"C:/Users/me/Downloads/packstring-0.1.33-windows-amd64/packstring.exe", ""},
		{"C:/Users/me/AppData/Local/Programs/Packstring/packstring.exe", ""},
		{"", ""},
	} {
		exe := filepath.FromSlash(tt.exe)
		if got := PackageManager(exe, exists); got != tt.want {
			t.Errorf("PackageManager(%q) = %q, want %q", exe, got, tt.want)
		}
	}
}

func TestCompareVersions(t *testing.T) {
	for _, tt := range []struct {
		a, b string
		want int
		ok   bool
	}{
		{"v1.2.0", "1.2", 0, true},
		{"1.2.0", "1.10.0", -1, true},
		{"1.2.0-beta.2", "1.2.0-beta.10", -1, true},
		{"1.2.0-beta", "1.2.0", -1, true},
		{"dev", "1.2.0", 0, false},
	} {
		got, ok := CompareVersions(tt.a, tt.b)
		if got != tt.want || ok != tt.ok {
			t.Errorf("CompareVersions(%q, %q) = %d/%v, want %d/%v", tt.a, tt.b, got, ok, tt.want, tt.ok)
		}
	}
}

func TestManagedShortcutPaths(t *testing.T) {
	paths := Paths{DesktopShortcut: `C:\Users\me\Desktop\Packstring.lnk`, StartMenuShortcut: `C:\Users\me\Start\Packstring.lnk`}
	got := ManagedShortcutPaths([]string{paths.DesktopShortcut, `C:\Users\me\other.lnk`, paths.DesktopShortcut}, paths)
	if !reflect.DeepEqual(got, []string{paths.DesktopShortcut}) {
		t.Fatalf("ManagedShortcutPaths = %v", got)
	}
}

func TestCleanupScriptQuotesAndScope(t *testing.T) {
	paths := Paths{InstallDir: `C:\Users\O'Brien\AppData\Local\Programs\Packstring`, InstallExe: `C:\Users\O'Brien\AppData\Local\Programs\Packstring\packstring.exe`}
	got := CleanupScript(4242, paths)
	for _, want := range []string{
		"Wait-Process -Id 4242",
		`'C:\Users\O''Brien\AppData\Local\Programs\Packstring\packstring.exe'`,
		`'C:\Users\O''Brien\AppData\Local\Programs\Packstring\packstring.exe.version'`,
		`$dir = 'C:\Users\O''Brien\AppData\Local\Programs\Packstring'`,
		"-not (Get-ChildItem -LiteralPath $dir -Force)",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("script lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "-Recurse") {
		t.Error("cleanup must never remove recursively")
	}
}
