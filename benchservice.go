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
