package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/packstring/packstring/internal/presets"
)

// The Add model form's context, KV cache and flash-attention fields win over
// the preset; its other options (sampling, slots) still apply.
func TestPresetAppliesBeneathForm(t *testing.T) {
	s := &PresetsService{store: presets.NewStore(filepath.Join(t.TempDir(), "presets.json"))}
	out, err := s.applyBeneathForm(`llama-server -m a.gguf -c 4096 -ctk q4_0 -ctv q4_0 -fa off --port ${PORT}`, "Coding")
	if err != nil {
		t.Fatal(err)
	}
	for _, keep := range []string{"-c 4096", "-ctk q4_0", "-ctv q4_0", "-fa off", "--temp 0.2", "--parallel 2"} {
		if !strings.Contains(out, keep) {
			t.Errorf("got %q, missing %q", out, keep)
		}
	}
}
