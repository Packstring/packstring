package main

import (
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/packstring/packstring/internal/bench"
	"github.com/packstring/packstring/internal/gpu"
)

// selectBuild chooses a usable build for one GPU. Benchmark records are only
// compared when they describe the same model and benchmark settings.
func selectBuild(views []BackendView, records []bench.Record, modelPath string, g gpu.GPU, preset string, cpuMoE int, useBenchmarks bool) (*BackendView, string) {
	usable := make([]BackendView, 0, len(views))
	for _, b := range views {
		if b.Checked && b.Error == "" && slices.Contains(b.GPUs, g.Index) {
			usable = append(usable, b)
		}
	}
	if len(usable) == 0 {
		return nil, ""
	}

	// Measurements decide the backend (ROCm vs Vulkan vs CUDA), not the exact
	// build: within the winning backend the newest installed build is used,
	// so installing b12721 doesn't leave a model on a measured b12631. A
	// record's build may no longer be installed; its folder still names the
	// backend. At least two backends must be measured, or one measured build
	// would override the rule without having been compared with anything.
	type measured struct {
		framework string
		record    bench.Record
	}
	var best []measured
	if useBenchmarks && modelPath != "" {
		byFramework := map[string]bench.Record{}
		for _, r := range records {
			// Split runs (two GPUs at once) aren't single-GPU measurements.
			if r.SplitRatio != "" || !buildSelectSamePath(r.ModelPath, modelPath) || !sameGPU(r, g) || r.Preset != preset || r.Settings.CPUMoE != cpuMoE {
				continue
			}
			fw := recordFramework(r, usable)
			if fw == "" || !slices.ContainsFunc(usable, func(b BackendView) bool { return strings.EqualFold(buildFramework(b), fw) }) {
				continue // that backend can't run here any more
			}
			if cur, ok := byFramework[strings.ToLower(fw)]; !ok || measuredRecordBetter(r, cur) {
				byFramework[strings.ToLower(fw)] = r
			}
		}
		for _, r := range byFramework {
			best = append(best, measured{framework: recordFramework(r, usable), record: r})
		}
	}
	if len(best) >= 2 {
		// "Better" treats results within each other's stddev as equal, which
		// isn't transitive, so it can't drive a sort: list by generation speed
		// and pick the winner with one pass.
		sort.SliceStable(best, func(i, j int) bool { return best[i].record.GenerationTokS > best[j].record.GenerationTokS })
		for i := 1; i < len(best); i++ {
			if measuredRecordBetter(best[i].record, best[0].record) {
				best[0], best[i] = best[i], best[0]
			}
		}
		parts := make([]string, 0, len(best))
		for _, m := range best {
			parts = append(parts, fmt.Sprintf("%s %.1f", m.framework, m.record.GenerationTokS))
		}
		pick := newestOfFramework(usable, best[0].framework)
		reason := "measured: " + strings.Join(parts, " vs ") + " tok/s"
		if pick != nil && !sameBuild(pick.Path, best[0].record.BuildPath) {
			reason += fmt.Sprintf(" (using the newest %s build, %s)", best[0].framework, pick.Version)
		}
		return pick, reason
	}

	return ruleBuild(usable, g)
}

// sameGPU matches a record to a GPU by name: Packstring's GPU numbers can
// change between runs (the 4070 Ti SUPER was GPU 2 when benchmarked and GPU
// 1 later on this machine). Records without a name fall back to the number.
func sameGPU(r bench.Record, g gpu.GPU) bool {
	if r.GPUName != "" && g.Name != "" {
		return strings.EqualFold(strings.TrimSpace(r.GPUName), strings.TrimSpace(g.Name))
	}
	return r.GPU == g.Index
}

// recordFramework names a record's backend: from the installed build it ran
// on, else from its build folder ("b12627-vulkan" -> Vulkan).
func recordFramework(r bench.Record, usable []BackendView) string {
	if b := findBuild(usable, r.BuildPath); b != nil {
		return buildFramework(*b)
	}
	_, flavor := buildIdentity(r.BuildPath, "")
	switch f := strings.ToLower(flavor); {
	case strings.HasPrefix(f, "cuda"):
		return "CUDA"
	case strings.HasPrefix(f, "rocm"), strings.HasPrefix(f, "hip"):
		return "ROCm"
	case strings.HasPrefix(f, "vulkan"):
		return "Vulkan"
	case strings.HasPrefix(f, "sycl"):
		return "SYCL"
	}
	return ""
}

// newestOfFramework returns the usable build of that backend with the
// highest llama.cpp build number (b12721 over b12631), keeping list order
// for ties.
func newestOfFramework(usable []BackendView, framework string) *BackendView {
	var pick *BackendView
	for i := range usable {
		if !strings.EqualFold(buildFramework(usable[i]), framework) {
			continue
		}
		if pick == nil || buildNumber(usable[i].Version) > buildNumber(pick.Version) {
			pick = &usable[i]
		}
	}
	return pick
}

func buildNumber(v string) int {
	n, _ := strconv.Atoi(strings.TrimPrefix(strings.ToLower(v), "b"))
	return n
}

