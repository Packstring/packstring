// Package power contains the safe, vendor-neutral part of power profiles.
// Hardware calls live behind Backend implementations in platform files.
package power

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/packstring/packstring/internal/gpu"
)

type ProfileName string

const (
	ProfileMax       ProfileName = "max"
	ProfileEfficient ProfileName = "efficient"
	ProfileCustom    ProfileName = "custom"
)

type Profiles struct {
	EfficientW float64     `json:"efficientW,omitempty"`
	CustomW    float64     `json:"customW,omitempty"`
	Selected   ProfileName `json:"selected,omitempty"`
}

// Device is a power-capable physical adapter. Identity is always used for
// lookups; the index is deliberately absent from this package's API.
type Device struct {
	Identity        gpu.Identity `json:"identity"`
	Vendor          string       `json:"vendor"`
	CurrentW        float64      `json:"currentW"`
	DefaultW        float64      `json:"defaultW"`
	MinW            float64      `json:"minW"`
	MaxW            float64      `json:"maxW"`
	EnergyAvailable bool         `json:"energyAvailable"`
	ClocksAvailable bool         `json:"clocksAvailable"`
	Note            string       `json:"note,omitempty"`
}

type Snapshot struct {
	Devices            []Device `json:"devices"`
	ApplyAutomatically bool     `json:"applyAutomatically"`
	// Applied lists the GPUs Packstring has capped, with their stock limit.
	Applied []AppliedLimit `json:"applied,omitempty"`
}

type SetRequest struct {
	Identity gpu.Identity `json:"identity"`
	Watts    float64      `json:"watts"`
	Profile  ProfileName  `json:"profile,omitempty"`
	// ClockMin/ClockMax are only honoured when Advanced is true.
	ClockMin int  `json:"clockMin,omitempty"`
	ClockMax int  `json:"clockMax,omitempty"`
	Advanced bool `json:"advanced,omitempty"`
}

type Backend interface {
	Devices() ([]Device, error)
	SetLimit(gpu.Identity, float64) (Device, error)
	RestoreDefault(gpu.Identity) (Device, error)
	Energy(gpu.Identity) (uint64, error) // millijoules
	SetLockedClocks(gpu.Identity, int, int) error
	ResetLockedClocks(gpu.Identity) error
}

// recordedRestorer is used by backends whose driver has no separate default
// query (notably AMD Linux sysfs). The manager's record is the stock value.
type recordedRestorer interface {
	RestoreLimit(gpu.Identity, float64) (Device, error)
}

// ClampWatts is kept pure because driver limits can change between reads.
func ClampWatts(watts, minW, maxW float64) float64 {
	if math.IsNaN(watts) || math.IsInf(watts, 0) {
		return minW
	}
	if minW > maxW {
		minW, maxW = maxW, minW
	}
	return math.Min(maxW, math.Max(minW, watts))
}

func PercentWatts(defaultW, minW, maxW float64, percent int) float64 {
	if percent < 0 {
		percent = 0
	}
	return ClampWatts(defaultW*float64(percent)/100, minW, maxW)
}

// SweepSteps returns stock first, then the requested reductions. Duplicate
// values after clamping are removed so a narrow driver range is not rerun.
func SweepSteps(defaultW, minW, maxW float64) []float64 {
	seen := map[int64]bool{}
	var out []float64
	for _, pct := range []int{100, 90, 80, 70, 60} {
		w := PercentWatts(defaultW, minW, maxW, pct)
		key := int64(math.Round(w * 1000))
		if !seen[key] {
			seen[key] = true
			out = append(out, w)
		}
	}
	return out
}

type SweepResult struct {
	Watts       float64 `json:"watts"`
	Percent     float64 `json:"percent"`
	Generation  float64 `json:"generationTokS"`
	TokPerWatt  float64 `json:"tokPerWatt"`
	EnergyMiliJ int64   `json:"energyMillijoules,omitempty"`
	Stock       bool    `json:"stock"`
}

