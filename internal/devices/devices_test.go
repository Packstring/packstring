package devices

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/packstring/packstring/internal/gpu"
)

// Real output from llama.cpp b11393 (Vulkan build) on the dev machine.
const devMachine = `load_backend: loaded RPC backend from C:\llama\ggml-rpc.dll
ggml_vulkan: Found 3 Vulkan devices:
ggml_vulkan: 0 = AMD Radeon RX 7900 XTX (AMD proprietary driver) | uma: 0 | fp16: 1
Available devices:
  Vulkan0: AMD Radeon RX 7900 XTX (24560 MiB, 23748 MiB free)
  Vulkan1: AMD Radeon(TM) Graphics (48526 MiB, 46100 MiB free)
  Vulkan2: NVIDIA GeForce RTX 4070 Ti SUPER (16061 MiB, 15293 MiB free)
`

// What the windows provider reports for the same machine (DXGI order).
var devGPUs = []gpu.GPU{
	{Index: 0, Name: "NVIDIA GeForce RTX 4070 Ti SUPER", Vendor: "nvidia", TotalMiB: 16048},
	{Index: 1, Name: "AMD Radeon RX 7900 XTX", Vendor: "amd", TotalMiB: 24560},
	{Index: 2, Name: "AMD Radeon(TM) Graphics", Vendor: "amd", TotalMiB: 512, Integrated: true},
}

func TestParse(t *testing.T) {
	ds := Parse(devMachine)
	if len(ds) != 3 {
		t.Fatalf("got %d devices: %+v", len(ds), ds)
	}
	want := Device{Name: "Vulkan2", Backend: "Vulkan", Description: "NVIDIA GeForce RTX 4070 Ti SUPER", TotalMiB: 16061, FreeMiB: 15293}
	if ds[2] != want {
		t.Errorf("ds[2] = %+v, want %+v", ds[2], want)
	}
	if ds := Parse("  CUDA0: NVIDIA GeForce RTX 3090 (24575 MiB, 23000 MiB free)\n  ROCm0: Radeon RX 7900 XTX (24560 MiB, 24000 MiB free)"); len(ds) != 2 || ds[0].Backend != "CUDA" || ds[1].Name != "ROCm0" {
		t.Errorf("cuda/rocm parse: %+v", ds)
	}
}

func TestParseAndMatchSYCLIntelDevices(t *testing.T) {
	gpus := []gpu.GPU{
		{Index: 0, Name: "NVIDIA GeForce RTX 4070 Ti SUPER", Vendor: "nvidia", TotalMiB: 16048},
		{Index: 1, Name: "AMD Radeon RX 7900 XTX", Vendor: "amd", TotalMiB: 24560},
		{Index: 2, Name: "Intel(R) Arc(TM) A770 Graphics", Vendor: "intel", TotalMiB: 16384},
		{Index: 3, Name: "Intel(R) Graphics", Vendor: "intel", TotalMiB: 512, Integrated: true},
	}
	out := `Available devices:
  SYCL0: Intel(R) Arc(TM) A770 Graphics (16368 MiB, 15000 MiB free)
  SYCL1: Intel(R) Graphics (512 MiB, 500 MiB free)
  Vulkan0: AMD Radeon RX 7900 XTX (24560 MiB, 24000 MiB free)
  CUDA0: NVIDIA GeForce RTX 4070 Ti SUPER (16061 MiB, 15000 MiB free)`
	ds := Parse(out)
	if len(ds) != 4 || ds[0].Backend != "SYCL" || ds[1].Name != "SYCL1" {
		t.Fatalf("parsed devices = %+v", ds)
	}
	mapped := Match(gpus, ds)
	want := map[string]int{"SYCL0": 2, "SYCL1": 3, "Vulkan0": 1, "CUDA0": 0}
	for _, d := range mapped {
		if d.GPU != want[d.Name] || !d.Sure {
			t.Errorf("%s -> gpu %d sure=%v, want gpu %d sure", d.Name, d.GPU, d.Sure, want[d.Name])
		}
	}
}

func TestMatchDevMachine(t *testing.T) {
	m := Match(devGPUs, Parse(devMachine))
	want := map[string]int{"Vulkan0": 1, "Vulkan1": 2, "Vulkan2": 0}
	for _, d := range m {
		if d.GPU != want[d.Name] || !d.Sure {
			t.Errorf("%s -> gpu %d sure=%v, want gpu %d sure", d.Name, d.GPU, d.Sure, want[d.Name])
		}
	}
}

