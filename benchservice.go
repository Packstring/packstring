package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"

	"github.com/packstring/packstring/internal/bench"
	"github.com/packstring/packstring/internal/calibration"
	"github.com/packstring/packstring/internal/estimator"
	"github.com/packstring/packstring/internal/gpu"
	"github.com/packstring/packstring/internal/library"
	"github.com/packstring/packstring/internal/logstore"
	"github.com/packstring/packstring/internal/procs"
)

const BenchProgressEvent = "bench:progress"

func init() {
	application.RegisterEvent[BenchProgress](BenchProgressEvent)
}

// BenchProgress is emitted as each selected build starts and finishes.
type BenchProgress struct {
	ModelPath  string        `json:"modelPath"`
	State      string        `json:"state"` // running | finished | failed | cancelled
	BuildPath  string        `json:"buildPath"`
	BuildLabel string        `json:"buildLabel"`
	Completed  int           `json:"completed"`
	Total      int           `json:"total"`
	Message    string        `json:"message"`
	Error      string        `json:"error"`
	Result     *bench.Record `json:"result,omitempty"`
}

// BenchService runs one llama-bench process at a time and owns bench.json.
type BenchService struct {
	models *ModelsService
	lanes  *LanesService
	store  *bench.Store

	mu      sync.Mutex
	running bool
	cancel  context.CancelFunc
	pid     int
}

type benchTarget struct {
	view   BackendView
	device string
}

// BenchSplitCandidate is one ratio considered for the two-GPU sweep.
type BenchSplitCandidate struct {
	Ratio  string    `json:"ratio"`
	Split  []int     `json:"split"`
	Fits   bool      `json:"fits"`
	Reason string    `json:"reason"`
	Needs  []GPUNeed `json:"needs"`
}

// BenchSplitPlan describes the safe ratios for one Vulkan build.
type BenchSplitPlan struct {
	GPUs       []int                 `json:"gpus"`
	GPUNames   []string              `json:"gpuNames"`
	Devices    []string              `json:"devices"`
	BuildPath  string                `json:"buildPath"`
	BuildLabel string                `json:"buildLabel"`
	Correction string                `json:"correction"`
	Candidates []BenchSplitCandidate `json:"candidates"`
}

// BenchSweepOptions is the user-selected cross-product. Empty dimensions use
// llama-bench's default for that setting.
type BenchSweepOptions struct {
	Batch      []int    `json:"batch"`
	UBatch     []int    `json:"ubatch"`
	FlashAttn  []string `json:"flashAttn"`
	CacheTypeK []string `json:"cacheTypeK"`
	CacheTypeV []string `json:"cacheTypeV"`
	CPUMoE     []int    `json:"cpuMoe"`
	Threads    []int    `json:"threads"`
}

type BenchSweepCandidate struct {
	Settings bench.Settings `json:"settings"`
	Fits     bool           `json:"fits"`
	Selected bool           `json:"selected"`
	Reason   string         `json:"reason"`
	Needs    []GPUNeed      `json:"needs"`
}

// BenchSweepPlan is shown before a sweep starts. Runnable is a rectangular
// subset because llama-bench can express a cross-product, not exclusions.
type BenchSweepPlan struct {
	GPU              int                   `json:"gpu"`
	GPUName          string                `json:"gpuName"`
	Device           string                `json:"device"`
	BuildPath        string                `json:"buildPath"`
	BuildLabel       string                `json:"buildLabel"`
	Correction       string                `json:"correction"`
	CombinationCount int                   `json:"combinationCount"`
	SelectedCount    int                   `json:"selectedCount"`
	EstimatedSeconds int                   `json:"estimatedSeconds"`
	Runnable         bench.SweepSettings   `json:"runnable"`
	Candidates       []BenchSweepCandidate `json:"candidates"`
}

const maxSweepCombinations = 40

func NewBenchService(models *ModelsService, lanes *LanesService) *BenchService {
	s := &BenchService{models: models, lanes: lanes}
	// UserCacheDir is %LOCALAPPDATA% on Windows, where build artifacts live.
	if dir, err := os.UserCacheDir(); err == nil {
		if store, err := bench.Open(filepath.Join(dir, "Packstring", "bench.json")); err == nil {
			s.store = store
			models.setBenchStore(store)
		} else {
			logEvent("", logstore.Warn, "benchmark store disabled: %v", err)
		}
	}
	return s
}

// benchPath returns the companion executable required for a benchmark.
func benchPath(serverPath string) string {
	p := filepath.Join(filepath.Dir(serverPath), "llama-bench.exe")
	if st, err := os.Stat(p); err == nil && !st.IsDir() {
		return p
	}
	return ""
}

func (s *BenchService) ServiceShutdown() error {
	s.Cancel()
	return nil
}

// Results returns saved results for one model, newest first.
func (s *BenchService) Results(modelPath string) []bench.Record {
	if s.store == nil {
		return []bench.Record{}
	}
	all := s.store.Records()
	out := make([]bench.Record, 0, len(all))
	want := filepath.Clean(modelPath)
	for i := len(all) - 1; i >= 0; i-- {
		if strings.EqualFold(filepath.Clean(all[i].ModelPath), want) {
			out = append(out, all[i])
		}
	}
	return out
}

// Run validates the model and selected builds, then starts the benchmark in
// the background so the Models page remains responsive.
//
// cpuMoE keeps the experts of that many layers on the CPU (llama-bench
// -ncmoe), for MoE models slightly too big for the GPU; 0 keeps everything
// on the GPU.
func (s *BenchService) Run(modelPath string, gpuIndex int, buildPaths []string, preset string, cpuMoE int) error {
	if s.store == nil {
		return errors.New("benchmark results file is unavailable")
	}
	if len(buildPaths) == 0 {
		return errors.New("select at least one llama-bench build")
	}
	if _, err := bench.SettingsForPreset(preset); err != nil {
		return err
	}
	if cpuMoE < 0 {
		return errors.New("CPU expert layers can't be negative")
	}

	ctx, cancel := context.WithCancel(context.Background())
	s.mu.Lock()
	if s.running {
		s.mu.Unlock()
		cancel()
		return errors.New("a benchmark is already running")
	}
	s.running, s.cancel, s.pid = true, cancel, 0
	s.mu.Unlock()

	fail := func(err error) error {
		cancel()
		s.finish()
		return err
	}

	if _, err := os.Stat(modelPath); err != nil {
		return fail(fmt.Errorf("model: %w", err))
	}
	g, ok := s.gpu(gpuIndex)
	if !ok {
		return fail(fmt.Errorf("GPU %d is not installed", gpuIndex))
	}
	if err := s.checkFit(modelPath, g, cpuMoE); err != nil {
		return fail(err)
	}
	targets, err := s.targets(gpuIndex, buildPaths)
	if err != nil {
		return fail(err)
	}
	if err := ctx.Err(); err != nil {
		return fail(err)
	}

	go s.run(ctx, cancel, modelPath, g, targets, preset, cpuMoE)
	return nil
}

