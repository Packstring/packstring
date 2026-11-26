package calibration

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/packstring/packstring/internal/gpu"
)

func sample(at time.Time, estimated, measured int, backend string) Record {
	return Record{Model: "m.gguf", Build: "llama-server.exe", Backend: backend,
		Devices: []string{"CUDA0"}, Ctx: 8192, KVK: "f16", KVV: "f16", FlashAttn: true,
		EstimatedMiB: []int{estimated}, MeasuredMiB: []int{measured}, At: at}
}

func TestStoreRecordPrunesAndLoads(t *testing.T) {
	path := filepath.Join(t.TempDir(), "calibration.json")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Unix(100, 0)
	for i := range MaxRecords + 2 {
		if err := s.Record(sample(start.Add(time.Duration(i)*time.Second), 100, 100+i, "CUDA")); err != nil {
			t.Fatal(err)
		}
	}
	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != MaxRecords || !got[0].At.Equal(start.Add(2*time.Second)) || got[len(got)-1].MeasuredMiB[0] != 301 {
		t.Fatalf("records = %d, first = %v, last = %v", len(got), got[0].At, got[len(got)-1].MeasuredMiB)
	}

	missing, err := Load(filepath.Join(t.TempDir(), "missing.json"))
	if err != nil || len(missing) != 0 {
		t.Fatalf("missing = %v, err = %v", missing, err)
	}
}

func TestLoadCorrupt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "calibration.json")
	if err := os.WriteFile(path, []byte("not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("Load accepted corrupt JSON")
	}
}

func TestCorrectionFor(t *testing.T) {
	base := time.Unix(200, 0)
	tests := []struct {
		name  string
		recs  []Record
		want  float64
		count int
		note  string
	}{
		{"needs three", []Record{
			sample(base, 100, 106, "CUDA"), sample(base.Add(time.Second), 200, 212, "CUDA"), sample(base.Add(2*time.Second), 300, 318, "CUDA")}, 1.06, 3, "+6% from 3 measured CUDA loads"},
		{"ignores outlier", []Record{
			sample(base, 100, 106, "CUDA"), sample(base.Add(time.Second), 100, 107, "CUDA"), sample(base.Add(2*time.Second), 100, 105, "CUDA"), sample(base.Add(3*time.Second), 100, 500, "CUDA")}, 1.06, 3, "+6% from 3 measured CUDA loads"},
		{"not enough", []Record{sample(base, 100, 120, "CUDA"), sample(base.Add(time.Second), 100, 120, "CUDA")}, 1, 2, ""},
		{"clamps", []Record{sample(base, 100, 200, "Vulkan"), sample(base.Add(time.Second), 100, 180, "Vulkan"), sample(base.Add(2*time.Second), 100, 190, "Vulkan")}, 1.5, 3, "+50% from 3 measured Vulkan loads"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := CorrectionFor(tt.recs, tt.recs[0].Backend)
			if got.Factor != tt.want || got.Count != tt.count || Note(got) != tt.note {
				t.Fatalf("correction = %+v, note = %q", got, Note(got))
			}
		})
	}
}

func TestMatchUsesNewestExactRecord(t *testing.T) {
	old := sample(time.Unix(1, 0), 100, 110, "CUDA")
	newer := sample(time.Unix(2, 0), 100, 120, "CUDA")
	got, ok := Match([]Record{newer, old}, old.Key())
	if !ok || got.At != newer.At {
		t.Fatalf("match = %+v, %v", got, ok)
	}
	key := old.Key()
	key.Ctx++
	if _, ok := Match([]Record{old}, key); ok {
		t.Fatal("matched different context")
	}
}

func TestMatchRequiresStableIdentityWhenKeyHasOne(t *testing.T) {
	record := sample(time.Unix(1, 0), 100, 110, "Vulkan")
	record.DeviceIdentities = []gpu.Identity{{Name: "NVIDIA GeForce RTX 4070 Ti SUPER", UUID: "GPU-old"}}
	key := record.Key()
	key.DeviceIdentities = append([]gpu.Identity(nil), key.DeviceIdentities...)
	key.DeviceIdentities[0].UUID = "GPU-new"
	if _, ok := Match([]Record{record}, key); ok {
		t.Fatal("matched calibration for a different physical GPU")
	}
	legacy := sample(time.Unix(2, 0), 100, 110, "Vulkan")
	if _, ok := Match([]Record{legacy}, key); ok {
		t.Fatal("matched a legacy index/name record when stable identity was available")
	}
}

func TestApplyMiB(t *testing.T) {
	tests := []struct {
		name string
		mib  int
		c    Correction
		want int
	}{
		{"learned", 1000, Correction{Factor: 1.06, Count: 3}, 1060},
		{"not enough samples", 1000, Correction{Factor: 1.5, Count: 2}, 1000},
		{"zero", 0, Correction{Factor: 1.5, Count: 3}, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ApplyMiB(tt.mib, tt.c); got != tt.want {
				t.Fatalf("ApplyMiB = %d, want %d", got, tt.want)
			}
		})
	}
}
