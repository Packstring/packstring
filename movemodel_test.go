package main

import (
	"slices"
	"testing"

	"github.com/packstring/packstring/internal/devices"
	"github.com/packstring/packstring/internal/gpu"
	"github.com/packstring/packstring/internal/library"
)

func TestPreferBuild(t *testing.T) {
	nv := gpu.GPU{Index: 0, Vendor: "nvidia"}
	amd := gpu.GPU{Index: 1, Vendor: "amd"}
	intel := gpu.GPU{Index: 2, Vendor: "intel"}
	vk := BackendView{Backend: library.Backend{Path: "vk", Framework: "Vulkan"}, Checked: true, GPUs: []int{0, 1}}
	cuda := BackendView{Backend: library.Backend{Path: "cuda", Framework: "CUDA"}, Checked: true, GPUs: []int{0}}
	sycl := BackendView{Backend: library.Backend{Path: "sycl", Framework: "SYCL"}, Checked: true, GPUs: []int{2}}
	vkIntel := BackendView{Backend: library.Backend{Path: "vk-intel", Framework: "Vulkan"}, Checked: true, GPUs: []int{2}}
	broken := BackendView{Backend: library.Backend{Path: "bad", Framework: "CUDA"}, Checked: true, Error: "DLL missing", GPUs: []int{0}}
	views := []BackendView{broken, vk, cuda}

	if b := preferBuild(views, nv); b == nil || b.Path != "cuda" {
		t.Errorf("NVIDIA got %+v, want the working CUDA build", b)
	}
	if b := preferBuild(views, amd); b == nil || b.Path != "vk" {
		t.Errorf("AMD got %+v, want Vulkan", b)
	}
	if b := preferBuild([]BackendView{cuda}, amd); b != nil {
		t.Errorf("AMD with only CUDA got %+v, want none", b)
	}
	if b := preferBuild([]BackendView{sycl, vkIntel}, intel); b == nil || b.Path != "vk-intel" {
		t.Errorf("Intel got %+v, want Vulkan before SYCL", b)
	}
}

func TestPreferBuildForSplitUsesBuildSeeingBothGPUs(t *testing.T) {
	nv := gpu.GPU{Index: 0, Vendor: "nvidia"}
	amd := gpu.GPU{Index: 1, Vendor: "amd"}
	views := []BackendView{
		{Backend: library.Backend{Path: "cuda", Framework: "CUDA"}, Checked: true, GPUs: []int{0}},
		{Backend: library.Backend{Path: "vk", Framework: "Vulkan"}, Checked: true, GPUs: []int{0, 1}},
	}
	if b := preferBuildFor(views, []gpu.GPU{nv, amd}); b == nil || b.Path != "vk" {
		t.Errorf("split got %+v, want the Vulkan build", b)
	}
}

func TestDeviceOn(t *testing.T) {
	ms := []devices.Mapped{
		{Device: devices.Device{Name: "CUDA0", Backend: "CUDA"}, GPU: 0},
		{Device: devices.Device{Name: "Vulkan2", Backend: "Vulkan"}, GPU: 0},
	}
	if got := deviceOn(ms, 0, "Vulkan"); got != "Vulkan2" {
		t.Errorf("got %s, want the same backend as before", got)
	}
	if got := deviceOn(ms, 0, ""); got != "CUDA0" {
		t.Errorf("got %s", got)
	}
}

func TestSplitDeviceNamesFollowListingContext(t *testing.T) {
	gpus := []gpu.GPU{
		{Index: 0, Name: "NVIDIA GeForce RTX 4070 Ti SUPER", Vendor: "nvidia"},
		{Index: 1, Name: "AMD Radeon RX 7900 XTX", Vendor: "amd"},
		{Index: 2, Name: "AMD Radeon(TM) Graphics", Vendor: "amd", Integrated: true},
	}
	desktop := devices.Parse("  Vulkan0: AMD Radeon RX 7900 XTX (24560 MiB, 21238 MiB free)\n  Vulkan1: NVIDIA GeForce RTX 4070 Ti SUPER (16061 MiB, 15293 MiB free)\n  Vulkan2: AMD Radeon(TM) Graphics (48526 MiB, 46100 MiB free)\n")
	service := devices.Parse("  Vulkan0: NVIDIA GeForce RTX 4070 Ti SUPER (16061 MiB, 15293 MiB free)\n  Vulkan1: AMD Radeon(TM) Graphics (48526 MiB, 46100 MiB free)\n  Vulkan2: AMD Radeon RX 7900 XTX (24560 MiB, 21238 MiB free)\n")
	wantGPUOrder := []int{1, 0} // 7900 XTX, then 4070
	if got := deviceNamesFor(devices.Match(gpus, service), wantGPUOrder, "Vulkan"); !slices.Equal(got, []string{"Vulkan2", "Vulkan0"}) {
		t.Fatalf("service names = %v, want Vulkan2,Vulkan0", got)
	}
	if got := deviceNamesFor(devices.Match(gpus, desktop), wantGPUOrder, "Vulkan"); !slices.Equal(got, []string{"Vulkan0", "Vulkan1"}) {
		t.Fatalf("desktop names = %v, want Vulkan0,Vulkan1", got)
	}
}

func TestIsLMStudioVendorPath(t *testing.T) {
	if !isLMStudioVendorPath(`PATH=C:\Users\x\.lmstudio\extensions\backends\vendor\win-llama-cuda12-vendor-v2;${env.PATH}`) {
		t.Error("vendor PATH not recognised")
	}
	if isLMStudioVendorPath(`PATH=C:\tools;${env.PATH}`) || isLMStudioVendorPath("HSA_OVERRIDE=1") {
		t.Error("user env treated as LM Studio's")
	}
}