// SplitPlan checks the standard ratio sweep against the GPUs' current free
// VRAM. It does not start a process or change configuration.
func (s *BenchService) SplitPlan(modelPath, buildPath string) (BenchSplitPlan, error) {
	if _, err := os.Stat(modelPath); err != nil {
		return BenchSplitPlan{}, fmt.Errorf("model: %w", err)
	}
	target, gs, devices, err := s.splitTarget(buildPath)
	if err != nil {
		return BenchSplitPlan{}, err
	}
	correction := s.lanes.correction("Vulkan")
	plan := BenchSplitPlan{GPUs: []int{gs[0].Index, gs[1].Index}, GPUNames: []string{gs[0].Name, gs[1].Name}, Devices: devices,
		BuildPath: target.view.Path, BuildLabel: target.view.Label, Correction: calibration.Note(correction)}
	free := s.models.freeMiB()
	other := s.lanes.otherMiB(s.lanes.gpuInfo())
	for share := 30; share <= 70; share += 10 {
		split := []int{share, 100 - share}
		candidate := BenchSplitCandidate{Ratio: fmt.Sprintf("%d/%d", split[0], split[1]), Split: split}
		est, err := estimator.Estimate(estimator.Request{Model: modelPath, Ctx: defaultCtx, FlashAttn: true, Split: split})
		if err != nil {
			candidate.Reason = "could not estimate VRAM: " + err.Error()
			plan.Candidates = append(plan.Candidates, candidate)
			continue
		}
		if len(est.PerGPUMiB) != len(gs) {
			// A missing estimate must not read as "needs 0 MiB" and pass the fit.
			candidate.Reason = fmt.Sprintf("could not estimate VRAM for both GPUs (got %d estimates)", len(est.PerGPUMiB))
			plan.Candidates = append(plan.Candidates, candidate)
			continue
		}
		for i, g := range gs {
			need := calibration.ApplyMiB(est.PerGPUMiB[i], correction)
			freeMiB, ok := free[g.Index]
			if !ok {
				candidate.Reason = fmt.Sprintf("free VRAM for %s is unavailable", g.Name)
				candidate.Needs = append(candidate.Needs, GPUNeed{GPU: g.Index, Device: devices[i], NeedMiB: need, TotalMiB: g.TotalMiB, Status: FitTooBig})
				continue
			}
			status := fitOn(need, g, free, other)
			candidate.Needs = append(candidate.Needs, GPUNeed{GPU: g.Index, Device: devices[i], NeedMiB: need, FreeMiB: freeMiB, PoolMiB: g.TotalMiB - headroomMiB, TotalMiB: g.TotalMiB, Status: status})
			if status != FitNow {
				candidate.Reason = fmt.Sprintf("%s needs %.1f GiB, but only %.1f GiB is free with the 256 MiB safety margin", g.Name, gib(need), gib(freeMiB))
			}
		}
		needs := make([]int, 0, len(candidate.Needs))
		frees := make([]int, 0, len(candidate.Needs))
		for _, need := range candidate.Needs {
			needs = append(needs, need.NeedMiB)
			frees = append(frees, need.FreeMiB)
		}
		candidate.Fits = candidate.Reason == "" && bench.FitsFreeVRAM(needs, frees, 256)
		if !candidate.Fits && candidate.Reason == "" {
			candidate.Reason = "does not fit both GPUs"
		}
		plan.Candidates = append(plan.Candidates, candidate)
	}
	return plan, nil
}

func sweepSettings(o BenchSweepOptions, preset string) (bench.SweepSettings, error) {
	base, err := bench.SettingsForPreset(preset)
	if err != nil {
		return bench.SweepSettings{}, err
	}
	return bench.SweepSettings{Prompt: base.Prompt, Generation: base.Generation, Repetitions: base.Repetitions, Depth: base.Depth,
		Batch: o.Batch, UBatch: o.UBatch, FlashAttn: o.FlashAttn, CacheTypeK: o.CacheTypeK, CacheTypeV: o.CacheTypeV,
		CPUMoE: o.CPUMoE, Threads: o.Threads}, nil
}

func (s *BenchService) sweepTarget(gpuIndex int, buildPath string) (benchTarget, gpu.GPU, error) {
	g, ok := s.gpu(gpuIndex)
	if !ok {
		return benchTarget{}, gpu.GPU{}, fmt.Errorf("GPU %d is not installed", gpuIndex)
	}
	for _, view := range s.models.readyBackends() {
		if !strings.EqualFold(filepath.Clean(view.Path), filepath.Clean(buildPath)) {
			continue
		}
		if view.BenchPath == "" {
			return benchTarget{}, gpu.GPU{}, fmt.Errorf("%s has no llama-bench.exe", view.Label)
		}
		if view.Error != "" {
			return benchTarget{}, gpu.GPU{}, fmt.Errorf("%s is unavailable: %s", view.Label, view.Error)
		}
		for _, d := range view.Devices {
			if d.GPU == gpuIndex {
				return benchTarget{view: view, device: d.Name}, g, nil
			}
		}
		return benchTarget{}, gpu.GPU{}, fmt.Errorf("%s cannot use %s", view.Label, g.Name)
	}
	return benchTarget{}, gpu.GPU{}, fmt.Errorf("build is no longer installed: %s", buildPath)
}

func sweepCombinations(s bench.SweepSettings) []bench.Settings {
	values := func(values []int) []int {
		if len(values) == 0 {
			return []int{0}
		}
		return values
	}
	stringsFor := func(values []string) []string {
		if len(values) == 0 {
			return []string{""}
		}
		return values
	}
	var out []bench.Settings
	for _, batch := range values(s.Batch) {
		for _, ubatch := range values(s.UBatch) {
			for _, flash := range stringsFor(s.FlashAttn) {
				for _, k := range stringsFor(s.CacheTypeK) {
					for _, v := range stringsFor(s.CacheTypeV) {
						for _, cpu := range values(s.CPUMoE) {
							for _, threads := range values(s.Threads) {
								out = append(out, bench.Settings{Prompt: s.Prompt, Generation: s.Generation, Repetitions: s.Repetitions, Depth: s.Depth,
									Batch: batch, UBatch: ubatch, FlashAttn: flash, CacheTypeK: k, CacheTypeV: v, CPUMoE: cpu, Threads: threads})
							}
						}
					}
				}
			}
		}
	}
	return out
}

