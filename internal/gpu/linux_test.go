//go:build linux

package gpu

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLinuxSysfsProviderAndNvidiaMerge(t *testing.T) {
	root := t.TempDir()
	amd := filepath.Join(root, "devices", "0000:02:00.0")
	nvidia := filepath.Join(root, "devices", "0000:01:00.0")
	for _, dev := range []string{amd, nvidia} {
		if err := os.MkdirAll(filepath.Join(dev, "hwmon", "hwmon0"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(path, value string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(amd, "vendor"), "0x1002\n")
	write(filepath.Join(amd, "device"), "0x15c8\n")
	write(filepath.Join(amd, "uevent"), "PCI_SLOT_NAME=0000:02:00.0\n")
	write(filepath.Join(amd, "mem_info_vram_total"), "2147483648\n")
	write(filepath.Join(amd, "mem_info_vram_used"), "524288000\n")
	write(filepath.Join(amd, "gpu_busy_percent"), "37\n")
	write(filepath.Join(amd, "hwmon", "hwmon0", "temp1_input"), "58000\n")
	write(filepath.Join(amd, "hwmon", "hwmon0", "power1_input"), "42000000\n")
	write(filepath.Join(nvidia, "vendor"), "0x10de\n")
	write(filepath.Join(nvidia, "device"), "0x2504\n")
	write(filepath.Join(nvidia, "uevent"), "PCI_SLOT_NAME=0000:01:00.0\n")
	for _, card := range []struct{ name, target string }{{"card0", amd}, {"card1", nvidia}} {
		cardDir := filepath.Join(root, "class", "drm", card.name)
		if err := os.MkdirAll(filepath.Dir(cardDir), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(cardDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(card.target, filepath.Join(cardDir, "device")); err != nil {
			t.Fatal(err)
		}
	}
	smi := filepath.Join(root, "nvidia-smi")
	write(smi, "#!/bin/sh\ncase \"$1\" in\n  --query-gpu=index,name,uuid,memory.total,pci.bus_id) echo '0, NVIDIA Test, GPU-test, 4096, 00000000:01:00.0' ;;\n  --query-gpu=index,name,memory.used,memory.free,utilization.gpu,temperature.gpu,power.draw,clocks.current.graphics,clocks.current.memory,pci.bus_id) echo '0, NVIDIA Test, 100, 3996, 42, 61, 210.5, 1800, 700, 00000000:01:00.0' ;;\nesac\n")
	if err := os.Chmod(smi, 0o700); err != nil {
		t.Fatal(err)
	}

	provider := NewLinux(LinuxOptions{SysfsRoot: root, Nvidia: NvidiaSMI{Path: smi}})
	list, err := provider.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].PCI != "0000:02:00.0" || list[0].VendorID != 0x1002 || list[0].DeviceID != 0x15c8 || !list[0].Integrated || list[0].TotalMiB != 2048 {
		t.Fatalf("list = %+v", list)
	}
	if list[1].Name != "NVIDIA Test" || list[1].TotalMiB != 4096 || list[1].PCI != "0000:01:00.0" {
		t.Fatalf("nvidia merge = %+v", list[1])
	}
	samples, err := provider.Sample()
	if err != nil || len(samples) != 2 {
		t.Fatalf("samples = %+v, %v", samples, err)
	}
	if !samples[0].MemoryAvailable || samples[0].UsedMiB != 500 || samples[0].UtilPct != 37 || samples[0].TempC != 58 || samples[0].PowerW != 42 {
		t.Fatalf("AMD sample = %+v", samples[0])
	}
	if !samples[1].MemoryAvailable || samples[1].UsedMiB != 100 || samples[1].UtilPct != 42 || samples[1].TempC != 61 || samples[1].PowerW != 210.5 {
		t.Fatalf("NVIDIA sample = %+v", samples[1])
	}
}

func TestLinuxMissingSensorIsUnavailable(t *testing.T) {
	root := t.TempDir()
	dev := filepath.Join(root, "devices", "0000:02:00.0")
	if err := os.MkdirAll(dev, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{"vendor": "0x1002", "device": "0x15c8", "uevent": "PCI_SLOT_NAME=0000:02:00.0\n"} {
		if err := os.WriteFile(filepath.Join(dev, name), []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	card := filepath.Join(root, "class", "drm", "card0")
	if err := os.MkdirAll(filepath.Dir(card), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(card, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dev, filepath.Join(card, "device")); err != nil {
		t.Fatal(err)
	}
	samples, err := NewLinux(LinuxOptions{SysfsRoot: root}).Sample()
	if err != nil || len(samples) != 1 || samples[0].MemoryAvailable || samples[0].TempAvailable || samples[0].PowerAvailable {
		t.Fatalf("missing values = %+v, %v", samples, err)
	}
}
