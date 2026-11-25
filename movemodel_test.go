package main

import (
	"testing"

	"github.com/packstring/packstring/internal/devices"
	"github.com/packstring/packstring/internal/gpu"
	"github.com/packstring/packstring/internal/library"
)

func TestPreferBuild(t *testing.T) {
	nv := gpu.GPU{Index: 0, Vendor: "nvidia"}
	amd := gpu.GPU{Index: 1, Vendor: "amd"}
	vk := BackendView{Backend: library.Backend{Path: "vk", Framework: "Vulkan"}, Checked: true, GPUs: []int{0, 1}}
	cuda := BackendView{Backend: library.Backend{Path: "cuda", Framework: "CUDA"}, Checked: true, GPUs: []int{0}}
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

func TestIsLMStudioVendorPath(t *testing.T) {
	if !isLMStudioVendorPath(`PATH=C:\Users\x\.lmstudio\extensions\backends\vendor\win-llama-cuda12-vendor-v2;${env.PATH}`) {
		t.Error("vendor PATH not recognised")
	}
	if isLMStudioVendorPath(`PATH=C:\tools;${env.PATH}`) || isLMStudioVendorPath("HSA_OVERRIDE=1") {
		t.Error("user env treated as LM Studio's")
	}
}
