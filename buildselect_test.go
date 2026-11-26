package main

import (
	"testing"

	"github.com/packstring/packstring/internal/bench"
	"github.com/packstring/packstring/internal/gpu"
	"github.com/packstring/packstring/internal/library"
)

const inklingPath = `C:\Users\alice\models\unsloth\Inkling-2-Mini-GGUF\Inkling-2-Mini-UD-Q4_K_XL.gguf`

func TestSelectBuildUsesMeasuredROCmForAMD(t *testing.T) {
	rocm := testBuild(`C:\Users\alice\AppData\Local\Packstring\builds\b12631-rocm-10.0\llama-server.exe`, "ROCm", 0)
	vulkan := testBuild(`C:\Users\alice\AppData\Local\Packstring\builds\b12627-vulkan\llama-server.exe`, "Vulkan", 0)
	records := []bench.Record{
		{ModelPath: inklingPath, GPU: 0, BuildPath: rocm.Path, BuildFlavor: "llama-server", Preset: bench.PresetQuick, Settings: bench.Settings{}, PromptTokS: 1580.5, PromptStddev: 3.75, GenerationTokS: 49.99, GenerationStddev: 0.06},
		{ModelPath: inklingPath, GPU: 0, BuildPath: vulkan.Path, Preset: bench.PresetQuick, Settings: bench.Settings{}, PromptTokS: 758, PromptStddev: 2, GenerationTokS: 32.1, GenerationStddev: 0.2},
	}

	got, reason := selectBuild([]BackendView{vulkan, rocm}, records, inklingPath, gpu.GPU{Index: 0, Vendor: "amd"}, bench.PresetQuick, 0, true)
	if got == nil || got.Framework != "ROCm" {
		t.Fatalf("selected %+v; want ROCm", got)
	}
	if reason != "measured: ROCm 50.0 vs Vulkan 32.1 tok/s" {
		t.Fatalf("reason = %q", reason)
	}
}

func TestSelectBuildUsesMeasuredCUDAForNVIDIAWithCPULayers(t *testing.T) {
	cuda := testBuild(`C:\Users\alice\AppData\Local\Packstring\builds\b12627-cuda-12.4\llama-server.exe`, "CUDA", 2)
	vulkan := testBuild(`C:\Users\alice\AppData\Local\Packstring\builds\b12627-vulkan\llama-server.exe`, "Vulkan", 2)
	records := []bench.Record{
		{ModelPath: inklingPath, GPU: 2, BuildPath: cuda.Path, BuildFlavor: "llama-server", Preset: bench.PresetQuick, Settings: bench.Settings{CPUMoE: 3}, PromptTokS: 934, GenerationTokS: 52.8, GenerationStddev: 0.4},
		{ModelPath: inklingPath, GPU: 2, BuildPath: vulkan.Path, Preset: bench.PresetQuick, Settings: bench.Settings{CPUMoE: 3}, PromptTokS: 219, GenerationTokS: 20.9, GenerationStddev: 0.3},
	}

	got, reason := selectBuild([]BackendView{vulkan, cuda}, records, inklingPath, gpu.GPU{Index: 2, Vendor: "nvidia"}, bench.PresetQuick, 3, true)
	if got == nil || got.Framework != "CUDA" {
		t.Fatalf("selected %+v; want CUDA", got)
	}
	if reason != "measured: CUDA 52.8 vs Vulkan 20.9 tok/s" {
		t.Fatalf("reason = %q", reason)
	}
}

func TestSelectBuildWithoutRecordsUsesRules(t *testing.T) {
	cuda := testBuild("cuda", "CUDA", 2)
	vulkan := testBuild("vulkan", "Vulkan", 2)
	got, reason := selectBuild([]BackendView{vulkan, cuda}, nil, inklingPath, gpu.GPU{Index: 2, Vendor: "nvidia"}, bench.PresetQuick, 3, true)
	if got == nil || got.Framework != "CUDA" || reason != "rule: CUDA for NVIDIA" {
		t.Fatalf("selected %+v for %q; want CUDA and fixed rule", got, reason)
	}

	got, reason = selectBuild([]BackendView{vulkan, cuda}, []bench.Record{{ModelPath: inklingPath, GPU: 2, BuildPath: cuda.Path, Preset: bench.PresetQuick, Settings: bench.Settings{CPUMoE: 3}, GenerationTokS: 52.8}}, inklingPath, gpu.GPU{Index: 2, Vendor: "nvidia"}, bench.PresetQuick, 3, false)
	if got == nil || got.Framework != "CUDA" || reason != "rule: CUDA for NVIDIA" {
		t.Fatalf("benchmark-disabled selection = %+v for %q; want fixed rule", got, reason)
	}
}

func TestSelectBuildForIntelPrefersVulkanOverSYCL(t *testing.T) {
	vulkan := testBuild("vulkan", "Vulkan", 2)
	sycl := testBuild("sycl", "SYCL", 2)
	got, reason := selectBuild([]BackendView{sycl, vulkan}, nil, inklingPath, gpu.GPU{Index: 2, Vendor: "intel"}, bench.PresetQuick, 0, true)
	if got == nil || got.Framework != "Vulkan" || reason != "rule: Vulkan for Intel" {
		t.Fatalf("selected %+v for %q; want Vulkan for Intel", got, reason)
	}
}

