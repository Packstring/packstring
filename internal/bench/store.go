package bench

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/packstring/packstring/internal/tune"
)

const MaxRecords = 500

// Record is one completed prompt/generation benchmark for one build.
type Record struct {
	ModelPath        string           `json:"modelPath"`
	ModelSize        int64            `json:"modelSize"`
	GPU              int              `json:"gpu"`
	GPUName          string           `json:"gpuName"`
	BuildPath        string           `json:"buildPath"`
	BuildTag         string           `json:"buildTag"`
	BuildFlavor      string           `json:"buildFlavor"`
	BuildCommit      string           `json:"buildCommit"`
	BuildNumber      int              `json:"buildNumber"`
	Device           string           `json:"device"`
	Devices          string           `json:"devices,omitempty"`
	SplitRatio       string           `json:"splitRatio,omitempty"`
	Preset           string           `json:"preset"`
	Settings         Settings         `json:"settings"`
	PromptTokS       float64          `json:"ppTokS"`
	PromptStddev     float64          `json:"ppStddev"`
	GenerationTokS   float64          `json:"tgTokS"`
	GenerationStddev float64          `json:"tgStddev"`
	PossiblySpilled  bool             `json:"possiblySpilled,omitempty"`
	QualityPass      bool             `json:"qualityPass,omitempty"`
	QualityError     string           `json:"qualityError,omitempty"`
	Fingerprint      tune.Fingerprint `json:"fingerprint,omitempty"`
	Stale            bool             `json:"stale,omitempty"`
	FingerprintState string           `json:"fingerprintState,omitempty"`
	CurrentBuildTag  string           `json:"currentBuildTag,omitempty"`
	PowerLimitW      float64          `json:"powerLimitW,omitempty"`
	PowerPercent     float64          `json:"powerPercent,omitempty"`
	EnergyMiliJ      uint64           `json:"energyMillijoules,omitempty"`
	TokPerWatt       float64          `json:"tokPerWatt,omitempty"`
	PowerStock       bool             `json:"powerStock,omitempty"`
	Date             time.Time        `json:"date"`
}

func prune(records []Record) []Record {
	out := append([]Record(nil), records...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Date.Before(out[j].Date) })
	if len(out) > MaxRecords {
		out = out[len(out)-MaxRecords:]
	}
	return append([]Record(nil), out...)
}

// Store is an atomically-written benchmark file.
type Store struct {
	path    string
	mu      sync.Mutex
	records []Record
}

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
	return prune(records), nil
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

// Record adds a sample without exposing a partially-written JSON file.
func (s *Store) Record(r Record) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.Date.IsZero() {
		r.Date = time.Now().UTC()
	}
	records := prune(append(s.records, r))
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
	defer os.Remove(tmp) // left over only if the rename fails
	if err := os.Rename(tmp, s.path); err != nil {
		return err
	}
	s.records = records
	return nil
}
