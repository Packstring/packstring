package placement

import (
	"sort"
	"strconv"
	"strings"

	"github.com/packstring/packstring/internal/bench"
	"github.com/packstring/packstring/internal/capacity"
)

// GPUState is the live memory state used while choosing a placement.
type GPUState struct {
	Index    int    `json:"index"`
	Name     string `json:"name"`
	TotalMiB int    `json:"totalMiB"`
	FreeMiB  int    `json:"freeMiB"`
}

// LoadedModel is one model's reservation on one GPU. A split model has one
// row per GPU, which lets the chooser free it everywhere with one action.
type LoadedModel struct {
	ID      string `json:"id"`
	GPU     int    `json:"gpu"`
	SizeMiB int    `json:"sizeMiB"`
}

// NeedFunc returns corrected VRAM needs in the same order as gpuIDs. Keeping
// estimation outside this package makes the ranking function deterministic and
// table-testable without reading a GGUF file. MoE reduction is applied here
// from ExpertMiB, so the callback always describes all experts on the GPU.
type NeedFunc func(context int, gpuIDs, split []int) []int

// Input is all of the changing state needed to rank placements.
type Input struct {
	GPUs       []GPUState
	Loaded     []LoadedModel
	Benchmarks []bench.Record
	// CalibratedGPUs marks model/GPU pairs with a saved VRAM measurement. It
	// can make a recommendation measured even when no tok/s benchmark exists.
	CalibratedGPUs map[int]bool

	BaseContext  int
	MaxContext   int
	Need         NeedFunc
	ExpertLayers int
	ExpertMiB    int
}

// GPUNeed is the recommendation's corrected need for one GPU.
type GPUNeed struct {
	GPU     int `json:"gpu"`
	NeedMiB int `json:"needMiB"`
}

// Recommendation is one complete, ready-to-copy placement. Build selection is
// deliberately left to the caller; BuildPath and BuildLabel are filled in by
// ModelsService using its existing preferBuild policy.
type Recommendation struct {
	GPUs               []int     `json:"gpus"`
	Context            int       `json:"context"`
	Split              []int     `json:"split"`
	CPUExpertLayers    int       `json:"cpuExpertLayers"`
	Needs              []GPUNeed `json:"needs"`
	PromptTokS         float64   `json:"promptTokS"`
	GenerationTokS     float64   `json:"generationTokS"`
	BenchmarkBuildPath string    `json:"benchmarkBuildPath"`
	Unload             []string  `json:"unload"`
	Confidence         string    `json:"confidence"` // measured | estimated | untested
	BuildPath          string    `json:"buildPath"`
	BuildLabel         string    `json:"buildLabel"`

	// These fields are ranking-only and intentionally not serialized.
	unloadMiB int
}

// Recommend returns feasible placements, best first. It never mutates loaded
// state: Unload only describes what an explicit later load may displace.
func Recommend(in Input) []Recommendation {
	if in.Need == nil || len(in.GPUs) == 0 {
		return nil
	}
	contexts := recommendationContexts(in.BaseContext, in.MaxContext)
	var out []Recommendation
	for i, g := range in.GPUs {
		out = append(out, candidatesFor(in, contexts, []int{g.Index}, []int{100})...)
		for j := i + 1; j < len(in.GPUs); j++ {
			other := in.GPUs[j]
			for _, split := range splitCandidates(g, other) {
				out = append(out, candidatesFor(in, contexts, []int{g.Index, other.Index}, split)...)
			}
		}
	}

	sort.SliceStable(out, func(i, j int) bool { return better(out[i], out[j]) })
	if len(out) > 8 {
		out = out[:8]
	}
	return out
}

