package main

import (
	"archive/tar"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWriteTarballSetsModesAndLayout(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	files := []file{
		{src: write("bin", "\x7fELF..."), name: "packstring-agent", mode: 0o755},
		{src: write("install.sh", "#!/usr/bin/env bash\necho hi\n"), name: "install.sh", mode: 0o755, text: true},
		{src: write("agent.yaml", "a: 1\n"), name: "agent.yaml", mode: 0o644, text: true},
		{src: write("LICENSE", "Apache\n"), name: "LICENSE", mode: 0o644, text: true},
		{src: write("NOTICE", "Notice\n"), name: "NOTICE", mode: 0o644, text: true},
		{src: write("THIRD_PARTY_NOTICES.md", "Third party\n"), name: "THIRD_PARTY_NOTICES.md", mode: 0o644, text: true},
		{src: write("THIRD_PARTY_LICENSES.txt", "Licence\n"), name: "THIRD_PARTY_LICENSES.txt", mode: 0o644, text: true},
	}
	out := filepath.Join(dir, "pkg.tar.gz")
	if err := writeTarball(out, "pkg", files, time.Unix(0, 0)); err != nil {
		t.Fatal(err)
	}

	f, err := os.Open(out)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	got := map[string]int64{}
	bodies := map[string]string{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		got[h.Name] = h.Mode
		b, _ := io.ReadAll(tr)
		bodies[h.Name] = string(b)
	}
	want := map[string]int64{
		"pkg/":                         0o755,
		"pkg/packstring-agent":         0o755,
		"pkg/install.sh":               0o755,
		"pkg/agent.yaml":               0o644,
		"pkg/LICENSE":                  0o644,
		"pkg/NOTICE":                   0o644,
		"pkg/THIRD_PARTY_NOTICES.md":   0o644,
		"pkg/THIRD_PARTY_LICENSES.txt": 0o644,
	}
	for name, mode := range want {
		if got[name] != mode {
			t.Errorf("%s mode = %o, want %o (entries: %v)", name, got[name], mode, got)
		}
	}
	if len(got) != len(want) {
		t.Errorf("entries = %v, want %v", got, want)
	}
	if bodies["pkg/install.sh"] != "#!/usr/bin/env bash\necho hi\n" {
		t.Errorf("install.sh body changed: %q", bodies["pkg/install.sh"])
	}
}

func TestWriteTarballConvertsCRLF(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "install.sh")
	if err := os.WriteFile(src, []byte("#!/usr/bin/env bash\r\necho ok\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "pkg.tar.gz")
	if err := writeTarball(out, "pkg", []file{{src: src, name: "install.sh", mode: 0o755, text: true}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(out)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			t.Fatal("install.sh missing from tarball")
		}
		if err != nil {
			t.Fatal(err)
		}
		if h.Name != "pkg/install.sh" {
			continue
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		if string(data) != "#!/usr/bin/env bash\necho ok\n" {
			t.Fatalf("install.sh = %q, want LF line endings", data)
		}
		return
	}
}

func TestWriteTarballRejectsStrayCR(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "install.sh")
	if err := os.WriteFile(src, []byte("echo a\rb\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "pkg.tar.gz")
	err := writeTarball(out, "pkg", []file{{src: src, name: "install.sh", mode: 0o755, text: true}}, time.Now())
	if err == nil || !strings.Contains(err.Error(), "stray CR") {
		t.Fatalf("err = %v, want stray CR error", err)
	}
	if _, statErr := os.Stat(out); !os.IsNotExist(statErr) {
		t.Errorf("partial tarball left behind: %v", statErr)
	}
}

// The real packaging/linux files must stay LF in the checkout, or the
// release tarball step fails.
func TestPackagingFilesHaveLF(t *testing.T) {
	for _, name := range []string{"install.sh", "agent.yaml", "packstring-agent.service"} {
		data, err := os.ReadFile(filepath.Join("..", "..", "..", "packaging", "linux", name))
		if err != nil {
			t.Fatal(err)
		}
		if strings.ContainsRune(string(data), '\r') {
			t.Errorf("packaging/linux/%s contains CR", name)
		}
	}
}

func TestRunRejectsBadVersion(t *testing.T) {
	if err := run("v0.1.0", t.TempDir(), "dummy"); err == nil {
		t.Fatal("run accepted a version with a leading v")
	}
}
