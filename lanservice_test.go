package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestServiceGatewayConfigContainsNoPlaintextKey(t *testing.T) {
	settings := &settingsStore{s: Settings{
		LANShare:   true,
		LANAddress: "192.168.1.20",
		LANPort:    8081,
		LANKeys:    []LANKeyInfo{{ID: "key-1", Label: "laptop", Last4: "cret"}},
	}}
	lan := &LANService{settings: settings, keys: map[string]string{"key-1": "ps-secret"}}
	cfg, err := lan.gatewayConfigLocked(settings.s)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.KeyHashes) != 1 || cfg.KeyHashes[0].Hash == "" || cfg.KeyHashes[0].Salt == "" {
		t.Fatalf("missing verifier: %+v", cfg.KeyHashes)
	}
	b, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "ps-secret") {
		t.Fatal("plaintext key crossed into service settings")
	}
}

func TestServiceOwnershipDisablesLocalGateway(t *testing.T) {
	if shouldStartLocalGateway(true) {
		t.Fatal("GUI would start a gateway while the service owns it")
	}
	if !shouldStartLocalGateway(false) {
		t.Fatal("GUI would not reclaim the gateway after service uninstall")
	}
}

// #128: revoking the last key turns LAN sharing off and succeeds, instead of
// deleting the key and then failing with "needs at least one API key".
func TestRevokeLastKeyTurnsSharingOff(t *testing.T) {
	dir := t.TempDir()
	// lanKeysFile and settings live under os.UserConfigDir: APPDATA on
	// Windows, XDG_CONFIG_HOME or HOME elsewhere.
	t.Setenv("APPDATA", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("HOME", dir)
	settings := &settingsStore{path: filepath.Join(dir, "settings.json"), s: Settings{
		LANShare:   true,
		LANAddress: "127.0.0.1",
		LANPort:    8081,
		LANKeys:    []LANKeyInfo{{ID: "a", Label: "test-a"}, {ID: "b", Label: "test-b"}},
	}}
	lan := &LANService{settings: settings, keys: map[string]string{"a": "ps-a", "b": "ps-b"}}

	// Revoking one of two keys leaves the other. Sharing is off for this
	// step so the revoke doesn't bind a real listener.
	if _, err := settings.update(func(s *Settings) { s.LANShare = false }); err != nil {
		t.Fatal(err)
	}
	if err := lan.RevokeKey("a"); err != nil {
		t.Fatalf("revoke a: %v", err)
	}
	if got := settings.get().LANKeys; len(got) != 1 || got[0].ID != "b" {
		t.Fatalf("keys after first revoke = %+v", got)
	}

	// Last key with sharing on: no error, key gone, sharing off.
	if _, err := settings.update(func(s *Settings) { s.LANShare = true }); err != nil {
		t.Fatal(err)
	}
	if err := lan.RevokeKey("b"); err != nil {
		t.Fatalf("revoking the last key failed: %v", err)
	}
	got := settings.get()
	if len(got.LANKeys) != 0 || len(lan.keys) != 0 {
		t.Fatalf("key not removed: settings %+v, keys %d", got.LANKeys, len(lan.keys))
	}
	if got.LANShare {
		t.Fatal("LAN sharing still on with no keys")
	}
}

func TestLANKeyFilename(t *testing.T) {
	tests := []struct {
		label string
		want  string
	}{
		{label: "laptop", want: "packstring-key-laptop.txt"},
		{label: "office/laptop", want: "packstring-key-office_laptop.txt"},
		{label: "  ", want: "packstring-key.txt"},
		{label: "<>:/\\|?*", want: "packstring-key.txt"},
		{label: strings.Repeat("a", 100), want: "packstring-key-" + strings.Repeat("a", 64) + ".txt"},
	}
	for _, tt := range tests {
		t.Run(tt.label, func(t *testing.T) {
			if got := lanKeyFilename(tt.label); got != tt.want {
				t.Fatalf("lanKeyFilename(%q) = %q, want %q", tt.label, got, tt.want)
			}
		})
	}
}

func TestWriteLANKeyFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "key.txt")
	key := "ps-test-key"
	if err := writeLANKeyFile(path, key); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != key+"\n" {
		t.Fatalf("saved key = %q, want %q", got, key+"\n")
	}
}
