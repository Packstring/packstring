package main

import (
	"path/filepath"
	"testing"
)

func TestClampZoom(t *testing.T) {
	for in, want := range map[float64]float64{0: 1, -1: 1, 1.04: 1, 1.26: 1.3, 0.1: 0.5, 5: 2} {
		if got := clampZoom(in); got < want-1e-9 || got > want+1e-9 {
			t.Errorf("clampZoom(%v) = %v, want %v", in, got, want)
		}
	}
}

func TestVersionDefault(t *testing.T) {
	if got := (&UIService{}).Version(); got != "dev" {
		t.Fatalf("Version() = %q, want dev", got)
	}
}

func TestReadmeImagesSetting(t *testing.T) {
	st := &settingsStore{path: filepath.Join(t.TempDir(), "settings.json"), s: defaultSettings()}
	u := &UIService{st: st}
	if !u.ReadmeImages() {
		t.Fatal("README images should be enabled by default")
	}
	if got, err := u.SetReadmeImages(false); err != nil || got {
		t.Fatalf("SetReadmeImages(false) = %v, %v", got, err)
	}
	if u.ReadmeImages() || !st.get().HideReadmeImages {
		t.Fatal("README image setting was not hidden")
	}

	again := &settingsStore{path: st.path}
	if err := again.load(); err != nil {
		t.Fatal(err)
	}
	if got := (&UIService{st: again}).ReadmeImages(); got {
		t.Fatal("saved README image setting was not loaded")
	}
}
