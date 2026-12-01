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
	"unicode"
)

// GPU is a static description of one device.
type GPU struct {
	Index         int    `json:"index"`
	Name          string `json:"name"`
	Vendor        string `json:"vendor"` // nvidia | amd | intel | other
	VendorID      uint32 `json:"vendorId,omitempty"`
	DeviceID      uint32 `json:"deviceId,omitempty"`
	LUID          string `json:"luid"`   // Windows adapter LUID; joins DXGI and perf counters
	UUID          string `json:"uuid"`   // vendor UUID when available
	PCI           string `json:"pci"`    // PCI bus identity when a provider can supply it
	PCIBus        int    `json:"pciBus"` // PCI bus number when a vendor API reports it
	DriverVersion string `json:"driverVersion,omitempty"`
	TotalMiB      int    `json:"totalMiB"`            // dedicated VRAM
	SharedMiB     int    `json:"sharedMiB,omitempty"` // shared system-memory budget, when known
	Integrated    bool   `json:"integrated"`          // iGPU: excluded from placement by default
}

// Identity is the part of an adapter description that survives device-order
// changes: the name, plus the NVIDIA UUID or PCI location where a provider
// has them. The Windows LUID is deliberately not part of it: Windows assigns
// a new LUID to every adapter at each boot (and on a driver reset), so a
// remembered LUID would call every model "moved" after a restart. On the
// 3-GPU machine the Windows provider reports neither UUID nor PCI, so the
// name decides; two identical cards can only be told apart once a stable
// PCI location is filled in.
type Identity struct {
	Name string `json:"name"`
	UUID string `json:"uuid,omitempty"`
	PCI  string `json:"pci,omitempty"`
}

func IdentityOf(g GPU) Identity {
	return Identity{Name: g.Name, UUID: g.UUID, PCI: g.PCI}
}

// IdentityKey is safe to use as a settings key. It never includes the
// volatile adapter index or Windows LUID.
func IdentityKey(i Identity) string {
	if strings.TrimSpace(i.UUID) != "" {
		return "uuid:" + strings.ToLower(strings.TrimSpace(i.UUID))
	}
	if strings.TrimSpace(i.PCI) != "" {
		return "pci:" + strings.ToLower(strings.TrimSpace(i.PCI))
	}
	return "name:" + normalizeName(i.Name)
}

// LikelyIntegrated applies the conservative rule used when a provider does
// not expose an explicit adapter class: tiny or absent dedicated VRAM plus a
// large shared-memory budget is an integrated adapter.
func LikelyIntegrated(vendor string, dedicatedMiB, sharedMiB int) bool {
	if dedicatedMiB <= 0 {
		return true
	}
	if dedicatedMiB > 2048 {
		return false
	}
	if strings.EqualFold(vendor, "amd") && dedicatedMiB <= 2048 {
		return true
	}
	return sharedMiB > max(dedicatedMiB*2, 4096)
}

// SameIdentity compares a saved adapter with a current one without using its
// volatile Packstring index. Names cover providers that cannot expose an id.
func SameIdentity(a, b Identity) bool {
	if normalizeName(a.Name) != normalizeName(b.Name) {
		return false
	}
	if a.UUID != "" && b.UUID != "" {
		return strings.EqualFold(a.UUID, b.UUID)
	}
	if a.PCI != "" && b.PCI != "" {
		return strings.EqualFold(a.PCI, b.PCI)
	}
	return normalizeName(a.Name) != ""
}

func normalizeName(s string) string {
	s = strings.ToLower(s)
	for _, junk := range []string{"(tm)", "(r)", "™", "®"} {
		s = strings.ReplaceAll(s, junk, " ")
	}
	var b strings.Builder
	space := false
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
			space = false
		} else if !space {
			b.WriteByte(' ')
			space = true
		}
	}
	return strings.TrimSpace(b.String())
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
	MemoryAvailable bool             `json:"memoryAvailable"` // UsedMiB/FreeMiB came from a real counter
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

// PartialSampleError comes with samples that are missing the Windows counter
// values (VRAM use, engine load) but still carry whatever the vendor APIs
// reported. Callers that only check err != nil keep treating it as a failure;
// callers that can use partial data take the samples via errors.As.
type PartialSampleError struct{ Err error }

func (e *PartialSampleError) Error() string { return e.Err.Error() }
func (e *PartialSampleError) Unwrap() error { return e.Err }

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
