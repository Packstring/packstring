package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/packstring/packstring/internal/configstore"
)

// Saves that start from the same version of config.yaml must not both win:
// one is written, the others get a conflict instead of overwriting it.
// (Saves are too quick here to hit the race reliably without saveMu; this
// pins the intended outcome rather than proving the race.)
func TestConcurrentSavesDontOverwrite(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "config.yaml")
	base := "models: {}\n"
	if err := os.WriteFile(cfg, []byte(base), 0o644); err != nil {
		t.Fatal(err)
	}
	st := &settingsStore{path: filepath.Join(dir, "settings.json"), s: Settings{
		ConfigPath:    cfg,
		LlamaSwapPath: filepath.Join(dir, "no-llama-swap.exe"), // not found: skip llama-swap -validate
	}}
	c := NewConfigService(NewSupervisorService(st))
	hash := configstore.HashText(base)

	const n = 20
	var wg sync.WaitGroup
	results := make([]SaveResult, n)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			text := fmt.Sprintf("# writer %d\nmodels: {}\n", i)
			r, err := c.save(text, hash, false)
			if err != nil {
				t.Errorf("save %d: %v", i, err)
			}
			results[i] = r
		}()
	}
	wg.Wait()

	saved, conflicts, winner := 0, 0, -1
	for i, r := range results {
		switch {
		case r.Saved:
			saved++
			winner = i
		case r.Conflict:
			conflicts++
		}
	}
	if saved != 1 || conflicts != n-1 {
		t.Fatalf("saved %d, conflicts %d; want 1 and %d", saved, conflicts, n-1)
	}
	got, _ := os.ReadFile(cfg)
	if !strings.HasPrefix(string(got), fmt.Sprintf("# writer %d\n", winner)) {
		t.Errorf("file holds %q, want writer %d's text", got, winner)
	}
}
