package main

import (
	"regexp"
	"strings"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"

	"github.com/packstring/packstring/internal/logstore"
)

const (
	configRejectionWindow = 10 * time.Second
	configRejectionPoll   = 100 * time.Millisecond
)

// ConfigRejection asks the UI whether to restore BackupID.
type ConfigRejection struct {
	BackupID    string `json:"backupId"`
	CurrentHash string `json:"currentHash"`
	Error       string `json:"error"`
}

const ConfigRejectedEvent = "config:rejected"

func init() {
	application.RegisterEvent[ConfigRejection](ConfigRejectedEvent)
}

// llama-swap (v274, -watch-config) logs these on its own output when it
// re-reads config.yaml, as seen in real logs:
//
//	[INFO] reloading configuration
//	[INFO] configuration reloaded
//	[WARN] failed to reload config: failed to parse config C:\...\config.yaml: yaml: line 12: mapping values are not allowed in this context
//
// On a failure it keeps running with the old config. Matching only its
// "failed to reload config" message (not any line mentioning "config" and
// "failed") keeps a model whose name contains "config" from looking like a
// rejection.
var (
	configRejectionRE = regexp.MustCompile(`(?i)\bfailed to reload config\b`)
	configReloadedRE  = regexp.MustCompile(`(?i)\bconfiguration reloaded\b`)
	levelPrefixRE     = regexp.MustCompile(`(?i)^\[(?:warn|error)\]`)
)

// configAccepted reports whether llama-swap logged a successful reload after
// savedAt, so the watch for a rejection can end early.
func configAccepted(entries []logstore.Entry, savedAt time.Time) bool {
	for _, e := range entries {
		if e.Source == logstore.Proxy && !e.Time.Before(savedAt) && configReloadedRE.MatchString(e.Text) {
			return true
		}
	}
	return false
}

// detectConfigRejection only trusts llama-swap's own reload failure in the
// save window. Supervisor exit and model errors are ambiguous during reload.
func detectConfigRejection(entries []logstore.Entry, savedAt, now time.Time) (string, bool) {
	if now.Before(savedAt) || now.Sub(savedAt) > configRejectionWindow {
		return "", false
	}
	for _, e := range entries {
		if e.Source != logstore.Proxy || e.Time.Before(savedAt) || e.Time.After(now) {
			continue
		}
		if e.Level != logstore.Error && e.Level != logstore.Warn {
			continue
		}
		text := strings.TrimSpace(e.Text)
		if configRejectionRE.MatchString(text) {
			text = strings.TrimSpace(levelPrefixRE.ReplaceAllString(text, ""))
			if r := []rune(text); len(r) > 500 {
				text = string(r[:500]) + "…"
			}
			return text, true
		}
	}
	return "", false
}

func emitConfigRejected(rejection ConfigRejection) {
	if app := application.Get(); app != nil {
		app.Event.Emit(ConfigRejectedEvent, rejection)
	}
}