func sweepValueKey(s bench.Settings, dimension string) string {
	switch dimension {
	case "batch":
		return fmt.Sprint(s.Batch)
	case "ubatch":
		return fmt.Sprint(s.UBatch)
	case "flash":
		return s.FlashAttn
	case "k":
		return s.CacheTypeK
	case "v":
		return s.CacheTypeV
	case "cpu":
		return fmt.Sprint(s.CPUMoE)
	case "threads":
		return fmt.Sprint(s.Threads)
	default:
		return ""
	}
}

type sweepDimension struct {
	name   string
	values []string
}

func sweepDimensions(s bench.SweepSettings) []sweepDimension {
	var out []sweepDimension
	addInts := func(name string, values []int) {
		if len(values) == 0 {
			return
		}
		v := make([]string, len(values))
		for i, n := range values {
			v[i] = fmt.Sprint(n)
		}
		out = append(out, sweepDimension{name, v})
	}
	addStrings := func(name string, values []string) {
		if len(values) > 0 {
			out = append(out, sweepDimension{name, append([]string(nil), values...)})
		}
	}
	addInts("batch", s.Batch)
	addInts("ubatch", s.UBatch)
	addStrings("flash", s.FlashAttn)
	addStrings("k", s.CacheTypeK)
	addStrings("v", s.CacheTypeV)
	addInts("cpu", s.CPUMoE)
	addInts("threads", s.Threads)
	return out
}

func sweepRunnable(original bench.SweepSettings, candidates []BenchSweepCandidate) (bench.SweepSettings, int) {
	dims := sweepDimensions(original)
	active := map[string]map[string]bool{}
	for _, d := range dims {
		active[d.name] = map[string]bool{}
		for _, value := range d.values {
			active[d.name][value] = true
		}
	}
	for {
		var bad []bench.Settings
		for _, c := range candidates {
			if c.Fits && allActive(c.Settings, active) {
				continue
			}
			if allActive(c.Settings, active) {
				bad = append(bad, c.Settings)
			}
		}
		if len(bad) == 0 {
			break
		}
		bestDim, bestValue, bestCount := "", "", 0
		for _, d := range dims {
			if len(active[d.name]) <= 1 {
				continue
			}
			for value := range active[d.name] {
				count := 0
				for _, c := range bad {
					if sweepValueKey(c, d.name) == value {
						count++
					}
				}
				if count > bestCount {
					bestDim, bestValue, bestCount = d.name, value, count
				}
			}
		}
		if bestDim == "" { // no safe rectangle exists
			return bench.SweepSettings{}, 0
		}
		delete(active[bestDim], bestValue)
	}
	out := original
	for _, d := range dims {
		var values []string
		for _, value := range d.values {
			if active[d.name][value] {
				values = append(values, value)
			}
		}
		switch d.name {
		case "batch":
			out.Batch = intsFromStrings(values)
		case "ubatch":
			out.UBatch = intsFromStrings(values)
		case "flash":
			out.FlashAttn = values
		case "k":
			out.CacheTypeK = values
		case "v":
			out.CacheTypeV = values
		case "cpu":
			out.CPUMoE = intsFromStrings(values)
		case "threads":
			out.Threads = intsFromStrings(values)
		}
	}
	count := len(sweepCombinations(out))
	for i := range candidates {
		candidates[i].Selected = candidates[i].Fits && allActive(candidates[i].Settings, active)
	}
	return out, count
}

func allActive(s bench.Settings, active map[string]map[string]bool) bool {
	for dim, values := range active {
		if !values[sweepValueKey(s, dim)] {
			return false
		}
	}
	return true
}

func intsFromStrings(values []string) []int {
	out := make([]int, len(values))
	for i, value := range values {
		out[i], _ = strconv.Atoi(value)
	}
	return out
}