func candidatesFor(in Input, contexts, gpus, split []int) []Recommendation {
	var out []Recommendation
	maxExperts := in.ExpertLayers
	if maxExperts < 0 {
		maxExperts = 0
	}
	for _, context := range contexts {
		for _, cpu := range intRange(maxExperts) {
			needs := append([]int(nil), in.Need(context, gpus, split)...)
			if len(needs) != len(gpus) {
				continue
			}
			for i := range needs {
				removed := cpu * in.ExpertMiB
				if len(split) > 1 && i < len(split) {
					removed = removed * split[i] / max(sumInts(split), 1)
				} else if len(needs) > 1 {
					removed /= len(needs) // no explicit split: share it across the GPUs
				}
				needs[i] = max(needs[i]-removed, 0)
			}
			unload, unloadMiB, ok := unloadFor(in, gpus, needs)
			if !ok {
				continue
			}
			option := Recommendation{GPUs: append([]int(nil), gpus...), Context: context,
				Split: append([]int(nil), split...), CPUExpertLayers: cpu, Unload: unload, unloadMiB: unloadMiB}
			for i, gpu := range gpus {
				option.Needs = append(option.Needs, GPUNeed{GPU: gpu, NeedMiB: needs[i]})
			}
			option.confidence(in, gpus, cpu)
			if r, ok := bestBenchmark(in.Benchmarks, in.GPUs, gpus, cpu); ok {
				option.PromptTokS, option.GenerationTokS, option.BenchmarkBuildPath = r.PromptTokS, r.GenerationTokS, r.BuildPath
			}
			out = append(out, option)
			// More CPU layers are alternatives, not a second copy of the
			// same GPU placement once the first fitting count is found.
			break
		}
	}
	return out
}

func (r *Recommendation) confidence(in Input, gpus []int, cpu int) {
	if len(gpus) == 1 {
		if in.CalibratedGPUs[gpus[0]] {
			r.Confidence = "measured"
			return
		}
		if _, ok := bestBenchmark(in.Benchmarks, in.GPUs, gpus, cpu); ok {
			r.Confidence = "measured"
			return
		}
	}
	// A split placement has no single-GPU benchmark to validate its tensor
	// split. It is still useful when the corrected GGUF estimate fits.
	if len(gpus) > 1 {
		r.Confidence = "untested"
	} else {
		r.Confidence = "estimated"
	}
}

func bestBenchmark(records []bench.Record, states []GPUState, gpus []int, cpu int) (bench.Record, bool) {
	if len(gpus) != 1 {
		return bench.Record{}, false
	}
	var best bench.Record
	found := false
	for _, r := range records {
		// Split runs (two GPUs at once) aren't single-GPU measurements.
		if r.SplitRatio != "" || !sameGPU(r, states, gpus[0]) || r.Settings.CPUMoE != cpu || r.GenerationTokS <= 0 {
			continue
		}
		if !found || r.GenerationTokS > best.GenerationTokS ||
			(r.GenerationTokS == best.GenerationTokS && r.Date.After(best.Date)) {
			best, found = r, true
		}
	}
	return best, found
}

func unloadFor(in Input, gpus []int, needs []int) ([]string, int, bool) {
	available := map[int]int{}
	deficit := map[int]int{}
	for i, id := range gpus {
		g, ok := gpuByIndex(in.GPUs, id)
		if !ok || g.TotalMiB <= capacity.HeadroomMiB || needs[i] <= 0 {
			return nil, 0, false
		}
		available[id] = max(g.FreeMiB, 0)
		// Match the existing fit badge: a placement that fits in current
		// free VRAM gets a small runtime margin; a placement requiring an
		// unload must stay inside the more conservative model pool.
		limit := g.TotalMiB - capacity.HeadroomMiB
		if needs[i] <= available[id]-fitMargin(needs[i]) {
			limit = g.TotalMiB - fitMargin(needs[i])
		}
		if needs[i] > limit {
			return nil, 0, false
		}
		deficit[id] = max(needs[i]-available[id], 0)
	}
	selected := map[string]bool{}
	var unload []string
	totalFreed := 0
	for hasDeficit(deficit) {
		bestID, bestBenefit := "", 0
		for _, model := range in.Loaded {
			if selected[model.ID] || model.ID == "" || model.SizeMiB <= 0 {
				continue
			}
			benefit := min(model.SizeMiB, deficit[model.GPU])
			if benefit > bestBenefit || (benefit == bestBenefit && benefit > 0 && model.ID < bestID) {
				bestID, bestBenefit = model.ID, benefit
			}
		}
		if bestBenefit == 0 {
			return nil, 0, false
		}
		selected[bestID] = true
		unload = append(unload, bestID)
		// A split model has a row per GPU and unloads from all of them.
		for _, model := range in.Loaded {
			if model.ID != bestID {
				continue
			}
			totalFreed += model.SizeMiB
			available[model.GPU] += model.SizeMiB
			deficit[model.GPU] = max(deficit[model.GPU]-model.SizeMiB, 0)
		}
	}
	return unload, totalFreed, true
}

