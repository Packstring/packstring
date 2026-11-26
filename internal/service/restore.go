package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

const (
	defaultCrashLimit  = 3
	defaultCrashWindow = 10 * time.Minute
)

// RestoreState is the small status surface shared by the Windows runtime and
// the pipe response. The strings are deliberately plain English for the UI.
type RestoreState struct {
	State   string
	Message string
	Count   int
}

const (
	RestoreIdle      = "idle"
	RestoreRestoring = "restoring"
	RestoreRestored  = "restored"
	RestoreSkipped   = "skipped"
	RestoreBlocked   = "blocked"
	RestoreFailed    = "failed"
)

// RestorePlanInput describes one restore decision. It is pure so crash-loop
// behaviour and config removals can be tested without a Windows service.
type RestorePlanInput struct {
	Remembered        []string
	Configured        map[string]bool
	RestoreLastModels bool
	ColdStart         bool
	UnexpectedExit    bool
	CrashTimes        []time.Time
	Now               time.Time
	CrashLimit        int
	CrashWindow       time.Duration
}

// RestorePlan is the ordered, config-filtered set of load requests.
type RestorePlan struct {
	IDs     []string
	Skipped []string
	Allowed bool
	Reason  string
}

func PlanRestore(in RestorePlanInput) RestorePlan {
	plan := RestorePlan{}
	switch {
	case !in.RestoreLastModels:
		plan.Reason = "restoring the last models is disabled"
	case !in.ColdStart && !in.UnexpectedExit:
		plan.Reason = "restore was not requested"
	case CrashLoopBlocked(in.CrashTimes, in.Now, in.CrashLimit, in.CrashWindow):
		plan.Reason = fmt.Sprintf("not restoring after %d llama-swap crashes in %s", crashCount(in.CrashTimes, in.Now, in.CrashWindow), normalizedCrashWindow(in.CrashWindow))
	default:
		seen := map[string]bool{}
		for _, id := range in.Remembered {
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			if !in.Configured[id] {
				plan.Skipped = append(plan.Skipped, id)
				continue
			}
			plan.IDs = append(plan.IDs, id)
		}
		plan.Allowed = len(plan.IDs) > 0
		if !plan.Allowed {
			plan.Reason = "there are no remembered models in config.yaml"
		}
	}
	return plan
}

func CrashLoopBlocked(times []time.Time, now time.Time, limit int, window time.Duration) bool {
	if limit <= 0 {
		limit = defaultCrashLimit
	}
	if window <= 0 {
		window = defaultCrashWindow
	}
	return crashCount(times, now, window) >= limit
}

func crashCount(times []time.Time, now time.Time, window time.Duration) int {
	if window <= 0 {
		window = defaultCrashWindow
	}
	cutoff := now.Add(-window)
	n := 0
	for _, at := range times {
		if !at.Before(cutoff) && !at.After(now) {
			n++
		}
	}
	return n
}

func normalizedCrashWindow(window time.Duration) time.Duration {
	if window <= 0 {
		return defaultCrashWindow
	}
	return window
}

type rememberedFile struct {
	Models []string `json:"models"`
}

// LoadRememberedModels reads the last successfully observed order. A missing
// file is the normal first-start case.
func LoadRememberedModels(path string) ([]string, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var f rememberedFile
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, fmt.Errorf("read remembered models: %w", err)
	}
	return uniqueModels(f.Models), nil
}

// SaveRememberedModels replaces running.json with a flushed, same-directory
// temporary file. replaceFile supplies an atomic Windows replacement.
func SaveRememberedModels(path string, ids []string) error {
	if path == "" {
		return errors.New("remembered models path is empty")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(rememberedFile{Models: uniqueModels(ids)}, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	tmp, err := os.CreateTemp(filepath.Dir(path), ".running-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return replaceFile(tmpName, path)
}

func uniqueModels(ids []string) []string {
	out := make([]string, 0, len(ids))
	seen := map[string]bool{}
	for _, id := range ids {
		if id != "" && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}
