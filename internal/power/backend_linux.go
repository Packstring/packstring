//go:build linux

package power

import (
	"encoding/csv"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/packstring/packstring/internal/gpu"
)

// Linux uses the existing nvidia-smi path rather than adding a cgo NVML
// dependency. AMD sysfs power caps are used when the agent can write them.
type LinuxOptions struct {
	SysfsRoot string
	NvidiaSMI string
}

type Linux struct {
	root string
	smi  string
}

func NewLinux(opts LinuxOptions) Linux {
	root := opts.SysfsRoot
	if root == "" {
		root = "/sys"
	}
	smi := opts.NvidiaSMI
	if smi == "" {
		smi = "nvidia-smi"
	}
	return Linux{root: root, smi: smi}
}

func NewDefault() Backend { return NewLinux(LinuxOptions{}) }

type linuxRow struct {
	Device
	hwmon string
	cap   string
	min   string
	max   string
}

func (l Linux) Devices() ([]Device, error) {
	physical := gpu.NewLinux(gpu.LinuxOptions{SysfsRoot: l.root})
	list, listErr := physical.List()
	rows, smiErr := l.nvidiaRows()
	var out []Device
	for _, g := range list {
		if g.Vendor == "nvidia" {
			for _, row := range rows {
				if gpu.SameIdentity(gpu.IdentityOf(g), row.Identity) {
					out = append(out, row.Device)
					break
				}
			}
			continue
		}
		if g.Vendor != "amd" {
			continue
		}
		if row, ok := l.amdRow(g); ok {
			out = append(out, row.Device)
		}
	}
	SortDevices(out)
	if len(out) == 0 && listErr != nil && smiErr != nil {
		return nil, errors.Join(listErr, smiErr)
	}
	return out, nil
}

func (l Linux) nvidiaRows() ([]linuxRow, error) {
	query := "name,uuid,pci.bus_id,power.draw,power.limit,power.min_limit,power.max_limit,power.default_limit"
	rows, err := l.smiQuery(query)
	if err != nil {
		return nil, err
	}
	out := make([]linuxRow, 0, len(rows))
	for _, row := range rows {
		if len(row) < 8 {
			return nil, fmt.Errorf("nvidia-smi power row has %d fields", len(row))
		}
		limit, _ := strconv.ParseFloat(strings.TrimSpace(row[4]), 64)
		minW, _ := strconv.ParseFloat(strings.TrimSpace(row[5]), 64)
		maxW, _ := strconv.ParseFloat(strings.TrimSpace(row[6]), 64)
		defaultW, _ := strconv.ParseFloat(strings.TrimSpace(row[7]), 64)
		out = append(out, linuxRow{Device: Device{Identity: gpu.Identity{Name: row[0], UUID: row[1], PCI: normalizePCI(row[2])}, Vendor: "nvidia", CurrentW: limit, DefaultW: defaultW, MinW: minW, MaxW: maxW, EnergyAvailable: true}, cap: fmt.Sprintf("limit:%.3f", limit)})
	}
	return out, nil
}

func (l Linux) amdRow(g gpu.GPU) (linuxRow, bool) {
	dev := filepath.Join(l.root, "class", "drm")
	paths, _ := filepath.Glob(filepath.Join(dev, "card[0-9]*", "device"))
	for _, path := range paths {
		if pciFromPowerDevice(path) != "" && !strings.EqualFold(pciFromPowerDevice(path), g.PCI) {
			continue
		}
		hwmons, _ := filepath.Glob(filepath.Join(path, "hwmon", "hwmon*"))
		for _, hw := range hwmons {
			capPath := filepath.Join(hw, "power1_cap")
			minPath := filepath.Join(hw, "power1_cap_min")
			maxPath := filepath.Join(hw, "power1_cap_max")
			current, ok := microwatts(capPath)
			minW, minOK := microwatts(minPath)
			maxW, maxOK := microwatts(maxPath)
			if !ok || !minOK || !maxOK {
				continue
			}
			return linuxRow{Device: Device{Identity: gpu.IdentityOf(g), Vendor: "amd", CurrentW: current, DefaultW: current, MinW: minW, MaxW: maxW, Note: "AMD sysfs power cap"}, hwmon: hw, cap: capPath, min: minPath, max: maxPath}, true
		}
	}
	return linuxRow{}, false
}

