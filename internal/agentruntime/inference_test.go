package agentruntime

import (
	"errors"
	"net/netip"
	"strings"
	"testing"
)

func TestInferenceStatus(t *testing.T) {
	addrs := func() ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("192.168.50.40")}, nil
	}
	if url, note := InferenceStatus("", addrs); url != "" || !strings.Contains(note, "inferenceURL") {
		t.Fatalf("unset = %q, %q", url, note)
	}
	if url, note := InferenceStatus("http://192.168.50.40:8080", addrs); url != "http://192.168.50.40:8080/v1" || note != "" {
		t.Fatalf("valid = %q, %q", url, note)
	}
	if url, note := InferenceStatus("http://203.0.113.7:8080/v1", addrs); url != "" || !strings.Contains(note, "refused") {
		t.Fatalf("public = %q, %q", url, note)
	}
	if url, note := InferenceStatus("http://127.0.0.1:8080/v1", addrs); url != "" || !strings.Contains(note, "refused") {
		t.Fatalf("loopback = %q, %q", url, note)
	}
	if url, note := InferenceStatus("http://192.168.50.99:8080/v1", addrs); url != "" || !strings.Contains(note, "isn't an address of this host") {
		t.Fatalf("foreign = %q, %q", url, note)
	}
	failing := func() ([]netip.Addr, error) { return nil, errors.New("boom") }
	if url, note := InferenceStatus("http://192.168.50.40:8080/v1", failing); url != "" || !strings.Contains(note, "boom") {
		t.Fatalf("addr error = %q, %q", url, note)
	}
}
