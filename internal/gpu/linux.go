//go:build linux

package gpu

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// LinuxOptions keeps hardware access injectable. Tests can build a small fake
// /sys tree and use a fake nvidia-smi executable without touching the host.
type LinuxOptions struct {
	SysfsRoot string
	Nvidia    NvidiaSMI
}

// Linux reports what DRM and vendor interfaces actually expose. Missing
// sensors remain unavailable instead of being represented by guessed zeros.
type Linux struct {
	root   string
	nvidia NvidiaSMI
}

func NewLinux(opts LinuxOptions) Linux {
	root := opts.SysfsRoot
	if root == "" {
		root = "/sys"
	}
	return Linux{root: root, nvidia: opts.Nvidia}
}

func (Linux) Name() string { return "linux" }

var pciAddressRE = regexp.MustCompile(`(?i)([0-9a-f]{4}:[0-9a-f]{2}:[0-9a-f]{2}\.[0-7])`)

type linuxCard struct {
	card string
	gpu  GPU
	dev  string
}

func (l Linux) cards() ([]linuxCard, error) {
	paths, err := filepath.Glob(filepath.Join(l.root, "class", "drm", "card[0-9]*"))
	if err != nil {
		return nil, err
	}
	var out []linuxCard
	for _, path := range paths {
		name := filepath.Base(path)
		if !isDRMCard(name) {
			continue
		}
		dev := filepath.Join(path, "device")
		pci := pciFromDevice(dev)
		vendorID := readHexFile(filepath.Join(dev, "vendor"))
		deviceID := readHexFile(filepath.Join(dev, "device"))
		vendor := VendorFromPCI(vendorID)
		total := bytesMiB(readIntFile(filepath.Join(dev, "mem_info_vram_total")))
		shared := 0 // Linux's DRM interface does not expose a comparable budget.
		integrated := LikelyIntegrated(vendor, total, shared)
		out = append(out, linuxCard{card: name, dev: dev, gpu: GPU{Index: len(out), Name: fallbackName(vendor, deviceID), Vendor: vendor,
			VendorID: vendorID, DeviceID: deviceID, PCI: pci, PCIBus: pciBusAddress(pci), TotalMiB: total, Integrated: integrated}})
	}
	if len(out) == 0 {
		return []linuxCard{}, nil
	}
	smi, _ := l.nvidia.List()
	for i := range out {
		for _, row := range smi {
			if out[i].gpu.Vendor != "nvidia" || !samePCIBus(out[i].gpu, row) {
				continue
			}
			out[i].gpu.Name = row.Name
			out[i].gpu.UUID = row.UUID
			out[i].gpu.TotalMiB = row.TotalMiB
			out[i].gpu.PCIBus = row.PCIBus
			break
		}
	}
	return out, nil
}

func (l Linux) List() ([]GPU, error) {
	cards, err := l.cards()
	if err != nil {
		return nil, err
	}
	out := make([]GPU, 0, len(cards))
	for _, card := range cards {
		out = append(out, card.gpu)
	}
	return out, nil
}

func (l Linux) Sample() ([]Sample, error) {
	cards, err := l.cards()
	if err != nil {
		return nil, err
	}
	out := make([]Sample, 0, len(cards))
	for _, card := range cards {
		s := Sample{Index: card.gpu.Index, Name: card.gpu.Name, PCIBus: card.gpu.PCIBus}
		used := readBytes(filepath.Join(card.dev, "mem_info_vram_used"))
		total := readBytes(filepath.Join(card.dev, "mem_info_vram_total"))
		if used.ok && total.ok {
			s.UsedMiB, s.FreeMiB = bytesMiB(used.value), max(bytesMiB(total.value)-bytesMiB(used.value), 0)
			s.MemoryAvailable = true
		}
		if value, ok := readIntAvailable(filepath.Join(card.dev, "gpu_busy_percent")); ok {
			s.UtilPct, s.UtilAvailable = clampPct(int(value)), true
		}
		if value, ok := firstHwmon(card.dev, "temp1_input"); ok {
			s.TempC, s.TempAvailable = int(value/1000), true
		}
		if value, ok := firstHwmon(card.dev, "power1_average"); ok {
			s.PowerW, s.PowerAvailable = float64(value)/1_000_000, true
		} else if value, ok := firstHwmon(card.dev, "power1_input"); ok {
			s.PowerW, s.PowerAvailable = float64(value)/1_000_000, true
		}
		out = append(out, s)
	}
	// NVIDIA telemetry is authoritative when the utility is available. It is
	// optional: an installed DRM adapter remains reportable without it.
	hasNvidia := false
	for _, card := range cards {
		hasNvidia = hasNvidia || card.gpu.Vendor == "nvidia"
	}
	if hasNvidia {
		rows, smiErr := l.nvidia.Sample()
		if smiErr != nil {
			return out, &PartialSampleError{Err: fmt.Errorf("nvidia-smi: %w", smiErr)}
		}
		mergeLinuxSamples(out, rows)
	}
	return out, nil
}

