package tune

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

type Version struct {
	AppliedAt   time.Time   `json:"appliedAt"`
	Mode        string      `json:"mode,omitempty"`
	Fingerprint Fingerprint `json:"fingerprint"`
	Flags       []string    `json:"flags"`
	Score       Score       `json:"score"`
	Default     Score       `json:"default"`
	PreviousCmd string      `json:"previousCmd"`
	Cmd         string      `json:"cmd"`
}

type History struct {
	mu     sync.Mutex
	path   string
	Models map[string][]Version `json:"models"`
}

func OpenHistory(path string) (*History, error) {
	h := &History{path: path, Models: map[string][]Version{}}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return h, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, h); err != nil {
		return nil, err
	}
	if h.Models == nil {
		h.Models = map[string][]Version{}
	}
	h.path = path
	return h, nil
}

// errNoHistory is returned by a nil History, so callers need no nil checks.
var errNoHistory = errors.New("tune history is unavailable")

func (h *History) List(model string) []Version {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]Version(nil), h.Models[model]...)
}

// RollbackCommand returns the command recorded before one applied version.
// The caller still previews and saves it through the config service.
func (h *History) RollbackCommand(model string, index int) (string, error) {
	if h == nil {
		return "", errNoHistory
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	versions := h.Models[model]
	if index < 0 || index >= len(versions) {
		return "", fmt.Errorf("unknown tune history version %d", index)
	}
	return versions[index].PreviousCmd, nil
}

func (h *History) Add(model string, v Version) error {
	if h == nil {
		return errNoHistory
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if v.AppliedAt.IsZero() {
		v.AppliedAt = time.Now().UTC()
	}
	h.Models[model] = append(h.Models[model], v)
	b, err := json.MarshalIndent(h, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(h.path), 0o755); err != nil {
		return err
	}
	tmp := h.path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, h.path); err != nil {
		return err
	}
	return nil
}
