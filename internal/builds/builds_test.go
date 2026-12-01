package builds

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func makeZip(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for name, body := range files {
		f, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		f.Write([]byte(body))
	}
	w.Close()
	return b.Bytes()
}

func sum(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func memoryClient(files map[string][]byte) *http.Client {
	return &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		body, ok := files[filepath.Base(r.URL.Path)]
		if !ok {
			return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("not found")), Request: r}, nil
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(body)), Request: r}, nil
	})}
}

// fakeGitHub serves a releases list and its asset files.
func fakeGitHub(t *testing.T, files map[string][]byte, badDigest string) *httptest.Server {
	t.Helper()
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/releases" {
			type asset struct {
				Name   string `json:"name"`
				URL    string `json:"browser_download_url"`
				Size   int64  `json:"size"`
				Digest string `json:"digest"`
			}
			var as []asset
			for name, body := range files {
				d := "sha256:" + sum(body)
				if name == badDigest {
					d = "sha256:" + strings.Repeat("0", 64)
				}
				as = append(as, asset{name, srv.URL + "/dl/" + name, int64(len(body)), d})
			}
			json.NewEncoder(w).Encode([]any{
				map[string]any{"tag_name": "v1.0.0", "assets": []asset{{Name: "nightly-tag.txt"}}},
				map[string]any{"tag_name": "b12627", "published_at": "2026-11-22T03:51:24Z", "html_url": "https://example/rel", "assets": as},
			})
			return
		}
		if name, ok := strings.CutPrefix(r.URL.Path, "/dl/"); ok {
			if body, ok := files[name]; ok {
				w.Write(body)
				return
			}
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func releaseFiles(t *testing.T) map[string][]byte {
	return map[string][]byte{
		"llama-b12627-bin-win-vulkan-x64.zip":    makeZip(t, map[string]string{"llama-server.exe": "vk", "ggml-vulkan.dll": "x"}),
		"llama-b12627-bin-win-cuda-12.4-x64.zip": makeZip(t, map[string]string{"llama-server.exe": "cuda", "ggml-cuda.dll": "x"}),
		"cudart-llama-bin-win-cuda-12.4-x64.zip": makeZip(t, map[string]string{"cudart64_12.dll": "rt", "cublas64_12.dll": "rt"}),
		"llama-b12627-bin-win-cuda-13.5-x64.zip": makeZip(t, map[string]string{"llama-server.exe": "cuda13"}), // no runtime: dropped
		"llama-b12627-bin-win-sycl-x64.zip":      makeZip(t, map[string]string{"llama-server.exe": "sycl"}),
		"llama-b12627-bin-win-vulkan-arm64.zip":  makeZip(t, map[string]string{"llama-server.exe": "arm"}), // not x64
		"llama-b12627-bin-win-rocm-10.0-x64.zip": makeZip(t, map[string]string{"llama-server.exe": "rocm"}),
		"llama-b12627-bin-ubuntu-vulkan-x64.zip": makeZip(t, map[string]string{"llama-server": "linux"}),
	}
}

func TestLatestParsesFlavors(t *testing.T) {
	srv := fakeGitHub(t, releaseFiles(t), "")
	rel, err := Latest(context.Background(), srv.Client(), srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if rel.Tag != "b12627" {
		t.Errorf("tag = %q (v1.0.0 has no binaries and must be skipped)", rel.Tag)
	}
	var ids []string
	for _, f := range rel.Flavors {
		ids = append(ids, f.ID)
	}
	if strings.Join(ids, ",") != "vulkan,cuda-12.4,rocm-10.0,sycl" {
		t.Errorf("flavors = %v", ids)
	}
	if cuda := rel.Flavors[1]; len(cuda.Assets) != 2 || !strings.HasPrefix(cuda.Assets[1].Name, "cudart-") {
		t.Errorf("CUDA flavor should bundle its runtime: %+v", cuda.Assets)
	}
	if sycl := rel.Flavors[3]; sycl.Label != "SYCL (oneAPI)" || sycl.Framework != "SYCL" || !strings.Contains(sycl.For, "Intel") || len(sycl.Assets) != 1 {
		t.Errorf("SYCL flavor = %+v", sycl)
	}
}

func TestInstallCUDA(t *testing.T) {
	srv := fakeGitHub(t, releaseFiles(t), "")
	rel, _ := Latest(context.Background(), srv.Client(), srv.URL)
	root := t.TempDir()
	var last int64
	exe, err := Install(context.Background(), srv.Client(), root, rel.Tag, rel.Flavors[1], func(done, total int64, _ string) {
		if done < last || done > total {
			t.Errorf("progress went %d -> %d of %d", last, done, total)
		}
		last = done
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(root, "b12627-cuda-12.4", "llama-server.exe"); exe != want {
		t.Errorf("exe = %s, want %s", exe, want)
	}
	// The CUDA runtime lands next to llama-server.exe.
	if _, err := os.Stat(filepath.Join(filepath.Dir(exe), "cudart64_12.dll")); err != nil {
		t.Error("cudart not installed next to llama-server.exe")
	}
	if got := Installed(root); len(got) != 1 || got[0] != exe {
		t.Errorf("Installed = %v", got)
	}
	// No temp folders left behind.
	entries, _ := os.ReadDir(root)
	if len(entries) != 1 {
		t.Errorf("root has %d entries", len(entries))
	}
	if err := Remove(root, exe); err != nil {
		t.Fatal(err)
	}
	if Installed(root) != nil {
		t.Error("still installed after Remove")
	}
}

func TestInstallKeepsPreviousBuildOfFlavor(t *testing.T) {
	zipBytes := makeZip(t, map[string]string{"llama-server.exe": "new"})
	files := map[string][]byte{"build.zip": zipBytes}
	f := Flavor{ID: "vulkan", Assets: []Asset{{Name: "build.zip", URL: "https://example/build.zip", Size: int64(len(zipBytes)), SHA256: sum(zipBytes)}}}
	root := t.TempDir()
	if _, err := Install(context.Background(), memoryClient(files), root, "b12627", f, nil, false); err != nil {
		t.Fatal(err)
	}
	if _, err := Install(context.Background(), memoryClient(files), root, "b12631", f, nil, false); err != nil {
		t.Fatal(err)
	}
	for _, tag := range []string{"b12627", "b12631"} {
		if _, err := os.Stat(filepath.Join(root, tag+"-vulkan", "llama-server.exe")); err != nil {
			t.Errorf("%s was not kept: %v", tag, err)
		}
	}
}

func TestInstallMergesTopLevelBuildAndRuntime(t *testing.T) {
	files := map[string][]byte{
		"llama-b12627-bin-win-cuda-12.4-x64.zip": makeZip(t, map[string]string{
			"llama-cuda/llama-server.exe": "cuda",
		}),
		"cudart-llama-bin-win-cuda-12.4-x64.zip": makeZip(t, map[string]string{
			"cudart/cudart64_12.dll": "runtime",
		}),
	}
	root := t.TempDir()
	f := Flavor{ID: "cuda-12.4", Assets: []Asset{
		{Name: "llama-b12627-bin-win-cuda-12.4-x64.zip", URL: "https://example/llama-b12627-bin-win-cuda-12.4-x64.zip", Size: int64(len(files["llama-b12627-bin-win-cuda-12.4-x64.zip"])), SHA256: sum(files["llama-b12627-bin-win-cuda-12.4-x64.zip"])},
		{Name: "cudart-llama-bin-win-cuda-12.4-x64.zip", URL: "https://example/cudart-llama-bin-win-cuda-12.4-x64.zip", Size: int64(len(files["cudart-llama-bin-win-cuda-12.4-x64.zip"])), SHA256: sum(files["cudart-llama-bin-win-cuda-12.4-x64.zip"])},
	}}
	exe, err := Install(context.Background(), memoryClient(files), root, "b12627", f, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(exe), "cudart64_12.dll")); err != nil {
		t.Error("cudart not merged next to llama-server.exe")
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(exe), "llama-cuda")); !os.IsNotExist(err) {
		t.Error("top-level build folder was installed inside the final folder")
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(exe), "cudart")); !os.IsNotExist(err) {
		t.Error("top-level runtime folder was installed inside the final folder")
	}
}

// Extra assets keep their folder structure, and never overwrite a file the
// build itself ships.
func TestMergeFilesKeepsStructureAndBuildFiles(t *testing.T) {
	from := t.TempDir()
	to := filepath.Join(from, "llama-cuda")
	write := func(p, s string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(to, "llama-server.exe"), "exe")
	write(filepath.Join(to, "LICENSE"), "llama.cpp licence")
	write(filepath.Join(from, "cudart64_12.dll"), "runtime")
	write(filepath.Join(from, "LICENSE"), "cuda licence")
	write(filepath.Join(from, "docs", "notes.txt"), "nested")
	if err := mergeFiles(from, to); err != nil {
		t.Fatal(err)
	}
	read := func(p string) string { b, _ := os.ReadFile(p); return string(b) }
	if read(filepath.Join(to, "cudart64_12.dll")) != "runtime" {
		t.Error("runtime DLL not moved beside llama-server.exe")
	}
	if read(filepath.Join(to, "docs", "notes.txt")) != "nested" {
		t.Error("nested folder lost its structure")
	}
	if read(filepath.Join(to, "LICENSE")) != "llama.cpp licence" {
		t.Error("the build's own LICENSE was overwritten")
	}
	if err := mergeFiles(from, filepath.Join(t.TempDir(), "x")); err == nil {
		t.Error("a build folder outside the unpack root was accepted")
	}
}

// The path checks behind removeIncomplete and mergeFiles, tested without
// deleting or moving anything.
func TestIncompleteDirAndInside(t *testing.T) {
	root := t.TempDir()
	cases := []struct {
		final string
		ok    bool
	}{
		{filepath.Join(root, "b1-vulkan"), true},
		{filepath.Join(root, "..build"), true}, // a name starting with "..", still inside
		{root, false},
		{filepath.Dir(root), false},
		{filepath.Join(filepath.Dir(root), "other"), false},
	}
	for _, c := range cases {
		if _, ok := incompleteDir(root, c.final); ok != c.ok {
			t.Errorf("incompleteDir(%q) = %v, want %v", c.final, ok, c.ok)
		}
	}
	for rel, want := range map[string]bool{
		"b1": true, "..build": true, filepath.Join("a", "b"): true,
		".": false, "..": false, filepath.Join("..", "x"): false,
	} {
		if inside(rel) != want {
			t.Errorf("inside(%q) = %v, want %v", rel, !want, want)
		}
	}
}

func TestInstallReplacesIncompleteFinal(t *testing.T) {
	zip := makeZip(t, map[string]string{"llama-server.exe": "vulkan"})
	name := "llama-b12627-bin-win-vulkan-x64.zip"
	f := Flavor{ID: "vulkan", Assets: []Asset{{Name: name, URL: "https://example/" + name, Size: int64(len(zip)), SHA256: sum(zip)}}}
	root := t.TempDir()
	final := Dir(root, "b12627", f.ID)
	if err := os.MkdirAll(final, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(final, "stale.tmp"), []byte("stale"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Install(context.Background(), memoryClient(map[string][]byte{name: zip}), root, "b12627", f, nil, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(final, "stale.tmp")); !os.IsNotExist(err) {
		t.Error("incomplete final folder was not replaced")
	}
	if !fileExists(filepath.Join(final, "llama-server.exe")) {
		t.Error("new build was not installed")
	}
}

func TestInstallCancellationCleansTemporaryFiles(t *testing.T) {
	started := make(chan struct{})
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		close(started)
		<-r.Context().Done()
		return nil, r.Context().Err()
	})}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	root := t.TempDir()
	f := Flavor{ID: "vulkan", Assets: []Asset{{Name: "build.zip", URL: "https://example/build.zip", Size: 1, SHA256: sum([]byte("x"))}}}
	done := make(chan error, 1)
	go func() {
		_, err := Install(ctx, client, root, "b12627", f, nil, false)
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("download did not start")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Install error = %v, want context cancellation", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Install did not stop after cancellation")
	}
	if entries, _ := os.ReadDir(root); len(entries) != 0 {
		t.Errorf("cancellation left %d entries behind", len(entries))
	}
}