func (m *ModelsService) selectBuildForGPUs(views []BackendView, modelPath string, gpus []gpu.GPU, preset string, cpuMoE int) (*BackendView, string) {
	if len(gpus) == 0 {
		return nil, ""
	}
	records := m.benchmarkRecords(modelPath)
	var usable []BackendView
	for _, b := range views {
		if !b.Checked || b.Error != "" || slices.ContainsFunc(gpus, func(g gpu.GPU) bool { return !slices.Contains(b.GPUs, g.Index) }) {
			// skip builds that can't use every chosen GPU
			continue
		}
		usable = append(usable, b)
	}
	if len(usable) == 0 {
		return nil, ""
	}
	pick, reason := selectBuild(usable, records, modelPath, gpus[0], preset, cpuMoE, m.useBenchmarkSelection())
	if len(gpus) > 1 && !sameVendor(gpus) && strings.HasPrefix(reason, "rule:") && strings.EqualFold(pick.Framework, "Vulkan") {
		reason = "rule: Vulkan for mixed GPUs"
	}
	return pick, reason
}

func selectedGPUs(all []gpu.GPU, indexes []int) []gpu.GPU {
	byIndex := make(map[int]gpu.GPU, len(all))
	for _, g := range all {
		byIndex[g.Index] = g
	}
	out := make([]gpu.GPU, 0, len(indexes))
	for _, index := range indexes {
		if g, ok := byIndex[index]; ok {
			out = append(out, g)
		}
	}
	return out
}

func sameVendor(gpus []gpu.GPU) bool {
	if len(gpus) < 2 {
		return true
	}
	for _, g := range gpus[1:] {
		if g.Vendor != gpus[0].Vendor {
			return false
		}
	}
	return true
}

func benchPresetForSelection() string { return bench.PresetQuick }

func cpuMoEFromArgs(args []string) int {
	for i := 0; i < len(args); i++ {
		flag, value, hasValue := strings.Cut(args[i], "=")
		if flag != "-ncmoe" && flag != "--n-cpu-moe" {
			continue
		}
		if !hasValue && i+1 < len(args) {
			value = args[i+1]
			i++
		}
		n, _ := strconv.Atoi(value)
		return n
	}
	return 0
}

func findBuild(views []BackendView, path string) *BackendView {
	for i := range views {
		if sameBuild(views[i].Path, path) {
			return &views[i]
		}
	}
	return nil
}

func ruleBuild(usable []BackendView, g gpu.GPU) (*BackendView, string) {
	want := preferredFramework(g)
	for _, framework := range []string{want, "Vulkan"} {
		for i := range usable {
			if framework != "" && strings.EqualFold(usable[i].Framework, framework) {
				reason := fmt.Sprintf("rule: %s for %s", want, vendorName(g))
				if !strings.EqualFold(framework, want) && want != "" {
					reason += "; Vulkan fallback"
				}
				return &usable[i], reason
			}
		}
	}
	return &usable[0], fmt.Sprintf("rule: %s for %s", buildFramework(usable[0]), vendorName(g))
}

func buildFramework(b BackendView) string {
	if b.Framework != "" {
		return b.Framework
	}
	return filepath.Base(filepath.Dir(strings.ReplaceAll(b.Path, `\`, "/")))
}

func vendorName(g gpu.GPU) string {
	switch g.Vendor {
	case "nvidia":
		return "NVIDIA"
	case "amd":
		return "AMD"
	case "intel":
		return "Intel"
	default:
		return "this GPU"
	}
}

func measuredRecordBetter(a, b bench.Record) bool {
	if outsideStddev(a.GenerationTokS, b.GenerationTokS, a.GenerationStddev, b.GenerationStddev) {
		return true
	}
	if outsideStddev(b.GenerationTokS, a.GenerationTokS, b.GenerationStddev, a.GenerationStddev) {
		return false
	}
	if outsideStddev(a.PromptTokS, b.PromptTokS, a.PromptStddev, b.PromptStddev) {
		return true
	}
	if outsideStddev(b.PromptTokS, a.PromptTokS, b.PromptStddev, a.PromptStddev) {
		return false
	}
	return a.Date.After(b.Date)
}

func outsideStddev(value, other, deviation, otherDeviation float64) bool {
	tolerance := max(deviation, otherDeviation)
	return value > other+tolerance
}

// sameBuild uses the executable path first and the containing folder as a
// compatibility fallback for records written by older Packstring versions.
func sameBuild(a, b string) bool {
	na, nb := normalPath(a), normalPath(b)
	if na == "" || nb == "" {
		return false
	}
	if na == nb {
		return true
	}
	// Relative test labels are not real build locations; otherwise every
	// executable in the current directory would look like the same build.
	return filepath.Dir(na) != "." && filepath.Dir(nb) != "." && filepath.Dir(na) == filepath.Dir(nb)
}

func buildSelectSamePath(a, b string) bool { return normalPath(a) == normalPath(b) }

func normalPath(p string) string {
	// ToSlash: filepath.Clean turns "/" back into "\" on Windows.
	return strings.ToLower(filepath.ToSlash(filepath.Clean(strings.ReplaceAll(strings.TrimSpace(p), `\`, "/"))))
}
