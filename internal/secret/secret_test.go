package secret

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestRoundTrip(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("DPAPI is Windows-only")
	}
	f := File{Path: filepath.Join(t.TempDir(), "s", "token.bin")}
	if _, err := f.Load(); !errors.Is(err, ErrNotSet) {
		t.Fatalf("empty Load err = %v", err)
	}
	const value = "hf_fakeTokenForTestsOnly0123456789"
	if err := f.Save(value); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(f.Path)
	if strings.Contains(string(raw), value) || strings.Contains(string(raw), "hf_") {
		t.Error("secret stored in plain text")
	}
	got, err := f.Load()
	if err != nil || got != value {
		t.Fatalf("Load = %q, %v", got, err)
	}
	// Tampering is detected.
	raw[len(raw)-1] ^= 0xff
	os.WriteFile(f.Path, raw, 0o600)
	if _, err := f.Load(); err == nil {
		t.Error("tampered blob decrypted")
	}
	if err := f.Delete(); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Load(); !errors.Is(err, ErrNotSet) {
		t.Error("still there after Delete")
	}
}
