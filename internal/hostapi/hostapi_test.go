package hostapi

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
	"time"
)

func TestSnapshotsRoundTripAndGoldenShape(t *testing.T) {
	at := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	meta := SnapshotMeta{HostID: "0123456789abcdef0123456789abcdef", AgentVersion: "dev", ObservedAt: at, SnapshotGeneration: 7}
	values := []struct {
		name  string
		value any
		keys  []string
	}{
		{"info", Info{SnapshotMeta: meta, DisplayName: "Desk-PC", OS: "windows", APIMin: 1, APIMax: 1, Capabilities: []string{"gpuTelemetry"}}, []string{"hostId", "agentVersion", "observedAt", "snapshotGeneration", "displayName", "os", "apiMin", "apiMax", "capabilities"}},
		{"health", Health{SnapshotMeta: meta, Agent: StateHealthy, LlamaSwap: StateStopped, Gateway: StateUnknown}, []string{"hostId", "agentVersion", "observedAt", "snapshotGeneration", "agent", "llamaSwap", "gateway"}},
		{"gpus", GPUs{SnapshotMeta: meta, GPUs: []GPU{{ID: "name:card", Name: "Card", Sample: GPUSample{ObservedAt: at}}}}, []string{"hostId", "agentVersion", "observedAt", "snapshotGeneration", "gpus"}},
		{"lanes", Lanes{SnapshotMeta: meta, Lanes: []Lane{{GPU: GPURef{ID: "name:card", Name: "Card"}}}}, []string{"hostId", "agentVersion", "observedAt", "snapshotGeneration", "lanes", "split", "unpinned"}},
		{"models", Models{SnapshotMeta: meta, Models: []Model{{ID: "model", Status: ModelStopped}}}, []string{"hostId", "agentVersion", "observedAt", "snapshotGeneration", "models"}},
		{"logs", Logs{SnapshotMeta: meta, Entries: []LogEntry{{Time: at, Level: "info", Text: "ok"}}}, []string{"hostId", "agentVersion", "observedAt", "snapshotGeneration", "entries", "truncated"}},
	}
	for _, tc := range values {
		t.Run(tc.name, func(t *testing.T) {
			b, err := json.Marshal(tc.value)
			if err != nil {
				t.Fatal(err)
			}
			got := map[string]json.RawMessage{}
			if err := json.Unmarshal(b, &got); err != nil {
				t.Fatal(err)
			}
			for _, key := range tc.keys {
				if _, ok := got[key]; !ok {
					t.Errorf("golden shape is missing %q in %s", key, b)
				}
			}
			decoded := reflect.New(reflect.TypeOf(tc.value)).Interface()
			if err := json.Unmarshal(b, decoded); err != nil {
				t.Fatal(err)
			}
			if reflect.ValueOf(decoded).Elem().Interface() == nil {
				t.Fatal("round-trip decoded nil")
			}
		})
	}
}

func TestNegotiateIgnoresUnknownCapabilities(t *testing.T) {
	n := Negotiate(Info{APIMin: 1, APIMax: 2, Capabilities: []string{"gpus", "futureThing"}}, 1, 1, []string{"gpus"})
	if !n.Compatible || n.ClientAPI != 1 {
		t.Fatalf("negotiation = %+v", n)
	}
	if !reflect.DeepEqual(n.UsableCapabilities, []string{"gpus"}) || !reflect.DeepEqual(n.UnknownCapabilities, []string{"futureThing"}) {
		t.Fatalf("capabilities = %+v", n)
	}
}

func TestNegotiateRejectsIncompatibleRange(t *testing.T) {
	n := Negotiate(Info{APIMin: 3, APIMax: 4}, 1, 2, nil)
	if n.Compatible || n.Reason == "" {
		t.Fatalf("negotiation = %+v", n)
	}
}

func TestSnapshotFreshness(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 10, 0, time.UTC)
	cases := []struct {
		name string
		meta SnapshotMeta
		want Freshness
	}{
		{"fresh", SnapshotMeta{ObservedAt: now.Add(-5 * time.Second), SnapshotGeneration: 1}, Fresh},
		{"stale", SnapshotMeta{ObservedAt: now.Add(-16 * time.Second), SnapshotGeneration: 1}, Stale},
		{"missing", SnapshotMeta{}, Unknown},
		{"missing generation", SnapshotMeta{ObservedAt: now}, Unknown},
		{"future", SnapshotMeta{ObservedAt: now.Add(time.Second)}, Unknown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := SnapshotFreshness(tc.meta, now, DefaultStalenessThreshold); got != tc.want {
				t.Fatalf("freshness = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestLoadOrCreateHostIDPersists(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "host-id")
	first, err := loadOrCreateHostID(path, bytes.NewReader(bytes.Repeat([]byte{0x42}, 16)))
	if err != nil {
		t.Fatal(err)
	}
	second, err := LoadOrCreateHostID(path)
	if err != nil {
		t.Fatal(err)
	}
	if first != second || len(first) != 32 {
		t.Fatalf("host IDs = %q, %q", first, second)
	}
	// Windows reports only read-only vs writable, so the mode is checked elsewhere.
	if mode := mustStat(t, path).Mode().Perm(); runtime.GOOS != "windows" && mode != 0o600 {
		t.Fatalf("host ID permissions = %o", mode)
	}
}

func TestLoadOrCreateHostIDRejectsMalformedExistingID(t *testing.T) {
	path := filepath.Join(t.TempDir(), "host-id")
	if err := os.WriteFile(path, []byte("hostname\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOrCreateHostID(path); err != ErrInvalidHostID {
		t.Fatalf("error = %v, want ErrInvalidHostID", err)
	}
}

func mustStat(t *testing.T, path string) os.FileInfo {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info
}
