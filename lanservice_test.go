package main

import (
	"encoding/json"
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
