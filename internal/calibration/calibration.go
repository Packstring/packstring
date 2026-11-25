// Package calibration stores measured VRAM samples and derives conservative
// backend corrections for future estimates.
package calibration

import (
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/packstring/packstring/internal/gpu"
)

const MaxRecords = 200

// Record is one unambiguous llama-server load measurement.
type Record struct {
	Model            string         `json:"model"`
	Build            string         `json:"build"`
	Version          string         `json:"version,omitempty"`
	Backend          string         `json:"backend"`
	Devices          []string       `json:"devices"`
	DeviceIdentities []gpu.Identity `json:"deviceIdentities,omitempty"`
	Split            []int          `json:"split,omitempty"`
	Ctx              int            `json:"ctx"`
	KVK              string         `json:"kvK"`
	KVV              string         `json:"kvV"`
	FlashAttn        bool           `json:"flashAttn"`
	CPUMoE           int            `json:"cpuMoe,omitempty"`
	EstimatedMiB     []int          `json:"estimatedMiB"`
	MeasuredMiB      []int          `json:"measuredMiB"`
	At               time.Time      `json:"at"`
}

// Key identifies the command-line settings that affect an estimate.
type Key struct {
	Model            string
	Build            string
	Backend          string
	Devices          []string
	DeviceIdentities []gpu.Identity
	Split            []int
	Ctx              int
	KVK              string
	KVV              string
	FlashAttn        bool
	CPUMoE           int
}

func (r Record) Key() Key {
	return Key{Model: r.Model, Build: r.Build, Backend: r.Backend, Devices: r.Devices, DeviceIdentities: r.DeviceIdentities,
		Split: r.Split, Ctx: r.Ctx, KVK: r.KVK, KVV: r.KVV, FlashAttn: r.FlashAttn, CPUMoE: r.CPUMoE}
}

// Match returns the newest record for an exact command configuration.
func Match(records []Record, key Key) (Record, bool) {
	var out Record
	found := false
	for _, r := range records {
		if r.Model != key.Model || r.Build != key.Build || !strings.EqualFold(r.Backend, key.Backend) ||
			!slices.Equal(r.Devices, key.Devices) || !sameIdentities(r.DeviceIdentities, key.DeviceIdentities) || !slices.Equal(r.Split, key.Split) || r.Ctx != key.Ctx ||
			r.KVK != key.KVK || r.KVV != key.KVV || r.FlashAttn != key.FlashAttn || r.CPUMoE != key.CPUMoE {
			continue
		}
		if !found || r.At.After(out.At) {
			out, found = r, true
		}
	}
	return out, found
}

func sameIdentities(a, b []gpu.Identity) bool {
	if len(a) == 0 || len(b) == 0 {
		// Legacy records remain readable, but are only reusable when the caller
		// has no stable identity to compare.
		return len(a) == 0 && len(b) == 0
	}
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !gpu.SameIdentity(a[i], b[i]) {
			return false
		}
	}
	return true
}

// Prune returns records in time order, keeping the most recent samples.
func Prune(records []Record) []Record {
	out := append([]Record(nil), records...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].At.Before(out[j].At) })
	if len(out) > MaxRecords {
		out = out[len(out)-MaxRecords:]
	}
	return append([]Record(nil), out...)
}

// Load reads a calibration file. A missing file means there are no samples;
// malformed JSON is returned so the caller can report it and start fresh.
func Load(path string) ([]Record, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return []Record{}, nil
	}
	if err != nil {
		return nil, err
	}
	var records []Record
	if err := json.Unmarshal(b, &records); err != nil {
		return nil, err
	}
	return Prune(records), nil
}

// Store is an atomically-written calibration file.
type Store struct {
	path    string
	mu      sync.Mutex
	records []Record
}

func Open(path string) (*Store, error) {
	records, err := Load(path)
	if err != nil {
		return nil, err
	}
	return &Store{path: path, records: records}, nil
}

func (s *Store) Records() []Record {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Record(nil), s.records...)
}

// Record adds one sample and replaces the file without exposing a partial JSON.
func (s *Store) Record(r Record) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.At.IsZero() {
		r.At = time.Now().UTC()
	}
	records := Prune(append(s.records, r))
	b, err := json.MarshalIndent(records, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, s.path); err != nil {
		return err
	}
	s.records = records
	return nil
}

// Correction is the backend-wide factor learned from recent loads.
type Correction struct {
	Backend string
	Factor  float64
	Count   int
}

// CorrectionFor calculates a robust correction. A load contributes one ratio
// using its total VRAM, so a split load cannot outweigh a single-GPU load.
func CorrectionFor(records []Record, backend string) Correction {
	var ratios []float64
	for _, r := range records {
		if !strings.EqualFold(strings.TrimSpace(r.Backend), strings.TrimSpace(backend)) {
			continue
		}
		var estimated, measured int
		for i := range r.EstimatedMiB {
			if i < len(r.MeasuredMiB) && r.EstimatedMiB[i] > 0 && r.MeasuredMiB[i] >= 0 {
				estimated += r.EstimatedMiB[i]
				measured += r.MeasuredMiB[i]
			}
		}
		if estimated > 0 && measured > 0 {
			ratios = append(ratios, float64(measured)/float64(estimated))
		}
	}
	out := Correction{Backend: backend, Factor: 1, Count: len(ratios)}
	if len(ratios) < 3 {
		return out
	}
	med := median(ratios)
	deviations := make([]float64, len(ratios))
	for i, ratio := range ratios {
		deviations[i] = math.Abs(ratio - med)
	}
	// Median absolute deviation rejects a bad sample without letting it move
	// the correction. The floor keeps a tight cluster from rejecting normal
	// measurement noise.
	limit := max(3*median(deviations), 0.05*max(1, med))
	kept := ratios[:0]
	for _, ratio := range ratios {
		if math.Abs(ratio-med) <= limit {
			kept = append(kept, ratio)
		}
	}
	if len(kept) >= 3 {
		out.Count = len(kept)
		med = median(kept)
	}
	out.Factor = min(1.5, max(0.8, med))
	return out
}

func median(values []float64) float64 {
	v := append([]float64(nil), values...)
	sort.Float64s(v)
	if len(v)%2 == 1 {
		return v[len(v)/2]
	}
	return (v[len(v)/2-1] + v[len(v)/2]) / 2
}

func ApplyMiB(mib int, c Correction) int {
	if mib <= 0 || c.Count < 3 {
		return mib
	}
	return int(math.Round(float64(mib) * c.Factor))
}

// Note is the short UI explanation of an applied correction.
func Note(c Correction) string {
	if c.Count < 3 {
		return ""
	}
	pct := int(math.Round((c.Factor - 1) * 100))
	if pct == 0 {
		return "" // "0%" would only confuse
	}
	return formatPercent(pct) + " from " + itoa(c.Count) + " measured " + c.Backend + " loads"
}

func formatPercent(pct int) string {
	if pct > 0 {
		return "+" + itoa(pct) + "%"
	}
	return itoa(pct) + "%"
}

func itoa(n int) string {
	return strconv.Itoa(n)
}