func (l Linux) find(id gpu.Identity) (linuxRow, error) {
	rows, err := l.nvidiaRows()
	if err == nil {
		for _, row := range rows {
			if gpu.SameIdentity(row.Identity, id) {
				return row, nil
			}
		}
	}
	physical := gpu.NewLinux(gpu.LinuxOptions{SysfsRoot: l.root})
	for _, g := range mustList(physical) {
		if g.Vendor == "amd" && gpu.SameIdentity(gpu.IdentityOf(g), id) {
			if row, ok := l.amdRow(g); ok {
				return row, nil
			}
		}
	}
	if err != nil {
		return linuxRow{}, err
	}
	return linuxRow{}, fmt.Errorf("GPU %q is not present", id.Name)
}

func (l Linux) SetLimit(id gpu.Identity, watts float64) (Device, error) {
	row, err := l.find(id)
	if err != nil {
		return Device{}, err
	}
	watts = ClampWatts(watts, row.MinW, row.MaxW)
	if row.Vendor == "amd" {
		if err := os.WriteFile(row.cap, []byte(fmt.Sprintf("%d", int64(watts*1_000_000))), 0o600); err != nil {
			return Device{}, fmt.Errorf("write AMD power cap: %w", err)
		}
		row.CurrentW = watts
		return row.Device, nil
	}
	if row.Identity.UUID == "" {
		return Device{}, errors.New("NVIDIA UUID is unavailable; refusing an index-based power change")
	}
	if err := l.runSmi("-i", row.Identity.UUID, "-pl", strconv.FormatFloat(watts, 'f', 3, 64)); err != nil {
		return Device{}, err
	}
	row.CurrentW = watts
	return row.Device, nil
}

func (l Linux) RestoreDefault(id gpu.Identity) (Device, error) {
	row, err := l.find(id)
	if err != nil {
		return Device{}, err
	}
	return l.SetLimit(row.Identity, row.DefaultW)
}

// RestoreLimit uses the manager's recorded stock value for sysfs backends;
// AMD exposes min/max/current but not a portable stock-limit query.
func (l Linux) RestoreLimit(id gpu.Identity, watts float64) (Device, error) {
	return l.SetLimit(id, watts)
}

func (l Linux) Energy(id gpu.Identity) (uint64, error) {
	row, err := l.find(id)
	if err != nil {
		return 0, err
	}
	if row.Identity.UUID == "" {
		return 0, errors.New("NVIDIA UUID is unavailable")
	}
	rows, err := l.smiQuery("uuid,energy.total")
	if err != nil {
		return 0, err
	}
	for _, values := range rows {
		if len(values) >= 2 && strings.EqualFold(strings.TrimSpace(values[0]), row.Identity.UUID) {
			v, parseErr := strconv.ParseFloat(strings.TrimSpace(values[1]), 64)
			return uint64(v * 1000), parseErr // nvidia-smi reports joules here
		}
	}
	return 0, errors.New("energy counter is unavailable")
}

func (Linux) SetLockedClocks(gpu.Identity, int, int) error {
	return errors.New("locked clocks are unavailable on Linux backend")
}
func (Linux) ResetLockedClocks(gpu.Identity) error { return nil }

func (l Linux) smiQuery(query string) ([][]string, error) {
	cmd := exec.Command(l.smi, "--query-gpu="+query, "--format=csv,noheader,nounits")
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("nvidia-smi: %w", err)
	}
	reader := csv.NewReader(strings.NewReader(string(out)))
	reader.TrimLeadingSpace = true
	return reader.ReadAll()
}

func (l Linux) runSmi(args ...string) error {
	if out, err := exec.Command(l.smi, args...).CombinedOutput(); err != nil {
		return fmt.Errorf("nvidia-smi: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func microwatts(path string) (float64, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(string(b)), 64)
	return v / 1_000_000, err == nil
}

func pciFromPowerDevice(path string) string {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return ""
	}
	parts := strings.Split(filepath.ToSlash(resolved), "/")
	for i := len(parts) - 1; i >= 0; i-- {
		if len(parts[i]) == 12 && strings.Count(parts[i], ":") == 2 && strings.Contains(parts[i], ".") {
			return normalizePCI(parts[i])
		}
	}
	return ""
}

func normalizePCI(raw string) string {
	raw = strings.TrimSpace(strings.ToLower(raw))
	// nvidia-smi prints an 8-digit domain (00000000:03:00.0); sysfs uses
	// four digits (0000:03:00.0).
	if strings.HasPrefix(raw, "00000000:") {
		raw = raw[4:]
	}
	return raw
}

func mustList(p gpu.Provider) []gpu.GPU {
	list, _ := p.List()
	return list
}
