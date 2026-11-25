package main

import (
	"strings"
	"testing"
	"time"

	"github.com/packstring/packstring/internal/logstore"
)

func TestDetectConfigRejection(t *testing.T) {
	t0 := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name  string
		entry logstore.Entry
		now   time.Time
		want  bool
	}{
		// The line llama-swap v274 really logged for a bad config.yaml.
		{name: "real reload failure", entry: logstore.Entry{Source: logstore.Proxy, Level: logstore.Warn, Time: t0.Add(time.Second), Text: `[WARN] failed to reload config: failed to parse config C:\Users\x\AppData\Roaming\Packstring\config.yaml: yaml: line 12: mapping values are not allowed in this context`}, now: t0.Add(2 * time.Second), want: true},
		{name: "proxy error level", entry: logstore.Entry{Source: logstore.Proxy, Level: logstore.Error, Time: t0.Add(time.Second), Text: "[ERROR] failed to reload config: invalid model"}, now: t0.Add(2 * time.Second), want: true},
		{name: "lowercase level prefix", entry: logstore.Entry{Source: logstore.Proxy, Level: logstore.Warn, Time: t0.Add(time.Second), Text: "[warn] failed to reload config: x"}, now: t0.Add(2 * time.Second), want: true},
		{name: "model named config failing to start", entry: logstore.Entry{Source: logstore.Proxy, Level: logstore.Warn, Time: t0.Add(time.Second), Text: "[WARN] group: starting yaml-config-7b failed: upstream command exited prematurely"}, now: t0.Add(2 * time.Second), want: false},
		{name: "model error is unrelated", entry: logstore.Entry{Source: logstore.Upstream, Level: logstore.Error, Time: t0.Add(time.Second), Text: "failed to reload config"}, now: t0.Add(2 * time.Second), want: false},
		{name: "info is not rejection", entry: logstore.Entry{Source: logstore.Proxy, Level: logstore.Info, Time: t0.Add(time.Second), Text: "[INFO] configuration reloaded"}, now: t0.Add(2 * time.Second), want: false},
		{name: "before the save", entry: logstore.Entry{Source: logstore.Proxy, Level: logstore.Warn, Time: t0.Add(-time.Second), Text: "[WARN] failed to reload config: x"}, now: t0.Add(2 * time.Second), want: false},
		{name: "outside window", entry: logstore.Entry{Source: logstore.Proxy, Level: logstore.Warn, Time: t0.Add(time.Second), Text: "[WARN] failed to reload config: x"}, now: t0.Add(11 * time.Second), want: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := detectConfigRejection([]logstore.Entry{tc.entry}, t0, tc.now)
			if ok && strings.HasPrefix(strings.ToUpper(got), "[") {
				t.Fatalf("level prefix not trimmed: %q", got)
			}
			if ok != tc.want {
				t.Fatalf("detected = %v, want %v (%q)", ok, tc.want, got)
			}
			if tc.want && got == "" {
				t.Fatal("detected rejection without error text")
			}
		})
	}
}

func TestConfigAccepted(t *testing.T) {
	t0 := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	ok := logstore.Entry{Source: logstore.Proxy, Level: logstore.Info, Time: t0.Add(2 * time.Second), Text: "[INFO] configuration reloaded"}
	if !configAccepted([]logstore.Entry{ok}, t0) {
		t.Fatal("reload after the save not seen")
	}
	old := ok
	old.Time = t0.Add(-time.Second)
	if configAccepted([]logstore.Entry{old}, t0) {
		t.Fatal("a reload from before the save counted")
	}
	starting := ok
	starting.Text = "[INFO] reloading configuration"
	if configAccepted([]logstore.Entry{starting}, t0) {
		t.Fatal("the start of a reload counted as success")
	}
}