func (s *BenchService) SweepPlan(modelPath string, gpuIndex int, buildPath, preset string, options BenchSweepOptions) (BenchSweepPlan, error) {
	if _, err := os.Stat(modelPath); err != nil {
		return BenchSweepPlan{}, fmt.Errorf("model: %w", err)
	}
	target, g, err := s.sweepTarget(gpuIndex, buildPath)
	if err != nil {
		return BenchSweepPlan{}, err
	}
	settings, err := sweepSettings(options, preset)
	if err != nil {
		return BenchSweepPlan{}, err
	}
	count := settings.Count()
	if count == 0 || count > maxSweepCombinations {
		return BenchSweepPlan{}, fmt.Errorf("sweep has %d combinations; choose at most %d", count, maxSweepCombinations)
	}
	free := s.models.freeMiB()
	freeMiB, ok := free[g.Index]
	if !ok {
		return BenchSweepPlan{}, fmt.Errorf("free VRAM for %s is unavailable", g.Name)
	}
	estimated, err := estimator.Estimate(estimator.Request{Model: modelPath, Ctx: max(defaultCtx, settings.Depth), KVTypeK: "f16", KVTypeV: "f16", FlashAttn: true})
	if err != nil {
		return BenchSweepPlan{}, fmt.Errorf("could not estimate VRAM for %s: %w", filepath.Base(modelPath), err)
	}
	if len(estimated.PerGPUMiB) == 0 {
		return BenchSweepPlan{}, fmt.Errorf("could not estimate VRAM for %s: the estimate has no GPU figure", filepath.Base(modelPath))
	}
	correction := s.lanes.correction(target.view.Framework)
	if correction.Count < 3 {
		correction = s.lanes.correction(preferredFramework(g))
	}
	margin := sweepMargin(g)
	other := s.lanes.otherMiB(s.lanes.gpuInfo())
	plan := BenchSweepPlan{GPU: g.Index, GPUName: g.Name, Device: target.device, BuildPath: target.view.Path, BuildLabel: target.view.Label,
		Correction: calibration.Note(correction), CombinationCount: count, EstimatedSeconds: max(5, count*4)}
	for _, combination := range sweepCombinations(settings) {
		candidate := BenchSweepCandidate{Settings: combination}
		ctx := max(defaultCtx, combination.Depth)
		kvK, kvV := combination.CacheTypeK, combination.CacheTypeV
		if kvK == "" {
			kvK = "f16"
		}
		if kvV == "" {
			kvV = "f16" // llama-bench's -ctv default, independent of -ctk
		}
		attn := strings.ToLower(combination.FlashAttn) != "off"
		est, estimateErr := estimator.Estimate(estimator.Request{Model: modelPath, Ctx: ctx, KVTypeK: kvK, KVTypeV: kvV, FlashAttn: attn})
		need := estimated.PerGPUMiB[0]
		if estimateErr == nil && len(est.PerGPUMiB) > 0 {
			need = est.PerGPUMiB[0]
		}
		if bench.QuantizedVNeedsFlash(combination) {
			candidate.Reason = "a quantized V cache needs flash attention on (llama.cpp refuses it, which would stop the sweep)"
		} else if estimateErr != nil {
			candidate.Reason = "could not estimate VRAM: " + estimateErr.Error()
		} else if combination.CPUMoE > 0 {
			_, perLayer, layerErr := estimator.ExpertLayers(modelPath)
			if layerErr != nil {
				candidate.Reason = "could not read MoE layers: " + layerErr.Error()
			} else {
				need -= combination.CPUMoE * perLayer
			}
		}
		need = calibration.ApplyMiB(need, correction)
		candidate.Needs = []GPUNeed{{GPU: g.Index, Device: target.device, NeedMiB: need, FreeMiB: freeMiB, PoolMiB: g.TotalMiB - headroomMiB, TotalMiB: g.TotalMiB}}
		if candidate.Reason == "" && need > 0 && need <= freeMiB-margin && need <= g.TotalMiB-headroomMiB {
			candidate.Fits = true
			candidate.Needs[0].Status = FitNow
		} else if candidate.Reason == "" {
			candidate.Reason = fmt.Sprintf("needs %.1f GiB, but only %.1f GiB is free with the %d MiB safety margin", gib(need), gib(freeMiB), margin)
			candidate.Needs[0].Status = fitOn(need, g, free, other)
		}
		plan.Candidates = append(plan.Candidates, candidate)
	}
	runnable, selected := sweepRunnable(settings, plan.Candidates)
	if selected == 0 {
		return BenchSweepPlan{}, errors.New("no sweep combination can run on this GPU (VRAM safety margin, or settings llama.cpp refuses)")
	}
	plan.Runnable, plan.SelectedCount = runnable, selected
	return plan, nil
}

func sweepMargin(g gpu.GPU) int {
	// NVIDIA's Windows memory manager spills an over-capacity allocation into
	// shared memory instead of failing; leave a larger gap for that slow path.
	if strings.EqualFold(g.Vendor, "nvidia") {
		return 1024
	}
	return 512
}

// RunSweep launches one llama-bench cross-product for the safe rectangle from
// SweepPlan. It shares the ordinary benchmark guard and cancellation path.
func (s *BenchService) RunSweep(modelPath string, gpuIndex int, buildPath, preset string, options BenchSweepOptions) error {
	if s.store == nil {
		return errors.New("benchmark results file is unavailable")
	}
	plan, err := s.SweepPlan(modelPath, gpuIndex, buildPath, preset, options)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.mu.Lock()
	if s.running {
		s.mu.Unlock()
		cancel()
		return errors.New("a benchmark is already running")
	}
	s.running, s.cancel, s.pid = true, cancel, 0
	s.mu.Unlock()
	go s.runSweep(ctx, cancel, modelPath, plan, preset)
	return nil
}