func TestMatchIdenticalCards(t *testing.T) {
	gpus := []gpu.GPU{
		{Index: 0, Name: "NVIDIA GeForce RTX 3090", TotalMiB: 24576},
		{Index: 1, Name: "NVIDIA GeForce RTX 3090", TotalMiB: 24576},
	}
	m := Match(gpus, Parse("  CUDA0: NVIDIA GeForce RTX 3090 (24575 MiB, 1 MiB free)\n  CUDA1: NVIDIA GeForce RTX 3090 (24575 MiB, 1 MiB free)\n  Vulkan0: NVIDIA GeForce RTX 3090 (24575 MiB, 1 MiB free)"))
	if m[0].GPU != 0 || m[1].GPU != 1 || m[2].GPU != 0 {
		t.Errorf("assignment: %+v", m)
	}
	for _, d := range m {
		if d.Sure {
			t.Errorf("%s should not be sure with identical cards", d.Name)
		}
	}
}

func TestMatchUnknown(t *testing.T) {
	m := Match(devGPUs, Parse("  RPC0: 192.168.1.5:50052 (24000 MiB, 24000 MiB free)"))
	if m[0].GPU != -1 {
		t.Errorf("RPC device matched gpu %d", m[0].GPU)
	}
}

func TestCompareDetectsVulkanReorder(t *testing.T) {
	old := Parse("  Vulkan0: AMD Radeon RX 7900 XTX (24560 MiB, 24000 MiB free)\n  Vulkan1: AMD Radeon(TM) Graphics (48526 MiB, 46000 MiB free)\n  Vulkan2: NVIDIA GeForce RTX 4070 Ti SUPER (16061 MiB, 15000 MiB free)")
	now := Parse("  Vulkan0: AMD Radeon RX 7900 XTX (24560 MiB, 24000 MiB free)\n  Vulkan1: NVIDIA GeForce RTX 4070 Ti SUPER (16061 MiB, 15000 MiB free)\n  Vulkan2: AMD Radeon(TM) Graphics (48526 MiB, 46000 MiB free)")
	gpus := []gpu.GPU{
		{Index: 0, Name: "NVIDIA GeForce RTX 4070 Ti SUPER", Vendor: "nvidia", LUID: "4070"},
		{Index: 1, Name: "AMD Radeon RX 7900 XTX", Vendor: "amd", LUID: "7900"},
		{Index: 2, Name: "AMD Radeon(TM) Graphics", Vendor: "amd", LUID: "igpu", Integrated: true},
	}
	remembered := map[string]gpu.Identity{}
	for _, d := range Match(gpus, old) {
		remembered[d.Name] = gpu.IdentityOf(gpus[d.GPU])
	}
	mismatches := Compare(gpus, Match(gpus, now), remembered)
	if len(mismatches) != 2 {
		t.Fatalf("mismatches = %+v, want Vulkan1 and Vulkan2", mismatches)
	}
	if mismatches[0].Device != "Vulkan1" || mismatches[0].Current.Name != "NVIDIA GeForce RTX 4070 Ti SUPER" {
		t.Errorf("first mismatch = %+v", mismatches[0])
	}
	if mismatches[1].Device != "Vulkan2" || mismatches[1].Current.Name != "AMD Radeon(TM) Graphics" {
		t.Errorf("second mismatch = %+v", mismatches[1])
	}
}

