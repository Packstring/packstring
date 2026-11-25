package placement

import (
	"testing"
	"time"

	"github.com/packstring/packstring/internal/bench"
)

func TestRecommendInklingUsesCPUExpertsOn4070(t *testing.T) {
	// Real figures from the dev machine: Inkling-2-Mini estimates 17,078 MiB at
	// 8K context; the 4070 Ti SUPER has 16,061 MiB with 16,056 free. Measured:
	// 2 CPU expert layers spilled into shared memory, 3 ran at 52.8 tok/s.
	const inklingNeed = 17_078
	in := Input{
		GPUs: []GPUState{
			{Index: 0, Name: "RX 7900 XTX", TotalMiB: 24 * 1024, FreeMiB: 24 * 1024},
			{Index: 2, Name: "RTX 4070 Ti SUPER", TotalMiB: 16_061, FreeMiB: 16_056},
		},
		BaseContext: 8192, ExpertLayers: 24, ExpertMiB: 627,
		Benchmarks: []bench.Record{
			{GPU: 0, GenerationTokS: 50, BuildPath: "rocm", Date: time.Unix(1, 0)},
			{GPU: 2, GenerationTokS: 52.8, BuildPath: "cuda", Settings: bench.Settings{CPUMoE: 3}, Date: time.Unix(2, 0)},
		},
		Need: func(_ int, gpus, split []int) []int {
			if len(gpus) == 1 {
				return []int{inklingNeed}
			}
			return []int{inklingNeed * split[0] / 100, inklingNeed * split[1] / 100}
		},
	}
	got := Recommend(in)
	if len(got) == 0 {
		t.Fatal("Recommend returned no options")
	}
	var on7900, on4070 *Recommendation
	for i := range got {
		r := &got[i]
		if len(r.GPUs) != 1 {
			continue
		}
		switch r.GPUs[0] {
		case 0:
			on7900 = r
		case 2:
			on4070 = r
		}
	}
	if on7900 == nil || on7900.CPUExpertLayers != 0 || on7900.Confidence != "measured" {
		t.Fatalf("7900 recommendation = %+v", on7900)
	}
	if on4070 == nil || on4070.CPUExpertLayers != 3 || on4070.Confidence != "measured" || on4070.GenerationTokS != 52.8 {
		t.Fatalf("4070 recommendation = %+v", on4070)
	}
}

func TestRecommendReportsLoadedModelsToDisplace(t *testing.T) {
	in := Input{
		GPUs:        []GPUState{{Index: 0, TotalMiB: 16 * 1024, FreeMiB: 4 * 1024}},
		BaseContext: 8192,
		Loaded:      []LoadedModel{{ID: "small", GPU: 0, SizeMiB: 8 * 1024}, {ID: "tiny", GPU: 0, SizeMiB: 2 * 1024}},
		Need:        func(_ int, _, _ []int) []int { return []int{11 * 1024} },
	}
	got := Recommend(in)
	if len(got) == 0 || len(got[0].Unload) != 1 || got[0].Unload[0] != "small" {
		t.Fatalf("recommendation = %+v", got)
	}
	if got[0].Confidence != "estimated" {
		t.Fatalf("confidence = %q, want estimated", got[0].Confidence)
	}
}

func TestRecommendDenseModelFitsBothGPUs(t *testing.T) {
	in := Input{
		GPUs:        []GPUState{{Index: 0, TotalMiB: 24 * 1024, FreeMiB: 20 * 1024}, {Index: 2, TotalMiB: 16 * 1024, FreeMiB: 14 * 1024}},
		BaseContext: 8192,
		Need: func(_ int, gpus, _ []int) []int {
			if len(gpus) == 1 {
				return []int{7 * 1024}
			}
			return []int{4 * 1024, 3 * 1024}
		},
	}
	got := Recommend(in)
	if len(got) < 2 {
		t.Fatalf("got %d recommendations, want both GPUs", len(got))
	}
	seen := map[int]bool{}
	for _, r := range got {
		if len(r.GPUs) == 1 {
			seen[r.GPUs[0]] = true
		}
	}
	if !seen[0] || !seen[2] {
		t.Fatalf("single-GPU recommendations = %v", seen)
	}
}

// Unloading a model split across both GPUs frees its VRAM on each of them.
func TestUnloadCountsEveryRowOfASplitModel(t *testing.T) {
	in := Input{
		GPUs: []GPUState{{Index: 0, TotalMiB: 24_516, FreeMiB: 1_000}, {Index: 1, TotalMiB: 16_061, FreeMiB: 16_000}},
		Loaded: []LoadedModel{
			{ID: "big-split", GPU: 0, SizeMiB: 9_000},
			{ID: "big-split", GPU: 1, SizeMiB: 7_000},
		},
	}
	unload, freed, ok := unloadFor(in, []int{0}, []int{6_000})
	if !ok || len(unload) != 1 || unload[0] != "big-split" || freed != 16_000 {
		t.Fatalf("unloadFor = %v, %d MiB, %v; want big-split freeing 16000 MiB", unload, freed, ok)
	}
}
