package service

import (
	"testing"

	"github.com/packstring/packstring/internal/langateway"
)

func TestValidateGatewayConfig(t *testing.T) {
	if err := validateGatewayConfig(GatewayConfig{}); err != nil {
		t.Fatal(err)
	}
	valid := GatewayConfig{Enabled: true, Listen: "192.168.1.20:8081", KeyHashes: []langateway.KeyHash{{Hash: "hash", Salt: "salt"}}}
	if err := validateGatewayConfig(valid); err != nil {
		t.Fatal(err)
	}
	for _, cfg := range []GatewayConfig{
		{Enabled: true, Listen: "192.168.1.20:8081"},
		{Enabled: true, Listen: "not-an-address", KeyHashes: valid.KeyHashes},
		{Enabled: true, Listen: "192.168.1.20:0", KeyHashes: valid.KeyHashes},
	} {
		if err := validateGatewayConfig(cfg); err == nil {
			t.Errorf("accepted invalid gateway config: %+v", cfg)
		}
	}
}
