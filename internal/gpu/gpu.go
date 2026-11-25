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
	"strings"
	"unicode"
)

// GPU is a static description of one device.
type GPU struct {
	Index      int    `json:"index"`
	Name       string `json:"name"`
	Vendor     string `json:"vendor"`     // nvidia | amd | intel | other
	LUID       string `json:"luid"`       // Windows adapter LUID; joins DXGI and perf counters
	UUID       string `json:"uuid"`       // vendor UUID when available
	PCI        string `json:"pci"`        // PCI bus identity when a provider can supply it
	TotalMiB   int    `json:"totalMiB"`   // dedicated VRAM
	Integrated bool   `json:"integrated"` // iGPU: excluded from placement by default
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
