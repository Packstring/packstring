// Package gpu discovers GPUs and samples their memory and utilisation.
//
// The MVP's main provider is vendor-neutral and Windows-native: DXGI for the
// adapter list (name, vendor, dedicated VRAM, LUID) and the Windows "GPU Adapter
// Memory" performance counters for live usage. That covers NVIDIA, AMD and
// Intel on the same machine. The nvidia-smi provider adds NVIDIA-only details
// (utilisation, temperature, power). See docs/MVP-SPEC.md §6.4.
//
// Each GPU is later matched to a llama.cpp device name (e.g. "Vulkan0") using
// `llama-server --list-devices`.
package gpu

import (
	"strconv"
	"strings"
	"sync"
	"time"
)

// GPU is a static description of one device.
type GPU struct {
	Index      int    `json:"index"`
	Name       string `json:"name"`
	Vendor     string `json:"vendor"`     // nvidia | amd | intel | other
	LUID       string `json:"luid"`       // Windows adapter LUID; joins DXGI and perf counters
	UUID       string `json:"uuid"`       // vendor UUID when available
	PCIBus     int    `json:"pciBus"`     // PCI bus number when a vendor API reports it
	TotalMiB   int    `json:"totalMiB"`   // dedicated VRAM
	Integrated bool   `json:"integrated"` // iGPU: excluded from placement by default
}

// Sample is a point-in-time reading for one device. Fields a provider can't
// supply are left at zero and their Available flag is false.
type Sample struct {
	Index           int              `json:"index"`
	Name            string           `json:"name,omitempty"`
	LUID            string           `json:"luid,omitempty"`
	PCIBus          int              `json:"pciBus,omitempty"`
	UsedMiB         int              `json:"usedMiB"`
	FreeMiB         int              `json:"freeMiB"`
	UtilPct         int              `json:"utilPct"`
	UtilAvailable   bool             `json:"utilAvailable"`
	TempC           int              `json:"tempC"`
	HotspotC        int              `json:"hotspotC"`
	TempAvailable   bool             `json:"tempAvailable"`
	PowerW          float64          `json:"powerW"`
	PowerAvailable  bool             `json:"powerAvailable"`
	GPUClockMHz     int              `json:"gpuClockMHz"`
	MemoryClockMHz  int              `json:"memoryClockMHz"`
	ClocksAvailable bool             `json:"clocksAvailable"`
	History         []TelemetryPoint `json:"history,omitempty"`
	Throttling      bool             `json:"throttling"`
}

// TelemetryPoint is the small, serialisable history retained for one GPU.
type TelemetryPoint struct {
	At             time.Time `json:"at"`
	TempC          int       `json:"tempC"`
	HotspotC       int       `json:"hotspotC"`
	PowerW         float64   `json:"powerW"`
	GPUClockMHz    int       `json:"gpuClockMHz"`
	MemoryClockMHz int       `json:"memoryClockMHz"`
	UtilPct        int       `json:"utilPct"`
	UtilAvailable  bool      `json:"utilAvailable"`
}

const (
	telemetryHistoryWindow = 10 * time.Minute
	telemetryMinStep       = 5 * time.Second
)

// HistoryStore keeps a bounded, per-adapter series. It lives above providers
// because one provider sample can combine several vendor APIs.
type HistoryStore struct {
	mu     sync.Mutex
	rows   map[string][]TelemetryPoint
	now    func() time.Time
	window time.Duration
}

func NewHistoryStore() *HistoryStore {
	return &HistoryStore{rows: map[string][]TelemetryPoint{}, now: time.Now, window: telemetryHistoryWindow}
}

// Add appends the samples and returns copies carrying their recent history.
func (h *HistoryStore) Add(samples []Sample) []Sample {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.rows == nil {
		h.rows = map[string][]TelemetryPoint{}
	}
	if h.now == nil {
		h.now = time.Now
	}
	if h.window <= 0 {
		h.window = telemetryHistoryWindow
	}
	now := h.now()
	for i := range samples {
		key := sampleKey(samples[i])
		point := TelemetryPoint{At: now, TempC: samples[i].TempC, HotspotC: samples[i].HotspotC, PowerW: samples[i].PowerW,
			GPUClockMHz: samples[i].GPUClockMHz, MemoryClockMHz: samples[i].MemoryClockMHz, UtilPct: samples[i].UtilPct, UtilAvailable: samples[i].UtilAvailable}
		rows := h.rows[key]
		// Several pages poll Sample every 2 s each; keep one point per
		// telemetryMinStep so the series has a steady rate (120 points in 10
		// minutes) whoever is polling.
		if n := len(rows); n == 0 || now.Sub(rows[n-1].At) >= telemetryMinStep {
			rows = append(rows, point)
		}
		cut := now.Add(-h.window)
		first := 0
		for first < len(rows) && rows[first].At.Before(cut) {
			first++
		}
		rows = rows[first:]
		h.rows[key] = rows
		samples[i].History = append([]TelemetryPoint(nil), rows...)
		samples[i].Throttling = IsThrottling(rows)
	}
	return samples
}

func sampleKey(s Sample) string {
	if s.LUID != "" {
		return "luid:" + strings.ToLower(s.LUID)
	}
	if s.PCIBus > 0 {
		return "bus:" + strings.ToLower(strings.TrimSpace(s.Name)) + ":" + strconv.Itoa(s.PCIBus)
	}
	if s.Name != "" {
		return "name:" + strings.ToLower(strings.TrimSpace(s.Name))
	}
	return "index:" + strconv.Itoa(s.Index)
}

// IsThrottling detects a sustained-load clock drop near the recent thermal
// peak. It is deliberately conservative: idle samples and missing sensors do
// not produce a warning.
func IsThrottling(points []TelemetryPoint) bool {
	if len(points) < 3 {
		return false
	}
	current := points[len(points)-1]
	if !current.UtilAvailable || current.UtilPct < 70 || current.GPUClockMHz <= 0 {
		return false
	}
	peakClock, peakTemp := 0, 0
	for _, p := range points[:len(points)-1] {
		if p.GPUClockMHz > peakClock {
			peakClock = p.GPUClockMHz
		}
		t := p.TempC
		if p.HotspotC > t {
			t = p.HotspotC
		}
		if t > peakTemp {
			peakTemp = t
		}
	}
	currentTemp := current.TempC
	if current.HotspotC > currentTemp {
		currentTemp = current.HotspotC
	}
	if peakClock <= 0 || peakTemp <= 0 || currentTemp <= 0 || currentTemp < peakTemp-2 {
		return false
	}
	return current.GPUClockMHz <= int(float64(peakClock)*0.85)
}

// ProcessUsage is one process's dedicated VRAM on one adapter.
type ProcessUsage struct {
	PID     int    `json:"pid"`
	LUID    string `json:"luid"` // matches GPU.LUID
	UsedMiB int    `json:"usedMiB"`
}

// Provider is implemented once per data source (windows, nvidia, amd...).
type Provider interface {
	Name() string
	List() ([]GPU, error)
	Sample() ([]Sample, error)
}

// VendorFromPCI maps a PCI vendor ID to a vendor name.
func VendorFromPCI(id uint32) string {
	switch id {
	case 0x10DE:
		return "nvidia"
	case 0x1002, 0x1022:
		return "amd"
	case 0x8086:
		return "intel"
	}
	return "other"
}
