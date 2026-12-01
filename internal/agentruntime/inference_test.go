package agentruntime

import (
	"errors"
	"net/netip"
	"strings"
	"testing"
)

func TestInferenceStatus(t *testing.T) {
	holds := func(ip netip.Addr) error {
		if ip == netip.MustParseAddr("192.168.50.40") {
			return nil
		}
		return errors.New("bind: cannot assign requested address")
	}
	if url, note := InferenceStatus("", holds); url != "" || !strings.Contains(note, "inferenceURL") {
		t.Fatalf("unset = %q, %q", url, note)
	}
	if url, note := InferenceStatus("http://192.168.50.40:8080", holds); url != "http://192.168.50.40:8080/v1" || note != "" {
		t.Fatalf("valid = %q, %q", url, note)
	}
	if url, note := InferenceStatus("http://203.0.113.7:8080/v1", holds); url != "" || !strings.Contains(note, "refused") {
		t.Fatalf("public = %q, %q", url, note)
	}
	if url, note := InferenceStatus("http://127.0.0.1:8080/v1", holds); url != "" || !strings.Contains(note, "refused") {
		t.Fatalf("loopback = %q, %q", url, note)
	}
	if url, note := InferenceStatus("http://192.168.50.99:8080/v1", holds); url != "" || !strings.Contains(note, "isn't an address of this host") || !strings.Contains(note, "cannot assign") {
		t.Fatalf("foreign = %q, %q", url, note)
	}
}

func TestInferenceStatusSkipsHostCheckWhenNoCheckerIsProvided(t *testing.T) {
	url, note := InferenceStatus("http://192.168.50.40:8080", nil)
	if url != "http://192.168.50.40:8080/v1" || note != "" {
		t.Fatalf("without host checker = %q, %q", url, note)
	}
}

func TestHostHolds(t *testing.T) {
	// Loopback is always held; TEST-NET-3 never is.
	if err := hostHolds(netip.MustParseAddr("127.0.0.1")); err != nil {
		t.Fatalf("127.0.0.1: %v", err)
	}
	if err := hostHolds(netip.MustParseAddr("::ffff:127.0.0.1")); err != nil {
		t.Fatalf("mapped loopback: %v", err)
	}
	if err := hostHolds(netip.MustParseAddr("203.0.113.254")); err == nil {
		t.Fatal("203.0.113.254 reported as held")
	}
}
