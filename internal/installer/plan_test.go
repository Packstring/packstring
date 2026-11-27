package installer

import (
	"path/filepath"
	"reflect"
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
			got := MakePlan(tt.exe, paths, tt.exists, tt.installed, tt.running, tt.installDismissed, tt.updateDismissed, false)
			if got.Show != tt.show || got.Update != tt.update {
				t.Fatalf("plan = show %v/update %v, want %v/%v", got.Show, got.Update, tt.show, tt.update)
			}
		})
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