func (s *BenchService) runSweep(ctx context.Context, cancel context.CancelFunc, modelPath string, plan BenchSweepPlan, preset string) {
	defer cancel()
	defer s.finish()
	settings := plan.Runnable
	args, err := bench.ArgsForSweep(modelPath, plan.Device, settings)
	if err != nil {
		s.emit(BenchProgress{ModelPath: modelPath, State: "failed", BuildPath: plan.BuildPath, BuildLabel: plan.BuildLabel, Total: plan.SelectedCount, Message: "Sweep failed", Error: err.Error()})
		return
	}
	// plan.BuildPath is the build's llama-server.exe; the sweep runs its
	// llama-bench.exe (the same mistake as the split benchmark fixed in #98).
	exe := benchPath(plan.BuildPath)
	if exe == "" {
		s.emit(BenchProgress{ModelPath: modelPath, State: "failed", BuildPath: plan.BuildPath, BuildLabel: plan.BuildLabel, Total: plan.SelectedCount, Message: "Sweep failed", Error: plan.BuildLabel + " has no llama-bench.exe"})
		return
	}
	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.Env = append(os.Environ(), library.ExpandEnv(findBackendEnv(s.models.readyBackends(), plan.BuildPath))...)
	procs.HideWindow(cmd)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	s.emit(BenchProgress{ModelPath: modelPath, State: "running", BuildPath: plan.BuildPath, BuildLabel: plan.BuildLabel, Total: plan.SelectedCount, Message: fmt.Sprintf("Running %s sweep", plan.BuildLabel)})
	if err := cmd.Start(); err != nil {
		s.emit(BenchProgress{ModelPath: modelPath, State: "failed", BuildPath: plan.BuildPath, BuildLabel: plan.BuildLabel, Total: plan.SelectedCount, Message: "Sweep failed", Error: err.Error()})
		return
	}
	s.mu.Lock()
	s.pid = cmd.Process.Pid
	cancelled := ctx.Err() != nil // Cancel ran before the pid was known
	s.mu.Unlock()
	if cancelled {
		_ = procs.KillTree(cmd.Process.Pid)
	}
	err = cmd.Wait()
	s.mu.Lock()
	s.pid = 0
	s.mu.Unlock()
	if err != nil && ctx.Err() != nil {
		s.emit(BenchProgress{ModelPath: modelPath, State: "cancelled", BuildPath: plan.BuildPath, BuildLabel: plan.BuildLabel, Total: plan.SelectedCount, Message: "Benchmark cancelled"})
		return
	}
	// llama-bench stops at the first combination it can't run; the jsonl
	// output still holds the ones it finished, so keep those and say why the
	// rest are missing.
	runErr := ""
	if err != nil {
		runErr = trimStderr(stderr.String()) + ": " + err.Error()
	}
	results, parseErr := bench.ParseSweep(stdout.Bytes())
	if parseErr != nil {
		msg := parseErr.Error()
		if runErr != "" {
			msg = runErr
		}
		s.emit(BenchProgress{ModelPath: modelPath, State: "failed", BuildPath: plan.BuildPath, BuildLabel: plan.BuildLabel, Total: plan.SelectedCount, Message: "Sweep failed", Error: msg})
		return
	}
	modelSize := int64(0)
	if st, statErr := os.Stat(modelPath); statErr == nil {
		modelSize = st.Size()
	}
	target, g, targetErr := s.sweepTarget(plan.GPU, plan.BuildPath)
	if targetErr != nil {
		s.emit(BenchProgress{ModelPath: modelPath, State: "failed", BuildPath: plan.BuildPath, BuildLabel: plan.BuildLabel, Total: plan.SelectedCount, Message: "Sweep failed", Error: targetErr.Error()})
		return
	}
	tag, flavor := buildIdentity(plan.BuildPath, target.view.Version)
	records := make([]bench.Record, 0, len(results))
	for _, result := range results {
		date := time.Now().UTC()
		if t, parseErr := time.Parse(time.RFC3339, result.Generation.TestTime); parseErr == nil {
			date = t
		}
		records = append(records, bench.Record{ModelPath: modelPath, ModelSize: modelSize, GPU: g.Index, GPUName: g.Name,
			BuildPath: plan.BuildPath, BuildTag: tag, BuildFlavor: flavor, BuildCommit: result.Generation.BuildCommit, BuildNumber: result.Generation.BuildNumber,
			Device: plan.Device, Preset: preset, Settings: result.Settings, PromptTokS: result.Prompt.AvgTS, PromptStddev: result.Prompt.StddevTS,
			GenerationTokS: result.Generation.AvgTS, GenerationStddev: result.Generation.StddevTS, Date: date})
	}
	markPossiblySpilled(records)
	for i := range records {
		if ctx.Err() != nil {
			s.emit(BenchProgress{ModelPath: modelPath, State: "cancelled", BuildPath: plan.BuildPath, BuildLabel: plan.BuildLabel, Completed: i, Total: len(records), Message: "Benchmark cancelled"})
			return
		}
		if err := s.store.Record(records[i]); err != nil {
			s.emit(BenchProgress{ModelPath: modelPath, State: "failed", BuildPath: plan.BuildPath, BuildLabel: plan.BuildLabel, Completed: i, Total: len(records), Message: "Sweep failed", Error: "could not save results: " + err.Error()})
			return
		}
		r := records[i]
		s.emit(BenchProgress{ModelPath: modelPath, State: "running", BuildPath: plan.BuildPath, BuildLabel: plan.BuildLabel, Completed: i + 1, Total: len(records), Result: &r,
			Message: fmt.Sprintf("%s: %.1f pp / %.1f tg tok/s", plan.BuildLabel, r.PromptTokS, r.GenerationTokS)})
	}
	if runErr != "" {
		s.emit(BenchProgress{ModelPath: modelPath, State: "failed", BuildPath: plan.BuildPath, BuildLabel: plan.BuildLabel, Completed: len(records), Total: plan.SelectedCount,
			Message: fmt.Sprintf("Sweep stopped after %d of %d combinations (finished ones were saved)", len(records), plan.SelectedCount), Error: runErr})
		return
	}
	s.emit(BenchProgress{ModelPath: modelPath, State: "finished", BuildPath: plan.BuildPath, BuildLabel: plan.BuildLabel, Completed: len(records), Total: len(records), Message: "Sweep complete"})
}

func markPossiblySpilled(records []bench.Record) {
	for i := range records {
		var neighbours []float64
		for j := range records {
			if i == j || settingsDistance(records[i].Settings, records[j].Settings) != 1 {
				continue
			}
			neighbours = append(neighbours, records[j].GenerationTokS)
		}
		if len(neighbours) < 2 {
			continue
		}
		var total float64
		for _, value := range neighbours {
			total += value
		}
		average := total / float64(len(neighbours))
		if average > 0 && records[i].GenerationTokS < average*0.65 {
			records[i].PossiblySpilled = true
		}
	}
}

func settingsDistance(a, b bench.Settings) int {
	distance := 0
	if a.Batch != b.Batch {
		distance++
	}
	if a.UBatch != b.UBatch {
		distance++
	}
	if a.FlashAttn != b.FlashAttn {
		distance++
	}
	if a.CacheTypeK != b.CacheTypeK {
		distance++
	}
	if a.CacheTypeV != b.CacheTypeV {
		distance++
	}
	if a.CPUMoE != b.CPUMoE {
		distance++
	}
	if a.Threads != b.Threads {
		distance++
	}
	return distance
}

// RunSplit measures every ratio that fits in one llama-bench call.
func (s *BenchService) RunSplit(modelPath, buildPath, preset string) error {
	if s.store == nil {
		return errors.New("benchmark results file is unavailable")
	}
	settings, err := bench.SettingsForPreset(preset)
	if err != nil {
		return err
	}
	plan, err := s.SplitPlan(modelPath, buildPath)
	if err != nil {
		return err
	}
	var ratios []string
	for _, candidate := range plan.Candidates {
		if candidate.Fits {
			ratios = append(ratios, candidate.Ratio)
		}
	}
	if len(ratios) == 0 {
		return errors.New("no tensor split ratio fits both GPUs' free VRAM")
	}

	ctx, cancel := context.WithCancel(context.Background())
	s.mu.Lock()
	if s.running {
		s.mu.Unlock()
		cancel()
		return errors.New("a benchmark is already running")
	}
	s.running, s.cancel, s.pid = true, cancel, 0
	s.mu.Unlock()
	go s.runSplit(ctx, cancel, modelPath, plan, preset, settings, ratios)
	return nil
}

func (s *BenchService) splitTarget(buildPath string) (benchTarget, []gpu.GPU, []string, error) {
	var view *BackendView
	for _, candidate := range s.models.readyBackends() {
		if strings.EqualFold(filepath.Clean(candidate.Path), filepath.Clean(buildPath)) {
			copy := candidate
			view = &copy
			break
		}
	}
	if view == nil {
		return benchTarget{}, nil, nil, fmt.Errorf("build is no longer installed: %s", buildPath)
	}
	if view.BenchPath == "" {
		return benchTarget{}, nil, nil, fmt.Errorf("%s has no llama-bench.exe", view.Label)
	}
	if view.Error != "" || !view.Checked {
		return benchTarget{}, nil, nil, fmt.Errorf("%s is unavailable: %s", view.Label, view.Error)
	}
	var gs []gpu.GPU
	for _, g := range s.lanes.gpuInfo() {
		if !g.Integrated {
			gs = append(gs, g)
		}
	}
	if len(gs) != 2 {
		return benchTarget{}, nil, nil, errors.New("split tuning needs exactly two discrete GPUs")
	}
	if !strings.EqualFold(view.Framework, "Vulkan") {
		return benchTarget{}, nil, nil, errors.New("split tuning requires a Vulkan build")
	}
	devices := make([]string, 0, len(gs))
	for _, g := range gs {
		name := deviceOn(view.Devices, g.Index, "Vulkan")
		if name == "" {
			return benchTarget{}, nil, nil, fmt.Errorf("%s cannot use %s", view.Label, g.Name)
		}
		devices = append(devices, name)
	}
	return benchTarget{view: *view, device: strings.Join(devices, "/")}, gs, devices, nil
}

