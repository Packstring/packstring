package devices

import (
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
