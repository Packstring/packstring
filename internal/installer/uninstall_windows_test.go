//go:build windows

package installer

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func fakeInstall(t *testing.T) Paths {
	t.Helper()
	// An apostrophe checks the PowerShell quoting (C:\Users\O'Brien).
	dir := filepath.Join(t.TempDir(), "O'Brien", "Programs", InstallFolder)
	paths := PathsFor(filepath.Dir(filepath.Dir(dir)), t.TempDir(), t.TempDir())
	if paths.InstallDir != dir {
		t.Fatalf("install dir = %s, want %s", paths.InstallDir, dir)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{paths.InstallExe, paths.InstallExe + ".version"} {
		if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return paths
}

func TestRemoveInstalledFromAnotherCopy(t *testing.T) {
	paths := fakeInstall(t)
	deferred, err := RemoveInstalled(paths, `C:\Downloads\packstring.exe`, os.Getpid())
	if err != nil || deferred {
		t.Fatalf("RemoveInstalled = %v, %v; want done now", deferred, err)
	}
	if _, err := os.Stat(paths.InstallDir); !os.IsNotExist(err) {
		t.Fatalf("install folder still there: %v", err)
	}
}

func TestRemoveInstalledKeepsOtherFiles(t *testing.T) {
	paths := fakeInstall(t)
	other := filepath.Join(paths.InstallDir, "notes.txt")
	if err := os.WriteFile(other, []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := RemoveInstalled(paths, `C:\Downloads\packstring.exe`, os.Getpid()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(other); err != nil {
		t.Fatalf("a file Packstring didn't write was removed: %v", err)
	}
	if _, err := os.Stat(paths.InstallExe); !os.IsNotExist(err) {
		t.Fatalf("installed exe still there: %v", err)
	}
}

// The running installed copy is removed by PowerShell after it exits. A
// short-lived ping stands in for Packstring.
func TestCleanupAfterExit(t *testing.T) {
	paths := fakeInstall(t)
	stand := exec.Command("ping", "-n", "3", "127.0.0.1")
	if err := stand.Start(); err != nil {
		t.Fatal(err)
	}
	deferred, err := RemoveInstalled(paths, paths.InstallExe, stand.Process.Pid)
	if err != nil || !deferred {
		t.Fatalf("RemoveInstalled = %v, %v; want deferred", deferred, err)
	}
	if _, err := os.Stat(paths.InstallExe); err != nil {
		t.Fatalf("removed before the process exited: %v", err)
	}
	_ = stand.Wait()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(paths.InstallDir); os.IsNotExist(err) {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatal("install folder was not removed after the process exited")
}
