package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/packstring/packstring/internal/configstore"
	"github.com/packstring/packstring/internal/gpu"
)

func TestPreviewAddTextDoesNotWrite(t *testing.T) {
	current := "models: {}\n"
	model := configstore.NewModel{ID: "chat", Cmd: "llama-server --port ${PORT}"}
	preview, err := previewAddText(current, "base", model, nil)
	if err != nil {
		t.Fatal(err)
	}
	if preview.Current != current || preview.BaseHash != "base" || preview.ID != "chat" {
		t.Fatalf("preview metadata = %+v", preview)
	}
	if preview.Text == current {
		t.Fatal("preview did not add the model")
	}
	if current != "models: {}\n" {
		t.Fatal("preview changed its input")
	}
}

func TestNormalizeConfigTextKeepsLineEnding(t *testing.T) {
	for _, tc := range []struct {
		name, in, want string
	}{
		{name: "empty", in: "", want: ""},
		{name: "lf", in: "models: {}", want: "models: {}\n"},
		{name: "crlf", in: "models: {}\r\nhealthCheckTimeout: 300", want: "models: {}\r\nhealthCheckTimeout: 300\r\n"},
		{name: "already terminated", in: "models: {}\n", want: "models: {}\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := normalizeConfigText(tc.in); got != tc.want {
				t.Fatalf("normalizeConfigText(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestPreviewRemoveDoesNotWrite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	current := "models:\n  chat:\n    cmd: llama-server --port ${PORT}\n"
	if err := os.WriteFile(path, []byte(current), 0o644); err != nil {
		t.Fatal(err)
	}
	settings := &settingsStore{path: filepath.Join(dir, "settings.json"), s: Settings{ConfigPath: path}}
	m := &ModelsService{sup: NewSupervisorService(settings)}
	preview, err := m.PreviewRemove("chat")
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != current {
		t.Fatalf("preview wrote config: %q", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "backups")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("preview created backups: %v", err)
	}
	if preview.Current != current || preview.Text == current || preview.BaseHash == "" {
		t.Fatalf("preview = %+v", preview)
	}
}

type previewGPUProvider struct{ gpus []gpu.GPU }

func (p previewGPUProvider) Name() string                  { return "preview" }
func (p previewGPUProvider) List() ([]gpu.GPU, error)      { return p.gpus, nil }
func (p previewGPUProvider) Sample() ([]gpu.Sample, error) { return nil, nil }

func TestPreviewMoveDoesNotWrite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	current := "models:\n  chat:\n    cmd: llama-server -m missing.gguf --device CUDA0\n"
	if err := os.WriteFile(path, []byte(current), 0o644); err != nil {
		t.Fatal(err)
	}
	settings := &settingsStore{path: filepath.Join(dir, "settings.json"), s: Settings{ConfigPath: path}}
	sup := NewSupervisorService(settings)
	lanes := NewLanesService(sup, &GPUService{provider: previewGPUProvider{gpus: []gpu.GPU{
		{Index: 0, Name: "GPU 0", Vendor: "nvidia", TotalMiB: 16000},
		{Index: 1, Name: "GPU 1", Vendor: "nvidia", TotalMiB: 16000},
	}}})
	m := NewModelsService(settings, sup, nil, lanes, nil)
	// GPU 5 doesn't exist: the preview reads and parses the config, then
	// stops before asking this PC's llama-server builds for their devices
	// (which would make the test depend on the machine).
	if _, err := m.PreviewMove("chat", 5); err == nil || !strings.Contains(err.Error(), "unknown GPU") {
		t.Fatalf("err = %v, want unknown GPU", err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != current {
		t.Fatalf("preview wrote config: %q", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "backups")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("preview created backups: %v", err)
	}
}
