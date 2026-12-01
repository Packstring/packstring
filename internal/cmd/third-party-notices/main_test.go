package main

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFrontendEntriesUseOnlyRuntimePackages(t *testing.T) {
	root := t.TempDir()
	modules := filepath.Join(root, "node_modules")
	for _, dir := range []string{
		filepath.Join(modules, "@scope", "runtime"),
		filepath.Join(modules, "runtime", "node_modules", "nested"),
		filepath.Join(modules, "dev-only"),
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for path, body := range map[string]string{
		filepath.Join(modules, "@scope", "runtime", "LICENSE"):                    "runtime\r\n",
		filepath.Join(modules, "runtime", "node_modules", "nested", "NOTICE.txt"): "nested\n",
		filepath.Join(modules, "dev-only", "LICENSE"):                             "dev\n",
	} {
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	lockPath := filepath.Join(root, "package-lock.json")
	fixture, err := os.ReadFile(filepath.Join("testdata", "package-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lockPath, fixture, 0o644); err != nil {
		t.Fatal(err)
	}

	entries, err := frontendEntries(lockPath, modules)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("got %d entries, want 2: %+v", len(entries), entries)
	}
	if entries[0].Name != "@scope/runtime" || entries[0].Text != "runtime\n" {
		t.Errorf("first entry = %+v", entries[0])
	}
	if entries[1].Name != "nested" {
		t.Errorf("nested package name = %q", entries[1].Name)
	}
}

func TestMatchingLicenseFilesOnlyChecksModuleRoot(t *testing.T) {
	files, err := matchingLicenseFiles(filepath.Join("testdata", "license-files"))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"COPYING.txt", "LICENSE", "NOTICE.md"}
	if strings.Join(files, "|") != strings.Join(want, "|") {
		t.Fatalf("files = %v, want %v", files, want)
	}
}

func TestMatchingLicenseFilesReturnsEmptyWhenAbsent(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "README"), []byte("not a licence"), 0o644); err != nil {
		t.Fatal(err)
	}
	files, err := matchingLicenseFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 0 {
		t.Fatalf("files = %v, want none", files)
	}
}

func TestRenderEntriesSortsByNameVersionAndFile(t *testing.T) {
	text := renderEntries([]licenseEntry{
		{Name: "zeta", Version: "1", FileName: "LICENSE", Text: "z"},
		{Name: "alpha", Version: "2", FileName: "NOTICE", Text: "a2"},
		{Name: "alpha", Version: "1", FileName: "COPYING", Text: "a1c"},
		{Name: "alpha", Version: "1", FileName: "LICENSE", Text: "a1l"},
	})
	positions := []int{
		strings.Index(text, "Name: alpha\nVersion: 1\nLicence file: COPYING"),
		strings.Index(text, "Name: alpha\nVersion: 1\nLicence file: LICENSE"),
		strings.Index(text, "Name: alpha\nVersion: 2\nLicence file: NOTICE"),
		strings.Index(text, "Name: zeta\nVersion: 1\nLicence file: LICENSE"),
	}
	for i, position := range positions {
		if position < 0 || (i > 0 && position <= positions[i-1]) {
			t.Fatalf("entry positions = %v", positions)
		}
	}
	if strings.Contains(text, "\r") {
		t.Fatal("rendered output contains CR")
	}
}

func TestPackageNameHandlesNestedInstallations(t *testing.T) {
	if got := packageName("node_modules/@scope/a/node_modules/b"); got != "b" {
		t.Fatalf("packageName = %q, want b", got)
	}
	if got := packageName("node_modules/@scope/a"); got != "@scope/a" {
		t.Fatalf("packageName = %q, want @scope/a", got)
	}
}

func TestArchiveEntriesFindRequiredPackageRoot(t *testing.T) {
	dir := t.TempDir()
	zipPath := filepath.Join(dir, "release.zip")
	zipFile, err := os.Create(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(zipFile)
	zipRequired := append([]string{}, requiredArchiveFiles...)
	zipRequired = append(zipRequired, "packstring.exe")
	for _, name := range zipRequired {
		writer, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(writer, name); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zipFile.Close(); err != nil {
		t.Fatal(err)
	}
	names, root, err := archiveEntries(zipPath)
	if err != nil || root != "" || len(names) != len(zipRequired) {
		t.Fatalf("zip entries = %v, root %q, err %v", names, root, err)
	}

	tarPath := filepath.Join(dir, "release.tar.gz")
	tarFile, err := os.Create(tarPath)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(tarFile)
	tw := tar.NewWriter(gz)
	packageRoot := "packstring-agent-1.0.0-linux-amd64/"
	if err := tw.WriteHeader(&tar.Header{Name: packageRoot, Typeflag: tar.TypeDir, Mode: 0o755, ModTime: time.Unix(0, 0)}); err != nil {
		t.Fatal(err)
	}
	tarRequired := append([]string{}, requiredArchiveFiles...)
	tarRequired = append(tarRequired, "packstring-agent")
	for _, name := range tarRequired {
		body := []byte(name)
		if err := tw.WriteHeader(&tar.Header{Name: packageRoot + name, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(body)), ModTime: time.Unix(0, 0)}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	if err := tarFile.Close(); err != nil {
		t.Fatal(err)
	}
	names, root, err = archiveEntries(tarPath)
	if err != nil || root != packageRoot || len(names) != len(tarRequired)+1 {
		t.Fatalf("tar entries = %v, root %q, err %v", names, root, err)
	}
}