func TestInstallChecksumMismatch(t *testing.T) {
	srv := fakeGitHub(t, releaseFiles(t), "llama-b12627-bin-win-vulkan-x64.zip")
	rel, _ := Latest(context.Background(), srv.Client(), srv.URL)
	root := t.TempDir()
	_, err := Install(context.Background(), srv.Client(), root, rel.Tag, rel.Flavors[0], nil, false)
	if err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("err = %v, want checksum failure", err)
	}
	if entries, _ := os.ReadDir(root); len(entries) != 0 {
		t.Errorf("left %d entries behind", len(entries))
	}
}

func TestUnzipRefusesEscape(t *testing.T) {
	dir := t.TempDir()
	z := filepath.Join(dir, "evil.zip")
	os.WriteFile(z, makeZip(t, map[string]string{"../escape.txt": "x"}), 0o644)
	if err := unzip(z, filepath.Join(dir, "out")); err == nil {
		t.Error("zip with ../ path was extracted")
	}
	if _, err := os.Stat(filepath.Join(dir, "escape.txt")); err == nil {
		t.Error("file escaped the target folder")
	}
}

func TestZipExpansionLimitsAndSpecialFiles(t *testing.T) {
	tooLarge := &zip.File{FileHeader: zip.FileHeader{Name: "large.bin", UncompressedSize64: maxArchiveEntryBytes + 1}}
	if err := validateZipEntries([]*zip.File{tooLarge}); err == nil {
		t.Fatal("accepted an oversized zip entry")
	}
	symlink := &zip.File{FileHeader: zip.FileHeader{Name: "link", UncompressedSize64: 1}}
	symlink.SetMode(os.ModeSymlink | 0o777)
	if err := validateZipEntries([]*zip.File{symlink}); err == nil {
		t.Fatal("accepted a symlink zip entry")
	}
}