func TestSelectBuildUsesPromptAsTieBreakWithinGenerationStddev(t *testing.T) {
	first := testBuild(`C:\builds\first\llama-server.exe`, "ROCm", 0)
	second := testBuild(`C:\builds\second\llama-server.exe`, "Vulkan", 0)
	records := []bench.Record{
		{ModelPath: inklingPath, GPU: 0, BuildPath: first.Path, Preset: bench.PresetQuick, PromptTokS: 100, PromptStddev: 1, GenerationTokS: 50, GenerationStddev: 1},
		{ModelPath: inklingPath, GPU: 0, BuildPath: second.Path, Preset: bench.PresetQuick, PromptTokS: 110, PromptStddev: 1, GenerationTokS: 50.5, GenerationStddev: 1},
	}

	got, reason := selectBuild([]BackendView{first, second}, records, inklingPath, gpu.GPU{Index: 0, Vendor: "amd"}, bench.PresetQuick, 0, true)
	if got == nil || got.Path != second.Path {
		t.Fatalf("selected %+v; want prompt tie-break build", got)
	}
	if reason != "measured: Vulkan 50.5 vs ROCm 50.0 tok/s" {
		t.Fatalf("reason = %q", reason)
	}
}

func testBuild(path, framework string, gpuIndex int) BackendView {
	return BackendView{Backend: library.Backend{Path: path, Framework: framework}, Checked: true, GPUs: []int{gpuIndex}}
}

// GPU numbers moved on this machine (the 4070 Ti SUPER was GPU 2 when
// benchmarked, GPU 1 later); records are matched by GPU name.
func TestSelectBuildMatchesGPUByName(t *testing.T) {
	cuda := testBuild(`C:\Users\alice\AppData\Local\Packstring\builds\b12627-cuda-12.4\llama-server.exe`, "CUDA", 1)
	vulkan := testBuild(`C:\Users\alice\AppData\Local\Packstring\builds\b12627-vulkan\llama-server.exe`, "Vulkan", 1)
	name := "NVIDIA GeForce RTX 4070 Ti SUPER"
	records := []bench.Record{
		{ModelPath: inklingPath, GPU: 2, GPUName: name, BuildPath: cuda.Path, Preset: bench.PresetQuick, Settings: bench.Settings{CPUMoE: 3}, GenerationTokS: 52.5, GenerationStddev: 0.8},
		{ModelPath: inklingPath, GPU: 2, GPUName: name, BuildPath: vulkan.Path, Preset: bench.PresetQuick, Settings: bench.Settings{CPUMoE: 3}, GenerationTokS: 21.0, GenerationStddev: 0.3},
	}
	g := gpu.GPU{Index: 1, Name: name, Vendor: "nvidia"}
	if got, reason := selectBuild([]BackendView{vulkan, cuda}, records, inklingPath, g, bench.PresetQuick, 3, true); got == nil || got.Framework != "CUDA" || reason != "measured: CUDA 52.5 vs Vulkan 21.0 tok/s" {
		t.Fatalf("selected %+v for %q", got, reason)
	}
	// The integrated GPU, now GPU 2, must not inherit the 4070's records.
	igpu := gpu.GPU{Index: 2, Name: "AMD Radeon(TM) Graphics", Vendor: "amd"}
	vk2 := testBuild(vulkan.Path, "Vulkan", 2)
	cu2 := testBuild(cuda.Path, "CUDA", 2)
	if _, reason := selectBuild([]BackendView{vk2, cu2}, records, inklingPath, igpu, bench.PresetQuick, 3, true); reason == "" || reason[:5] != "rule:" {
		t.Fatalf("iGPU used the 4070's records: %q", reason)
	}
}

// Measurements pick the backend; the newest installed build of it is used.
func TestSelectBuildUsesNewestBuildOfMeasuredBackend(t *testing.T) {
	oldROCm := testBuild(`C:\Users\alice\AppData\Local\Packstring\builds\b12631-rocm-10.0\llama-server.exe`, "ROCm", 0)
	oldROCm.Version = "b12631"
	newROCm := testBuild(`C:\Users\alice\AppData\Local\Packstring\builds\b12721-rocm-10.0\llama-server.exe`, "ROCm", 0)
	newROCm.Version = "b12721"
	vulkan := testBuild(`C:\Users\alice\AppData\Local\Packstring\builds\b12627-vulkan\llama-server.exe`, "Vulkan", 0)
	records := []bench.Record{
		{ModelPath: inklingPath, GPU: 0, BuildPath: oldROCm.Path, Preset: bench.PresetQuick, GenerationTokS: 50.0, GenerationStddev: 0.1},
		{ModelPath: inklingPath, GPU: 0, BuildPath: vulkan.Path, Preset: bench.PresetQuick, GenerationTokS: 32.1, GenerationStddev: 0.3},
	}
	got, reason := selectBuild([]BackendView{vulkan, oldROCm, newROCm}, records, inklingPath, gpu.GPU{Index: 0, Vendor: "amd"}, bench.PresetQuick, 0, true)
	if got == nil || got.Path != newROCm.Path || reason != "measured: ROCm 50.0 vs Vulkan 32.1 tok/s (using the newest ROCm build, b12721)" {
		t.Fatalf("selected %+v for %q", got, reason)
	}
}

// One measured backend hasn't been compared with anything: keep the rule.
func TestSelectBuildNeedsTwoMeasuredBackends(t *testing.T) {
	rocm := testBuild(`C:\x\b12631-rocm-10.0\llama-server.exe`, "ROCm", 0)
	vulkan := testBuild(`C:\x\b12627-vulkan\llama-server.exe`, "Vulkan", 0)
	records := []bench.Record{{ModelPath: inklingPath, GPU: 0, BuildPath: vulkan.Path, Preset: bench.PresetQuick, GenerationTokS: 32.1}}
	got, reason := selectBuild([]BackendView{vulkan, rocm}, records, inklingPath, gpu.GPU{Index: 0, Vendor: "amd"}, bench.PresetQuick, 0, true)
	if got == nil || got.Framework != "ROCm" || reason[:5] != "rule:" {
		t.Fatalf("selected %+v for %q; want the ROCm rule", got, reason)
	}
}