// PickSuggestedCap prefers efficiency, but never accepts a speed loss over
// five percent from stock. A missing or invalid stock result has no winner.
func PickSuggestedCap(results []SweepResult) (SweepResult, bool) {
	if len(results) == 0 {
		return SweepResult{}, false
	}
	stock := results[0]
	for _, result := range results {
		if result.Stock {
			stock = result
			break
		}
	}
	if stock.Generation <= 0 {
		return SweepResult{}, false
	}
	var best SweepResult
	found := false
	for _, r := range results {
		if r.Generation <= 0 || r.TokPerWatt <= 0 || r.Generation < stock.Generation*0.95 {
			continue
		}
		if !found || r.TokPerWatt > best.TokPerWatt || (r.TokPerWatt == best.TokPerWatt && r.Generation > best.Generation) {
			best, found = r, true
		}
	}
	return best, found
}

// ChooseProfile supplies the intentionally conservative defaults used by
// model/lane callers. Unknown workloads stay at stock.
func ChooseProfile(modelID string) ProfileName {
	switch strings.ToLower(strings.TrimSpace(modelID)) {
	case "agent", "embedding", "embed", "batch":
		return ProfileMax
	case "chat", "completion":
		return ProfileEfficient
	default:
		return ProfileMax
	}
}

type AppliedLimit struct {
	Identity gpu.Identity `json:"identity"`
	StockW   float64      `json:"stockW"`
	AppliedW float64      `json:"appliedW"`
}

// AppliedStore is a small atomic JSON record used for crash recovery.
type AppliedStore struct {
	path string
	mu   sync.Mutex
	rows []AppliedLimit
}

func OpenAppliedStore(path string) (*AppliedStore, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("power record path is empty")
	}
	s := &AppliedStore{path: path}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if len(b) > 0 && json.Unmarshal(b, &s.rows) != nil {
		return nil, errors.New("power record is invalid")
	}
	return s, nil
}

func (s *AppliedStore) Records() []AppliedLimit {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]AppliedLimit(nil), s.rows...)
}

func (s *AppliedStore) put(row AppliedLimit) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.rows {
		if gpu.SameIdentity(s.rows[i].Identity, row.Identity) {
			s.rows[i] = row
			return s.writeLocked()
		}
	}
	s.rows = append(s.rows, row)
	return s.writeLocked()
}

func (s *AppliedStore) remove(id gpu.Identity) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.rows[:0]
	for _, row := range s.rows {
		if !gpu.SameIdentity(row.Identity, id) {
			out = append(out, row)
		}
	}
	s.rows = out
	return s.writeLocked()
}