func (s *BenchService) runSplit(ctx context.Context, cancel context.CancelFunc, modelPath string, plan BenchSplitPlan, preset string, settings bench.Settings, ratios []string) {
	defer cancel()
	defer s.finish()
	message := fmt.Sprintf("Running %s (%d ratios)", plan.BuildLabel, len(ratios))
	var skipped []string
	for _, candidate := range plan.Candidates {
		if !candidate.Fits {
			skipped = append(skipped, candidate.Ratio+": "+candidate.Reason)
		}
	}
	if len(skipped) > 0 {
		message += "; skipped " + strings.Join(skipped, " · ")
	}
	s.emit(BenchProgress{ModelPath: modelPath, State: "running", BuildPath: plan.BuildPath, BuildLabel: plan.BuildLabel, Total: len(ratios), Message: message})
	modelSize := int64(0)
	if st, err := os.Stat(modelPath); err == nil {
		modelSize = st.Size()
	}
	records, stderr, err := s.runSplitOne(ctx, modelPath, plan, preset, settings, ratios, modelSize)
	if err != nil {
		if ctx.Err() != nil {
			s.emit(BenchProgress{ModelPath: modelPath, State: "cancelled", BuildPath: plan.BuildPath, BuildLabel: plan.BuildLabel, Total: len(ratios), Message: "Benchmark cancelled"})
			return
		}
		if stderr != "" {
			err = fmt.Errorf("%v: %s", err, stderr)
		}
		s.emit(BenchProgress{ModelPath: modelPath, State: "failed", BuildPath: plan.BuildPath, BuildLabel: plan.BuildLabel, Total: len(ratios), Message: "Split benchmark failed", Error: err.Error()})
		return
	}
	for i, record := range records {
		if err := s.store.Record(record); err != nil {
			s.emit(BenchProgress{ModelPath: modelPath, State: "failed", BuildPath: plan.BuildPath, BuildLabel: plan.BuildLabel, Completed: i, Total: len(records), Error: "could not save results: " + err.Error()})
			return
		}
		s.emit(BenchProgress{ModelPath: modelPath, State: "running", BuildPath: plan.BuildPath, BuildLabel: plan.BuildLabel, Completed: i + 1, Total: len(records), Result: &record, Message: fmt.Sprintf("%s: %s %.1f pp / %.1f tg tok/s", plan.BuildLabel, record.SplitRatio, record.PromptTokS, record.GenerationTokS)})
	}
	s.emit(BenchProgress{ModelPath: modelPath, State: "finished", BuildPath: plan.BuildPath, BuildLabel: plan.BuildLabel, Completed: len(records), Total: len(records), Message: "Split benchmark complete"})
}

func (s *BenchService) runSplitOne(ctx context.Context, modelPath string, plan BenchSplitPlan, preset string, settings bench.Settings, ratios []string, modelSize int64) ([]bench.Record, string, error) {
	args, err := bench.ArgsForSplit(modelPath, plan.Devices, ratios, settings)
	if err != nil {
		return nil, "", err
	}
	// plan.BuildPath is the build's llama-server.exe; the sweep runs its
	// llama-bench.exe (v0.1.11 ran llama-server, which rejected -dev A/B).
	exe := benchPath(plan.BuildPath)
	if exe == "" {
		return nil, "", fmt.Errorf("%s has no llama-bench.exe", plan.BuildLabel)
	}
	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.Env = append(os.Environ(), library.ExpandEnv(findBackendEnv(s.models.readyBackends(), plan.BuildPath))...)
	procs.HideWindow(cmd)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Start(); err != nil {
		return nil, strings.TrimSpace(stderr.String()), err
	}
	s.mu.Lock()
	s.pid = cmd.Process.Pid
	cancelled := ctx.Err() != nil
	s.mu.Unlock()
	if cancelled {
		_ = procs.KillTree(cmd.Process.Pid)
	}
	err = cmd.Wait()
	s.mu.Lock()
	s.pid = 0
	s.mu.Unlock()
	if err != nil {
		return nil, trimStderr(stderr.String()), err
	}
	results, err := bench.ParseSplit(stdout.Bytes())
	if err != nil {
		return nil, trimStderr(stderr.String()), err
	}
	tag, flavor := buildIdentity(plan.BuildPath, "")
	var out []bench.Record
	for _, result := range results {
		date := time.Now().UTC()
		if t, parseErr := time.Parse(time.RFC3339, result.Generation.TestTime); parseErr == nil {
			date = t
		}
		out = append(out, bench.Record{
			ModelPath: modelPath, ModelSize: modelSize, GPU: plan.GPUs[0], GPUName: strings.Join(plan.GPUNames, " / "),
			BuildPath: plan.BuildPath, BuildTag: tag, BuildFlavor: flavor, BuildCommit: result.Generation.BuildCommit, BuildNumber: result.Generation.BuildNumber,
			Device: strings.Join(plan.Devices, "/"), Devices: strings.Join(plan.Devices, "/"), SplitRatio: result.TensorSplit,
			Preset: preset, Settings: settings, PromptTokS: result.Prompt.AvgTS, PromptStddev: result.Prompt.StddevTS,
			GenerationTokS: result.Generation.AvgTS, GenerationStddev: result.Generation.StddevTS, Date: date,
		})
	}
	return out, "", nil
}

func findBackendEnv(views []BackendView, path string) []string {
	for _, view := range views {
		if strings.EqualFold(filepath.Clean(view.Path), filepath.Clean(path)) {
			return view.Env
		}
	}
	return nil
}

