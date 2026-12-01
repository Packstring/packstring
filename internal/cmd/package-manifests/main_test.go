package main

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRunWritesGoldenManifests(t *testing.T) {
	zipPath := filepath.Join(t.TempDir(), "release.zip")
	writeFakeZip(t, zipPath)
	outDir := filepath.Join(t.TempDir(), "out")
	if err := run("0.1.32", zipPath, outDir); err != nil {
		t.Fatal(err)
	}

	files := []string{
		filepath.Join("manifests", "p", "Packstring", "Packstring", "0.1.32", "Packstring.Packstring.yaml"),
		filepath.Join("manifests", "p", "Packstring", "Packstring", "0.1.32", "Packstring.Packstring.installer.yaml"),
		filepath.Join("manifests", "p", "Packstring", "Packstring", "0.1.32", "Packstring.Packstring.locale.en-US.yaml"),
		"packstring.json",
	}
	for _, relative := range files {
		got, err := os.ReadFile(filepath.Join(outDir, relative))
		if err != nil {
			t.Fatal(err)
		}
		want, err := os.ReadFile(filepath.Join("testdata", relative))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s differs from golden file", relative)
		}
	}
}

func TestRunRejectsInvalidInputs(t *testing.T) {
	zipPath := filepath.Join(t.TempDir(), "release.zip")
	writeFakeZip(t, zipPath)
	if err := run("v0.1.32", zipPath, t.TempDir()); err == nil {
		t.Fatal("run accepted a version with a leading v")
	}
	if err := run("0.1.32", "", t.TempDir()); err == nil {
		t.Fatal("run accepted an empty zip path")
	}
}

func writeFakeZip(t *testing.T, path string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	// Closed again below to check the error; this covers the t.Fatal paths.
	defer f.Close()
	zw := zip.NewWriter(f)
	header := &zip.FileHeader{Name: "packstring.exe", Method: zip.Store}
	header.SetModTime(time.Unix(0, 0))
	w, err := zw.CreateHeader(header)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("fake executable")); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}