func TestDownloadRejectsInvalidAdvertisedSize(t *testing.T) {
	if _, err := download(context.Background(), nil, Asset{Name: "build.zip", Size: -1}, filepath.Join(t.TempDir(), "build.zip"), nil); err == nil {
		t.Fatal("accepted a negative advertised asset size")
	}
	if _, err := download(context.Background(), nil, Asset{Name: "build.zip", Size: int64(maxArchiveBytes) + 1}, filepath.Join(t.TempDir(), "build.zip"), nil); err == nil {
		t.Fatal("accepted an excessive advertised asset size")
	}
}

func TestAllowedHost(t *testing.T) {
	for u, want := range map[string]bool{
		"https://github.com/ggml-org/llama.cpp/releases/download/b1/x.zip": true,
		"https://objects.githubusercontent.com/x":                          true,
		"http://github.com/x":               false,
		"https://evil.example/x":            false,
		"https://github.com.evil.example/x": false,
	} {
		if allowedHost(u) != want {
			t.Errorf("allowedHost(%s) != %v", u, want)
		}
	}
}

func TestRemoveOnlyUnderRoot(t *testing.T) {
	root := t.TempDir()
	other := t.TempDir()
	for _, tc := range []struct {
		name string
		exe  string
	}{
		{"empty", ""},
		{"relative", filepath.Join("build", "llama-server.exe")},
		{"root itself", root},
		{"root folder", filepath.Join(root, "llama-server.exe")},
		{"deeper", filepath.Join(root, "build", "nested", "llama-server.exe")},
		{"outside", filepath.Join(other, "llama-server.exe")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := Remove(root, tc.exe); err == nil {
				t.Errorf("Remove accepted %q", tc.exe)
			}
		})
	}
	if _, err := os.Stat(other); err != nil {
		t.Error("folder outside root was deleted")
	}
}

// With a drive root as the builds root, Dir(absDir) == absDir == root, so
// the old check passed and Remove would have deleted the whole drive. Only
// the pure check is tested here: never call Remove with a real drive root.
func TestBuildDirRefusesDriveRoot(t *testing.T) {
	tmp := t.TempDir()
	vol := filepath.VolumeName(tmp) + string(filepath.Separator) // C:\ (or / on Linux)
	if dir, err := buildDir(vol, filepath.Join(vol, "llama-server.exe")); err == nil {
		t.Errorf("buildDir accepted the drive root itself (%q)", dir)
	}
	// A normal build folder under that root is still allowed.
	if dir, err := buildDir(tmp, filepath.Join(tmp, "b1-vulkan", "llama-server.exe")); err != nil || dir != filepath.Join(tmp, "b1-vulkan") {
		t.Errorf("normal build: %q, %v", dir, err)
	}
}