// SuggestCPUMoE returns the fewest layers whose experts must stay on the CPU
// for the model to fit the GPU's free VRAM: 0 if it fits as it is, -1 if it
// doesn't fit even with every layer's experts on the CPU. Fewer is faster,
// but too few makes the NVIDIA driver on Windows spill into shared system
// memory instead of failing, which is several times slower; the fit check's
// margin keeps clear of that (measured on a 4070 Ti SUPER with Inkling-2-Mini:
// 2 layers spilled at 17.7 tok/s, 3 ran at 53).
func (s *BenchService) SuggestCPUMoE(modelPath string, gpuIndex int) (int, error) {
	g, ok := s.gpu(gpuIndex)
	if !ok {
		return 0, fmt.Errorf("GPU %d is not installed", gpuIndex)
	}
	layers, perLayer, err := estimator.ExpertLayers(modelPath)
	if err != nil {
		return 0, err
	}
	// Read the model and free VRAM once; each candidate is then just maths.
	est, err := estimator.Estimate(estimator.Request{Model: modelPath, Ctx: defaultCtx, FlashAttn: true})
	if err != nil {
		return 0, fmt.Errorf("could not estimate %s: %w", filepath.Base(modelPath), err)
	}
	if len(est.PerGPUMiB) == 0 {
		return 0, fmt.Errorf("could not estimate VRAM for %s", filepath.Base(modelPath))
	}
	free := s.models.freeMiB()
	if _, ok := free[g.Index]; !ok {
		return 0, fmt.Errorf("free VRAM for %s is unavailable", g.Name)
	}
	other := s.lanes.otherMiB(s.lanes.gpuInfo())
	maxN := layers
	if perLayer == 0 {
		maxN = 0 // dense model: nothing to move
	}
	for n := 0; n <= maxN; n++ {
		// Same rule as checkFit: the estimate less n layers' experts.
		need := s.models.correctedNeed(est.PerGPUMiB[0]-n*perLayer, g)
		if fitOn(need, g, free, other) == FitNow {
			return n, nil
		}
	}
	return -1, nil
}

func (s *BenchService) gpu(index int) (gpu.GPU, bool) {
	for _, g := range s.lanes.gpuInfo() {
		if g.Index == index {
			return g, true
		}
	}
	return gpu.GPU{}, false
}

func (s *BenchService) checkFit(modelPath string, g gpu.GPU, cpuMoE int) error {
	est, err := estimator.Estimate(estimator.Request{Model: modelPath, Ctx: defaultCtx, FlashAttn: true})
	if err != nil {
		return fmt.Errorf("could not estimate %s: %w", filepath.Base(modelPath), err)
	}
	if len(est.PerGPUMiB) == 0 {
		return fmt.Errorf("could not estimate VRAM for %s", filepath.Base(modelPath))
	}
	if cpuMoE > 0 {
		layers, perLayer, err := estimator.ExpertLayers(modelPath)
		switch {
		case err != nil:
			return fmt.Errorf("could not read %s's layers: %w", filepath.Base(modelPath), err)
		case perLayer == 0:
			return fmt.Errorf("%s isn't a MoE model, so there are no expert layers to keep on the CPU", filepath.Base(modelPath))
		case cpuMoE > layers:
			return fmt.Errorf("%s has %d layers; it can keep at most %d layers' experts on the CPU", filepath.Base(modelPath), layers, layers)
		}
		// Those layers' experts load into system RAM instead of VRAM.
		est.PerGPUMiB[0] -= cpuMoE * perLayer
	}
	free := s.models.freeMiB()
	freeMiB, ok := free[g.Index]
	if !ok {
		return fmt.Errorf("free VRAM for %s is unavailable", g.Name)
	}
	need := s.models.correctedNeed(est.PerGPUMiB[0], g)
	status := fitOn(need, g, free, s.lanes.otherMiB(s.lanes.gpuInfo()))
	if status != FitNow {
		return fmt.Errorf("%s needs about %.1f GiB, but only %.1f GiB is free on %s; close or unload another model/app before benchmarking%s", filepath.Base(modelPath), gib(need), gib(freeMiB), g.Name, cpuMoEHint(cpuMoE))
	}
	return nil
}

func (s *BenchService) targets(gpuIndex int, paths []string) ([]benchTarget, error) {
	views := s.models.readyBackends()
	byPath := map[string]BackendView{}
	for _, view := range views {
		byPath[strings.ToLower(filepath.Clean(view.Path))] = view
	}
	seen := map[string]bool{}
	out := make([]benchTarget, 0, len(paths))
	for _, path := range paths {
		key := strings.ToLower(filepath.Clean(path))
		if seen[key] {
			continue
		}
		seen[key] = true
		view, ok := byPath[key]
		if !ok {
			return nil, fmt.Errorf("build is no longer installed: %s", path)
		}
		if view.BenchPath == "" {
			return nil, fmt.Errorf("%s has no llama-bench.exe", view.Label)
		}
		if view.Error != "" {
			return nil, fmt.Errorf("%s is unavailable: %s", view.Label, view.Error)
		}
		var device string
		for _, d := range view.Devices {
			if d.GPU == gpuIndex {
				device = d.Name
				break
			}
		}
		if device == "" {
			return nil, fmt.Errorf("%s cannot use %s", view.Label, s.gpuName(gpuIndex))
		}
		out = append(out, benchTarget{view: view, device: device})
	}
	return out, nil
}

func (s *BenchService) gpuName(index int) string {
	if g, ok := s.gpu(index); ok {
		return g.Name
	}
	return fmt.Sprintf("GPU %d", index)
}

