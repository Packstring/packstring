package tune

import (
	"testing"

	"github.com/packstring/packstring/internal/gpu"
)

func TestEligibleBackends(t *testing.T) {
	nvidia := gpu.GPU{Vendor: "nvidia"}
	amd := gpu.GPU{Vendor: "amd"}
	if got := EligibleBackends([]gpu.GPU{nvidia}, []string{"CUDA", "Vulkan", "ROCm"}); len(got) != 2 || got[0] != "Vulkan" || got[1] != "CUDA" {
		t.Fatalf("NVIDIA backends = %v", got)
	}
	if got := EligibleBackends([]gpu.GPU{amd, nvidia}, []string{"CUDA", "ROCm", "Vulkan"}); len(got) != 1 || got[0] != "Vulkan" {
		t.Fatalf("mixed backends = %v", got)
	}
	if got := EligibleBackends([]gpu.GPU{amd}, []string{"HIP", "Vulkan"}); len(got) != 2 || got[1] != "ROCm" {
		t.Fatalf("AMD backends = %v", got)
	}
}

func TestPickBackendWinner(t *testing.T) {
	got, ok := PickBackendWinner([]BackendResult{
		{Backend: "CUDA", GenerationTokS: 80, PromptTokS: 200, QualityPass: false},
		{Backend: "Vulkan", GenerationTokS: 70, PromptTokS: 300, QualityPass: true},
		{Backend: "ROCm", GenerationTokS: 70, PromptTokS: 350, QualityPass: true},
	})
	if !ok || got.Backend != "ROCm" {
		t.Fatalf("winner = %+v, %v", got, ok)
	}
}

func TestFingerprintStateUnknownWithoutStoredFingerprint(t *testing.T) {
	now := Fingerprint{BuildTag: "b1", Backend: "Vulkan", GPUIdentities: []gpu.Identity{{Name: "GPU"}}}
	if got := CompareFingerprint(Fingerprint{}, now); got != FingerprintUnknown {
		t.Fatalf("state = %q, want unknown", got)
	}
	if got := CompareFingerprint(now, now); got != FingerprintCurrent {
		t.Fatalf("same fingerprint state = %q, want current", got)
	}
	changed := now
	changed.BuildTag = "b2"
	if got := CompareFingerprint(now, changed); got != FingerprintStale {
		t.Fatalf("changed fingerprint state = %q, want stale", got)
	}
}