// The real reorder (2026-11-25). Before: Packstring's GPU 2 was the 4070 and
// Vulkan2 named it. After (also a new boot, so every LUID changed): the 4070
// is GPU 1 and Vulkan1, and Vulkan2 is the iGPU. The "after" list is real
// b12721 --list-devices output from the same machine.
func TestCompareRealReorderAcrossReboot(t *testing.T) {
	before := Parse("Available devices:\n  Vulkan0: AMD Radeon RX 7900 XTX (24560 MiB, 23748 MiB free)\n  Vulkan1: AMD Radeon(TM) Graphics (48526 MiB, 46100 MiB free)\n  Vulkan2: NVIDIA GeForce RTX 4070 Ti SUPER (16061 MiB, 15293 MiB free)\n")
	after := Parse("Available devices:\n  Vulkan0: AMD Radeon RX 7900 XTX (24560 MiB, 18014 MiB free)\n  Vulkan1: NVIDIA GeForce RTX 4070 Ti SUPER (16061 MiB, 15293 MiB free)\n  Vulkan2: AMD Radeon(TM) Graphics (48526 MiB, 46100 MiB free)\n")
	gpusBefore := []gpu.GPU{
		{Index: 0, Name: "AMD Radeon RX 7900 XTX", Vendor: "amd", LUID: "luid_0x00000000_0x0001a001", TotalMiB: 24516},
		{Index: 1, Name: "AMD Radeon(TM) Graphics", Vendor: "amd", LUID: "luid_0x00000000_0x0001b002", TotalMiB: 485, Integrated: true},
		{Index: 2, Name: "NVIDIA GeForce RTX 4070 Ti SUPER", Vendor: "nvidia", LUID: "luid_0x00000000_0x0001c003", TotalMiB: 16061},
	}
	gpusAfter := []gpu.GPU{ // real Windows provider list after the change
		{Index: 0, Name: "AMD Radeon RX 7900 XTX", Vendor: "amd", LUID: "luid_0x00000000_0x0001a4a6", TotalMiB: 24516},
		{Index: 1, Name: "NVIDIA GeForce RTX 4070 Ti SUPER", Vendor: "nvidia", LUID: "luid_0x00000000_0xc33ed0b2", TotalMiB: 16061},
		{Index: 2, Name: "AMD Radeon(TM) Graphics", Vendor: "amd", LUID: "luid_0x00000000_0x0001eb60", TotalMiB: 485, Integrated: true},
	}
	byIndex := func(gs []gpu.GPU, i int) gpu.GPU {
		for _, g := range gs {
			if g.Index == i {
				return g
			}
		}
		t.Fatalf("no GPU %d", i)
		return gpu.GPU{}
	}
	// A model placed with --device Vulkan2 on the 4070, and one on Vulkan0.
	remembered := map[string]gpu.Identity{}
	for _, d := range Match(gpusBefore, before) {
		if d.Name == "Vulkan2" || d.Name == "Vulkan0" {
			remembered[d.Name] = gpu.IdentityOf(byIndex(gpusBefore, d.GPU))
		}
	}
	if remembered["Vulkan2"].Name != "NVIDIA GeForce RTX 4070 Ti SUPER" {
		t.Fatalf("before: Vulkan2 = %+v", remembered["Vulkan2"])
	}
	mapped := Match(gpusAfter, after)
	mismatches := Compare(gpusAfter, mapped, remembered)
	if len(mismatches) != 1 || mismatches[0].Device != "Vulkan2" || mismatches[0].Current.Name != "AMD Radeon(TM) Graphics" {
		t.Fatalf("mismatches = %+v, want only Vulkan2 -> iGPU (new LUIDs alone must not warn)", mismatches)
	}
	if name, ok := DeviceForIdentity(gpusAfter, mapped, mismatches[0].Expected); !ok || name != "Vulkan1" {
		t.Fatalf("fix target = %q, %v; want Vulkan1", name, ok)
	}
	// Nothing changed (same lists, new boot): no warnings at all.
	if again := Compare(gpusAfter, mapped, map[string]gpu.Identity{"Vulkan1": gpu.IdentityOf(gpusAfter[1])}); len(again) != 0 {
		t.Fatalf("unchanged mapping warned: %+v", again)
	}
}

func TestCacheSeparatesProbeContexts(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "llama-server.exe")
	if err := os.WriteFile(binary, []byte("build"), 0o600); err != nil {
		t.Fatal(err)
	}
	var guiCalls, serviceCalls int
	c := &Cache{}
	probe := func(calls *int, ds []Device) ListFunc {
		return func(context.Context, string, []string) ([]Device, error) {
			(*calls)++
			return ds, nil
		}
	}
	gui := []Device{{Name: "Vulkan0", Backend: "Vulkan", Description: "desktop"}}
	service := []Device{{Name: "Vulkan2", Backend: "Vulkan", Description: "service"}}
	if _, err := c.ListWith(context.Background(), binary, nil, "gui", -1, probe(&guiCalls, gui)); err != nil {
		t.Fatal(err)
	}
	if _, err := c.ListWith(context.Background(), binary, nil, "service", -1, probe(&serviceCalls, service)); err != nil {
		t.Fatal(err)
	}
	gotGUI, _ := c.ListWith(context.Background(), binary, nil, "gui", -1, probe(&guiCalls, gui))
	gotService, _ := c.ListWith(context.Background(), binary, nil, "service", -1, probe(&serviceCalls, service))
	if gotGUI[0].Description != "desktop" || gotService[0].Description != "service" {
		t.Fatalf("cache mixed contexts: gui=%+v service=%+v", gotGUI, gotService)
	}
	if guiCalls != 1 || serviceCalls != 1 {
		t.Fatalf("cache did not reuse each context: gui calls=%d service calls=%d", guiCalls, serviceCalls)
	}
}