func (s *AppliedStore) writeLocked() error {
	b, err := json.MarshalIndent(s.rows, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, s.path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// Manager serializes every change so the watchdog, an exit restore and a
// user's apply never interleave on the same GPU.
type Manager struct {
	mu                 sync.Mutex
	backend            Backend
	store              *AppliedStore
	applyAutomatically atomic.Bool
}

func NewManager(backend Backend, store *AppliedStore) *Manager {
	return &Manager{backend: backend, store: store}
}

func (m *Manager) SetAutomatic(enabled bool) { m.applyAutomatically.Store(enabled) }

func (m *Manager) Snapshot() (Snapshot, error) {
	if m == nil || m.backend == nil {
		return Snapshot{}, errors.New("power control is unavailable")
	}
	rows, err := m.backend.Devices()
	snapshot := Snapshot{Devices: rows, ApplyAutomatically: m.applyAutomatically.Load()}
	if m.store != nil {
		snapshot.Applied = m.store.Records()
	}
	return snapshot, err
}

func (m *Manager) Apply(req SetRequest) (Device, error) {
	if m == nil || m.backend == nil || m.store == nil {
		return Device{}, errors.New("power control is unavailable")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	devices, err := m.backend.Devices()
	if err != nil {
		return Device{}, err
	}
	current, err := MatchDevice(devices, req.Identity)
	if err != nil {
		return Device{}, err
	}
	stock := current.DefaultW
	if stock <= 0 {
		stock = current.CurrentW
	}
	// A second apply must not record the first cap as stock: backends
	// without a driver default (AMD sysfs) only know the current limit.
	for _, row := range m.store.Records() {
		if gpu.SameIdentity(row.Identity, current.Identity) && row.StockW > 0 {
			stock = row.StockW
			break
		}
	}
	clamped := ClampWatts(req.Watts, current.MinW, current.MaxW)
	if err := m.store.put(AppliedLimit{Identity: current.Identity, StockW: stock, AppliedW: clamped}); err != nil {
		return Device{}, err
	}
	result, err := m.backend.SetLimit(current.Identity, clamped)
	if err != nil {
		return Device{}, err
	}
	if req.Advanced && req.ClockMax > 0 {
		if err := m.backend.SetLockedClocks(current.Identity, req.ClockMin, req.ClockMax); err != nil {
			return Device{}, err
		}
	}
	return result, nil
}

func (m *Manager) Restore(id gpu.Identity) error {
	if m == nil || m.backend == nil || m.store == nil {
		return errors.New("power control is unavailable")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.restoreLocked(id)
}

func (m *Manager) restoreLocked(id gpu.Identity) error {
	var row *AppliedLimit
	for _, candidate := range m.store.Records() {
		if gpu.SameIdentity(candidate.Identity, id) {
			copy := candidate
			row = &copy
			break
		}
	}
	if row != nil {
		if err := m.restoreRecorded(*row); err != nil {
			return err
		}
	} else if _, err := m.backend.RestoreDefault(id); err != nil {
		return err
	}
	_ = m.backend.ResetLockedClocks(id)
	return m.store.remove(id)
}

// Recover restores every record left by a crashed owner. A driver that no
// longer exposes a device is ignored; its record remains for the next start.
func (m *Manager) Recover() error {
	if m == nil || m.store == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var first error
	for _, row := range m.store.Records() {
		if err := m.restoreRecorded(row); err != nil {
			if first == nil {
				first = err
			}
			continue
		}
		_ = m.backend.ResetLockedClocks(row.Identity)
		if err := m.store.remove(row.Identity); err != nil && first == nil {
			first = err
		}
	}
	return first
}

func (m *Manager) RestoreAll() error {
	if m == nil || m.store == nil {
		return nil
	}
	if m.backend == nil {
		return errors.New("power control is unavailable")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var first error
	for _, row := range m.store.Records() {
		if err := m.restoreLocked(row.Identity); err != nil && first == nil {
			first = err
		}
	}
	return first
}

func (m *Manager) Energy(id gpu.Identity) (uint64, error) {
	if m == nil || m.backend == nil {
		return 0, errors.New("power control is unavailable")
	}
	return m.backend.Energy(id)
}

// Watchdog detects a driver reset that silently returned a cap to stock. A
// missing device is kept in the record so a later reappearance is recoverable.
func (m *Manager) Watchdog() error {
	if m == nil || m.backend == nil || m.store == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	devices, err := m.backend.Devices()
	if err != nil {
		return err
	}
	for _, row := range m.store.Records() {
		for _, device := range devices {
			if !gpu.SameIdentity(row.Identity, device.Identity) || row.AppliedW == row.StockW || math.Abs(device.CurrentW-row.StockW) > 0.5 {
				continue
			}
			if restoreErr := m.restoreRecorded(row); restoreErr != nil {
				return restoreErr
			}
			_ = m.backend.ResetLockedClocks(row.Identity)
			if removeErr := m.store.remove(row.Identity); removeErr != nil {
				return removeErr
			}
		}
	}
	return nil
}

// MatchDevice finds exactly one device for an identity. Two identical
// cards that report no UUID or PCI location can't be told apart, so power
// changes are refused rather than risk capping the wrong one.
func MatchDevice(devices []Device, id gpu.Identity) (Device, error) {
	var found []Device
	for _, d := range devices {
		if gpu.SameIdentity(d.Identity, id) {
			found = append(found, d)
		}
	}
	switch len(found) {
	case 0:
		return Device{}, fmt.Errorf("GPU %q is not present", id.Name)
	case 1:
		return found[0], nil
	default:
		return Device{}, fmt.Errorf("%d GPUs match %q and can't be told apart, so their power limits are left alone", len(found), id.Name)
	}
}

func (m *Manager) restoreRecorded(row AppliedLimit) error {
	if backend, ok := m.backend.(recordedRestorer); ok {
		_, err := backend.RestoreLimit(row.Identity, row.StockW)
		return err
	}
	_, err := m.backend.RestoreDefault(row.Identity)
	return err
}

// SortDevices gives the UI stable output without exposing index ordering as
// an identity contract.
func SortDevices(rows []Device) {
	sort.SliceStable(rows, func(i, j int) bool {
		return strings.ToLower(rows[i].Identity.Name) < strings.ToLower(rows[j].Identity.Name)
	})
}
