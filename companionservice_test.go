package main

import (
	"strings"
	"testing"

	"github.com/packstring/packstring/internal/companion"
)

func TestEmitCompanionConfigAddsOnlyMissingGeneratedEntries(t *testing.T) {
	src := "models:\n  chat:\n    cmd: llama-server\nrouting:\n  router:\n    use: capacity\n"
	got, notes, warnings, err := emitCompanionConfig(src, []companion.Placement{{ModelID: "chat", LocalTarget: "chat", PeerTargets: []string{"desk/chat"}}}, nil)
	if err != nil || len(notes) == 0 || len(warnings) != 0 {
		t.Fatalf("emit err=%v notes=%v warnings=%v", err, notes, warnings)
	}
	if !strings.Contains(got, "selectors:") || !strings.Contains(got, "desk/chat") || !strings.Contains(got, "cmd: llama-server") {
		t.Fatalf("config = %s", got)
	}
	// A second preview keeps the hand/generated selector and reports the
	// collision instead of writing a duplicate YAML key.
	_, _, warnings, err = emitCompanionConfig(got, []companion.Placement{{ModelID: "chat", LocalTarget: "chat"}}, nil)
	if err != nil || len(warnings) == 0 || !strings.Contains(warnings[0], "no selectors") {
		t.Fatalf("collision err=%v warnings=%v", err, warnings)
	}
}

func TestEmitCompanionConfigLeavesProfilesOutWithoutPinMapping(t *testing.T) {
	profiles := []companion.WorkloadProfile{{Name: "coding", Description: "code", ModelIDs: []string{"chat", "embed"}}}
	got, _, warnings, err := emitCompanionConfig("models: {}\n", nil, profiles)
	if err != nil || len(warnings) != 2 || strings.Contains(got, "groups:") || !strings.Contains(warnings[0], "profiles were not emitted") {
		t.Fatalf("profile config=%s warnings=%v err=%v", got, warnings, err)
	}
	if strings.Contains(got, "packstring-coding") {
		t.Fatalf("invented profile mapping in %s", got)
	}
}