func (s *BenchService) run(ctx context.Context, cancel context.CancelFunc, modelPath string, g gpu.GPU, targets []benchTarget, preset string, cpuMoE int) {
	defer cancel()
	defer s.finish()
	settings, _ := bench.SettingsForPreset(preset)
	settings.CPUMoE = cpuMoE
	modelSize := int64(0)
	if st, err := os.Stat(modelPath); err == nil {
		modelSize = st.Size()
	}
	// Every build's failure is kept (named by build) so the final status
	// covers all of them, not just the latest.
	var failures []string
	for i, target := range targets {
		if ctx.Err() != nil {
			s.emit(BenchProgress{ModelPath: modelPath, State: "cancelled", Completed: i, Total: len(targets), Message: "Benchmark cancelled"})
			return
		}
		s.emit(BenchProgress{ModelPath: modelPath, State: "running", BuildPath: target.view.Path, BuildLabel: target.view.Label, Completed: i, Total: len(targets), Message: fmt.Sprintf("Running %s (%d of %d)", target.view.Label, i+1, len(targets))})
		r, stderr, err := s.runOne(ctx, modelPath, target, preset, settings, g, modelSize)
		if err != nil {
			if ctx.Err() != nil {
				s.emit(BenchProgress{ModelPath: modelPath, State: "cancelled", BuildPath: target.view.Path, BuildLabel: target.view.Label, Completed: i, Total: len(targets), Error: "Benchmark cancelled"})
				return
			}
			failed := target.view.Label + ": " + err.Error()
			if stderr != "" {
				failed += ": " + stderr
			}
			failures = append(failures, failed)
			s.emit(BenchProgress{ModelPath: modelPath, State: "running", BuildPath: target.view.Path, BuildLabel: target.view.Label, Completed: i + 1, Total: len(targets), Error: failed})
			continue
		}
		if err := s.store.Record(r); err != nil {
			failed := target.view.Label + ": could not save results: " + err.Error()
			failures = append(failures, failed)
			s.emit(BenchProgress{ModelPath: modelPath, State: "running", BuildPath: target.view.Path, BuildLabel: target.view.Label, Completed: i + 1, Total: len(targets), Error: failed})
			continue
		}
		s.emit(BenchProgress{ModelPath: modelPath, State: "running", BuildPath: target.view.Path, BuildLabel: target.view.Label, Completed: i + 1, Total: len(targets), Result: &r, Message: fmt.Sprintf("%s: %.1f pp / %.1f tg tok/s", target.view.Label, r.PromptTokS, r.GenerationTokS)})
	}
	state, message, errText := "finished", "Benchmark complete", strings.Join(failures, "\n")
	switch {
	case len(failures) == len(targets):
		state, message = "failed", "Every build failed"
	case len(failures) > 0:
		message = fmt.Sprintf("Benchmark complete; %d of %d builds failed", len(failures), len(targets))
	}
	s.emit(BenchProgress{ModelPath: modelPath, State: state, Completed: len(targets), Total: len(targets), Message: message, Error: errText})
}

func (s *BenchService) runOne(ctx context.Context, modelPath string, target benchTarget, preset string, settings bench.Settings, g gpu.GPU, modelSize int64) (bench.Record, string, error) {
	args, err := bench.ArgsFor(modelPath, target.device, settings)
	if err != nil {
		return bench.Record{}, "", err
	}
	cmd := exec.CommandContext(ctx, target.view.BenchPath, args...)
	cmd.Env = append(os.Environ(), library.ExpandEnv(target.view.Env)...)
	procs.HideWindow(cmd)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Start(); err != nil {
		return bench.Record{}, strings.TrimSpace(stderr.String()), err
	}
	s.mu.Lock()
	s.pid = cmd.Process.Pid
	cancelled := ctx.Err() != nil
	s.mu.Unlock()
	if cancelled {
		_ = procs.KillTree(cmd.Process.Pid)
	}
	err = cmd.Wait()
	s.mu.Lock()
	s.pid = 0
	s.mu.Unlock()
	if err != nil {
		return bench.Record{}, trimStderr(stderr.String()), err
	}
	samples, err := bench.Parse(stdout.Bytes())
	if err != nil {
		return bench.Record{}, trimStderr(stderr.String()), err
	}
	var pp, tg *bench.Sample
	for i := range samples {
		sample := &samples[i]
		if sample.NPrompt > 0 {
			pp = sample
		}
		if sample.NGen > 0 {
			tg = sample
		}
	}
	if pp == nil || tg == nil {
		return bench.Record{}, trimStderr(stderr.String()), errors.New("llama-bench returned no prompt and generation pair")
	}
	tag, flavor := buildIdentity(target.view.Path, target.view.Version)
	date := time.Now().UTC()
	if t, parseErr := time.Parse(time.RFC3339, tg.TestTime); parseErr == nil {
		date = t
	}
	return bench.Record{
		ModelPath: modelPath, ModelSize: modelSize, GPU: g.Index, GPUName: g.Name,
		BuildPath: target.view.Path, BuildTag: tag, BuildFlavor: flavor,
		BuildCommit: tg.BuildCommit, BuildNumber: tg.BuildNumber, Device: target.device,
		Preset: preset, Settings: settings, PromptTokS: pp.AvgTS, PromptStddev: pp.StddevTS,
		GenerationTokS: tg.AvgTS, GenerationStddev: tg.StddevTS, Date: date,
	}, "", nil
}

func trimStderr(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 4000 {
		return s[len(s)-4000:]
	}
	return s
}

// buildIdentity names a build by its folder, which is where Packstring puts
// the tag and flavor ("…\builds\b12631-rocm-10.0\llama-server.exe" → b12631,
// rocm-10.0). It's given llama-server.exe's path; using the file name made
// every record's flavor "llama-server". Older records therefore have a
// misleading BuildFlavor, but their BuildPath still matches the build.
func buildIdentity(serverPath, version string) (string, string) {
	p := strings.ReplaceAll(serverPath, `\`, `/`)
	if name := strings.TrimSuffix(strings.ToLower(path.Base(p)), ".exe"); name == "llama-server" {
		if dir := path.Dir(p); dir != "." && dir != "/" {
			p = dir
		}
	}
	folder := path.Base(p)
	parts := strings.SplitN(folder, "-", 2)
	if version != "" {
		if len(parts) == 2 && strings.EqualFold(parts[0], version) {
			return version, parts[1]
		}
		return version, folder
	}
	if len(parts) == 2 && strings.HasPrefix(strings.ToLower(parts[0]), "b") {
		return parts[0], parts[1]
	}
	return "", folder
}

func (s *BenchService) emit(p BenchProgress) {
	if app := application.Get(); app != nil {
		app.Event.Emit(BenchProgressEvent, p)
	}
}

func (s *BenchService) finish() {
	s.mu.Lock()
	s.running, s.cancel, s.pid = false, nil, 0
	s.mu.Unlock()
}

// Cancel stops the current benchmark and its helper process tree.
func (s *BenchService) Cancel() {
	s.mu.Lock()
	cancel, pid := s.cancel, s.pid
	s.mu.Unlock()
	if pid > 0 {
		_ = procs.KillTree(pid)
	}
	if cancel != nil {
		cancel()
	}
}

// cpuMoEHint points at the CPU expert layers setting when it isn't in use.
func cpuMoEHint(cpuMoE int) string {
	if cpuMoE > 0 {
		return ", or keep more expert layers on the CPU"
	}
	return " (for a MoE model, keeping some expert layers on the CPU can make it fit)"
}