func better(a, b Recommendation) bool {
	confidence := map[string]int{"measured": 0, "estimated": 1, "untested": 2}
	if confidence[a.Confidence] != confidence[b.Confidence] {
		return confidence[a.Confidence] < confidence[b.Confidence]
	}
	if a.GenerationTokS != b.GenerationTokS {
		return a.GenerationTokS > b.GenerationTokS
	}
	if len(a.Unload) != len(b.Unload) {
		return len(a.Unload) < len(b.Unload)
	}
	if a.CPUExpertLayers != b.CPUExpertLayers {
		return a.CPUExpertLayers < b.CPUExpertLayers
	}
	if a.Context != b.Context {
		return a.Context > b.Context
	}
	if a.unloadMiB != b.unloadMiB {
		return a.unloadMiB < b.unloadMiB
	}
	return strings.Join(intStrings(a.GPUs), ",") < strings.Join(intStrings(b.GPUs), ",")
}

func recommendationContexts(base, maxContext int) []int {
	if base <= 0 {
		base = 8192
	}
	if maxContext > 0 && base > maxContext {
		base = maxContext
	}
	out := []int{base}
	for c := base / 2; c >= 2048; c /= 2 {
		if !containsInt(out, c) {
			out = append(out, c)
		}
	}
	return out
}

func splitCandidates(a, b GPUState) [][]int {
	seen := map[int]bool{}
	var out [][]int
	add := func(first int) {
		first = min(max(first, 5), 95)
		first -= first % 5
		if first < 5 || seen[first] {
			return
		}
		seen[first] = true
		out = append(out, []int{first, 100 - first})
	}
	add(int(float64(a.TotalMiB) / float64(max(a.TotalMiB+b.TotalMiB, 1)) * 100))
	for n := 5; n <= 95; n += 5 {
		add(n)
	}
	return out
}

func gpuByIndex(gpus []GPUState, index int) (GPUState, bool) {
	for _, g := range gpus {
		if g.Index == index {
			return g, true
		}
	}
	return GPUState{}, false
}

func hasDeficit(deficit map[int]int) bool {
	for _, n := range deficit {
		if n > 0 {
			return true
		}
	}
	return false
}

func intRange(maximum int) []int {
	out := make([]int, maximum+1)
	for i := range out {
		out[i] = i
	}
	return out
}

func sumInts(values []int) int {
	total := 0
	for _, value := range values {
		total += value
	}
	return total
}

func containsInt(xs []int, want int) bool {
	for _, x := range xs {
		if x == want {
			return true
		}
	}
	return false
}

func intStrings(xs []int) []string {
	out := make([]string, len(xs))
	for i, x := range xs {
		out[i] = strconv.Itoa(x)
	}
	return out
}

// sameGPU matches a benchmark record to a GPU by name: Packstring's GPU
// numbers can change between runs (the 4070 Ti SUPER was GPU 2 when
// benchmarked and GPU 1 later on the dev machine). Unnamed records fall back
// to the number.
func sameGPU(r bench.Record, states []GPUState, index int) bool {
	if g, ok := gpuByIndex(states, index); ok && r.GPUName != "" && g.Name != "" {
		return strings.EqualFold(strings.TrimSpace(r.GPUName), strings.TrimSpace(g.Name))
	}
	return r.GPU == index
}

// fitMargin is the VRAM kept free beside a recommended placement: at least
// 256 MiB, and 5% of the need. Estimates run low (Inkling-2-Mini measured
// 18.6 GiB against 17.4 estimated), and on NVIDIA under Windows going over
// doesn't fail, it spills into shared memory and runs ~3x slower (Inkling on
// a 4070 Ti SUPER with 2 CPU expert layers: 17.7 tok/s; with 3: 53).
func fitMargin(needMiB int) int { return max(256, needMiB/20) }