func isDRMCard(name string) bool {
	if !strings.HasPrefix(name, "card") || len(name) == 4 {
		return false
	}
	_, err := strconv.Atoi(name[4:])
	return err == nil
}

func pciFromDevice(device string) string {
	if resolved, err := filepath.EvalSymlinks(device); err == nil {
		// The resolved DRM path includes PCI bridges before the physical
		// function; the last address is the adapter itself.
		matches := pciAddressRE.FindAllStringSubmatch(resolved, -1)
		if len(matches) > 0 {
			return strings.ToLower(matches[len(matches)-1][1])
		}
	}
	if b, err := os.ReadFile(filepath.Join(device, "uevent")); err == nil {
		for _, line := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(line, "PCI_SLOT_NAME=") {
				return strings.ToLower(strings.TrimSpace(strings.TrimPrefix(line, "PCI_SLOT_NAME=")))
			}
		}
	}
	return ""
}

func fallbackName(vendor string, device uint32) string {
	if vendor == "other" {
		return fmt.Sprintf("GPU (device 0x%x)", device)
	}
	names := map[string]string{"amd": "AMD", "nvidia": "NVIDIA", "intel": "Intel"}
	return fmt.Sprintf("%s GPU (device 0x%x)", names[vendor], device)
}

func samePCIBus(a GPU, b GPU) bool {
	return a.PCIBus != 0 && b.PCIBus != 0 && a.PCIBus == b.PCIBus
}

func mergeLinuxSamples(dst, src []Sample) {
	used := make([]bool, len(src))
	for i := range dst {
		for j := range src {
			if used[j] || !samePCIBusSample(dst[i], src[j]) {
				continue
			}
			used[j] = true
			if src[j].Name != "" {
				dst[i].Name = src[j].Name
			}
			if src[j].MemoryAvailable {
				dst[i].UsedMiB, dst[i].FreeMiB, dst[i].MemoryAvailable = src[j].UsedMiB, src[j].FreeMiB, true
			}
			if src[j].UtilAvailable {
				dst[i].UtilPct, dst[i].UtilAvailable = src[j].UtilPct, true
			}
			if src[j].TempAvailable {
				dst[i].TempC, dst[i].TempAvailable = src[j].TempC, true
			}
			if src[j].PowerAvailable {
				dst[i].PowerW, dst[i].PowerAvailable = src[j].PowerW, true
			}
			if src[j].ClocksAvailable {
				dst[i].GPUClockMHz, dst[i].MemoryClockMHz, dst[i].ClocksAvailable = src[j].GPUClockMHz, src[j].MemoryClockMHz, true
			}
			break
		}
	}
}

func samePCIBusSample(a, b Sample) bool {
	return a.PCIBus != 0 && b.PCIBus != 0 && a.PCIBus == b.PCIBus
}

type readResult struct {
	value int64
	ok    bool
}

func readBytes(path string) readResult {
	value, ok := readIntAvailable(path)
	return readResult{value: value, ok: ok}
}

func readIntFile(path string) int64 {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	v, _ := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	return v
}

func readIntAvailable(path string) (int64, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	v, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	return v, err == nil
}

func readHexFile(path string) uint32 {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	v, _ := strconv.ParseUint(strings.TrimSpace(strings.TrimPrefix(string(b), "0x")), 16, 32)
	return uint32(v)
}

func bytesMiB(value int64) int {
	if value <= 0 {
		return 0
	}
	return int(value / (1024 * 1024))
}

func pciBusAddress(pci string) int { return pciBus([]string{pci}) }

func firstHwmon(device, name string) (int64, bool) {
	paths, _ := filepath.Glob(filepath.Join(device, "hwmon", "hwmon*", name))
	for _, path := range paths {
		if v, ok := readIntAvailable(path); ok {
			return v, true
		}
	}
	return 0, false
}
