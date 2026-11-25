package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"

	"github.com/packstring/packstring/internal/bench"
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

func NewBenchService(models *ModelsService, lanes *LanesService) *BenchService {
	s := &BenchService{models: models, lanes: lanes}
	// UserCacheDir is %LOCALAPPDATA% on Windows, where build artifacts live.
	if dir, err := os.UserCacheDir(); err == nil {
		if store, err := bench.Open(filepath.Join(dir, "Packstring", "bench.json")); err == nil {
			s.store = store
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
func (s *BenchService) Run(modelPath string, gpuIndex int, buildPaths []string, preset string) error {
	if s.store == nil {
		return errors.New("benchmark results file is unavailable")
	}
	if len(buildPaths) == 0 {
		return errors.New("select at least one llama-bench build")
	}
	if _, err := bench.SettingsForPreset(preset); err != nil {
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
	if err := s.checkFit(modelPath, g); err != nil {
		return fail(err)
	}
	targets, err := s.targets(gpuIndex, buildPaths)
	if err != nil {
		return fail(err)
	}
	if err := ctx.Err(); err != nil {
		return fail(err)
	}

	go s.run(ctx, cancel, modelPath, g, targets, preset)
	return nil
}

func (s *BenchService) gpu(index int) (gpu.GPU, bool) {
	for _, g := range s.lanes.gpuInfo() {
		if g.Index == index {
			return g, true
		}
	}
	return gpu.GPU{}, false
}

func (s *BenchService) checkFit(modelPath string, g gpu.GPU) error {
	est, err := estimator.Estimate(estimator.Request{Model: modelPath, Ctx: defaultCtx, FlashAttn: true})
	if err != nil {
		return fmt.Errorf("could not estimate %s: %w", filepath.Base(modelPath), err)
	}
	if len(est.PerGPUMiB) == 0 {
		return fmt.Errorf("could not estimate VRAM for %s", filepath.Base(modelPath))
	}
	free := s.models.freeMiB()
	freeMiB, ok := free[g.Index]
	if !ok {
		return fmt.Errorf("free VRAM for %s is unavailable", g.Name)
	}
	need := s.models.correctedNeed(est.PerGPUMiB[0], g)
	status := fitOn(need, g, free, s.lanes.otherMiB(s.lanes.gpuInfo()))
	if status != FitNow {
		return fmt.Errorf("%s needs about %.1f GiB, but only %.1f GiB is free on %s; close or unload another model/app before benchmarking", filepath.Base(modelPath), gib(need), gib(freeMiB), g.Name)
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

func (s *BenchService) run(ctx context.Context, cancel context.CancelFunc, modelPath string, g gpu.GPU, targets []benchTarget, preset string) {
	defer cancel()
	defer s.finish()
	settings, _ := bench.SettingsForPreset(preset)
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
	args, err := bench.Args(modelPath, target.device, preset)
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

func buildIdentity(path, version string) (string, string) {
	base := filepath.Base(strings.ReplaceAll(path, `\`, `/`))
	base = strings.TrimSuffix(base, filepath.Ext(base))
	parts := strings.SplitN(base, "-", 2)
	if version != "" {
		if len(parts) == 2 && strings.EqualFold(parts[0], version) {
			return version, parts[1]
		}
		return version, base
	}
	if len(parts) == 2 && strings.HasPrefix(strings.ToLower(parts[0]), "b") {
		return parts[0], parts[1]
	}
	return "", base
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
