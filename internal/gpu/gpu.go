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

// GPU is a static description of one device.
type GPU struct {
	Index      int    `json:"index"`
	Name       string `json:"name"`
	Vendor     string `json:"vendor"`     // nvidia | amd | intel | other
	LUID       string `json:"luid"`       // Windows adapter LUID; joins DXGI and perf counters
	UUID       string `json:"uuid"`       // vendor UUID when available
	TotalMiB   int    `json:"totalMiB"`   // dedicated VRAM
	Integrated bool   `json:"integrated"` // iGPU: excluded from placement by default
}

// Sample is a point-in-time reading for one device. Fields a provider can't
// supply are left at zero.
type Sample struct {
	Index   int     `json:"index"`
	UsedMiB int     `json:"usedMiB"`
	FreeMiB int     `json:"freeMiB"`
	UtilPct int     `json:"utilPct"`
	TempC   int     `json:"tempC"`
	PowerW  float64 `json:"powerW"`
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
