package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"

	"github.com/packstring/packstring/internal/calibration"
	"github.com/packstring/packstring/internal/configstore"
	"github.com/packstring/packstring/internal/devices"
	"github.com/packstring/packstring/internal/estimator"
	fitcheck "github.com/packstring/packstring/internal/fit"
	"github.com/packstring/packstring/internal/gpu"
	"github.com/packstring/packstring/internal/lanes"
	"github.com/packstring/packstring/internal/library"
	"github.com/packstring/packstring/internal/procs"
	"github.com/packstring/packstring/internal/toolcall"
	"github.com/packstring/packstring/internal/tune"
)

const QuickTuneProgressEvent = "tune:progress"

func init() { application.RegisterEvent[QuickTuneProgress](QuickTuneProgressEvent) }

type QuickTuneProgress struct {
	ModelID string `json:"modelID"`
	State   string `json:"state"` // running | finished | failed | cancelled
	Config  int    `json:"config"`
	Configs int    `json:"configs"`
	Run     int    `json:"run"`
	Repeats int    `json:"repeats"`
	Message string `json:"message"`
	Error   string `json:"error"`
}

type QuickTuneResult struct {
	ModelID          string           `json:"modelID"`
	Fingerprint      tune.Fingerprint `json:"fingerprint"`
	Regime           tune.Regime      `json:"regime"`
	RegimeReason     string           `json:"regimeReason"`
	Default          tune.Score       `json:"default"`
	Best             tune.Score       `json:"best"`
	Candidate        tune.Candidate   `json:"candidate"`
	Flags            []string         `json:"flags"`
	Improved         bool             `json:"improved"`
	Reason           string           `json:"reason"`
	Headroom         []tune.GPU       `json:"headroom"`
	Quality          string           `json:"quality"`
	Warnings         []string         `json:"warnings"`
	Stale            bool             `json:"stale"`
	FingerprintState string           `json:"fingerprintState"`
	CurrentBuildTag  string           `json:"currentBuildTag"`
	PreviousCmd      string           `json:"previousCmd"`
}

type QuickTuneStatus struct {
	State    string            `json:"state"`
	Result   *QuickTuneResult  `json:"result,omitempty"`
	Error    string            `json:"error"`
	Progress QuickTuneProgress `json:"progress"`
}

type quickTuneRun struct {
	cancel         context.CancelFunc
	status         QuickTuneStatus
	staleCheckedAt time.Time
}

// StartQuickTune starts the bounded search. A loaded model is never stopped
// until the caller sends unloadConfirmed=true after the UI warning.
func (m *ModelsService) StartQuickTune(id string, unloadConfirmed bool) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	run := &quickTuneRun{cancel: cancel, status: QuickTuneStatus{State: "running", Progress: QuickTuneProgress{ModelID: id, State: "running", Repeats: 3}}}
	// Claim the slot before the slow unload, so two clicks can't start two tunes.
	m.tuneMu.Lock()
	if m.tuneRun != nil && m.tuneRun.status.State == "running" {
		m.tuneMu.Unlock()
		cancel()
		return errors.New("a quick tune is already running")
	}
	previous := m.tuneRun
	m.tuneRun = run
	m.tuneMu.Unlock()
	release := func(err error) error {
		cancel()
		m.tuneMu.Lock()
		if m.tuneRun == run {
			m.tuneRun = previous
		}
		m.tuneMu.Unlock()
		return err
	}

	conflicts := m.tuneConflicts(id)
	if len(conflicts) > 0 && !unloadConfirmed {
		return release(fmt.Errorf("models are loaded on the tuning GPUs; confirm unloading: %s", strings.Join(conflicts, ", ")))
	}
	if unloadConfirmed {
		for _, other := range conflicts {
			if err := m.lanes.Unload(other); err != nil {
				return release(fmt.Errorf("unload %s: %w", other, err))
			}
		}
	}
	go m.runQuickTune(ctx, id, run)
	return nil
}

func (m *ModelsService) CancelQuickTune() {
	m.tuneMu.Lock()
	defer m.tuneMu.Unlock()
	if m.tuneRun != nil && m.tuneRun.cancel != nil {
		m.tuneRun.cancel()
	}
}

// QuickTuneStatus is polled every second by the UI. The staleness check
// lists devices, so it runs at most every 30 s, only when no tune is running,
// and never while holding tuneMu.
func (m *ModelsService) QuickTuneStatus() QuickTuneStatus {
	m.tuneMu.Lock()
	run := m.tuneRun
	if run == nil {
		m.tuneMu.Unlock()
		return QuickTuneStatus{State: "idle"}
	}
	var check *QuickTuneResult
	if run.status.State != "running" && run.status.Result != nil && !run.status.Result.Stale && time.Since(run.staleCheckedAt) > 30*time.Second {
		run.staleCheckedAt = time.Now()
		check = run.status.Result
	}
	m.tuneMu.Unlock()
	if check != nil {
		if current, err := m.currentTuneFingerprint(check.ModelID); err == nil {
			m.tuneMu.Lock()
			check.FingerprintState = string(tune.CompareFingerprint(check.Fingerprint, current))
			check.Stale = check.FingerprintState == string(tune.FingerprintStale)
			check.CurrentBuildTag = current.BuildTag
			m.tuneMu.Unlock()
		}
	}
	m.tuneMu.Lock()
	defer m.tuneMu.Unlock()
	return run.status
}

func (m *ModelsService) currentTuneFingerprint(id string) (tune.Fingerprint, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, summary, c, err := m.tunedModel(id)
	if err != nil {
		return tune.Fingerprint{}, err
	}
	st, err := os.Stat(c.Model)
	if err != nil {
		return tune.Fingerprint{}, err
	}
	targets, err := m.tuneTargets(ctx, c, summary.Env, m.lanes.gpuInfo())
	if err != nil {
		return tune.Fingerprint{}, err
	}
	f := tune.Fingerprint{BuildTag: library.VersionOf(c.Binary), Backend: library.FrameworkOf(c.Binary), OS: runtime.GOOS + "/" + runtime.GOARCH, ModelPath: c.Model, ModelSize: st.Size(), ModelMTime: st.ModTime()}
	if f.BuildTag == "" {
		f.BuildTag = filepath.Base(filepath.Dir(c.Binary))
	}
	for _, target := range targets {
		f.GPUIdentities = append(f.GPUIdentities, target.gpu.Identity)
		f.DriverVersions = append(f.DriverVersions, target.physical.DriverVersion)
	}
	return f, nil
}

// qualityCheckModel uses the same temporary llama-server path as Quick tune
// for the post-load gate required by an exact build pin.
func (m *ModelsService) qualityCheckModel(ctx context.Context, id string) error {
	_, summary, c, err := m.tunedModel(id)
	if err != nil {
		return err
	}
	if !c.LlamaServer || c.Model == "" {
		return errors.New("quality check needs a llama-server model")
	}
	runner := &llamaTuneRunner{models: m, binary: c.Binary, baseCmd: c, env: library.ExpandEnv(summary.Env), ctxSize: c.Ctx}
	defer runner.Close()
	candidate := tuneCandidate(c)
	run, err := runner.Run(ctx, candidate, 1)
	if err != nil {
		return err
	}
	if ok, reason := tune.QualityCheck(run.Output); !ok {
		return errors.New(reason)
	}
	return nil
}

func (m *ModelsService) emitTune(p QuickTuneProgress) {
	m.tuneMu.Lock()
	if m.tuneRun != nil {
		m.tuneRun.status.Progress = p
	}
	m.tuneMu.Unlock()
	if app := application.Get(); app != nil {
		app.Event.Emit(QuickTuneProgressEvent, p)
	}
}

func (m *ModelsService) finishTune(status QuickTuneStatus) {
	m.tuneMu.Lock()
	if m.tuneRun != nil {
		m.tuneRun.status = status
	}
	m.tuneMu.Unlock()
}

func (m *ModelsService) tuneConflicts(id string) []string {
	if m.lanes == nil {
		return nil
	}
	view := m.lanes.Get()
	var selected []int
	find := func(ms []lanes.Model) {
		for _, x := range ms {
			if x.ID == id {
				selected = append([]int(nil), x.GPUs...)
				return
			}
		}
	}
	for _, lane := range view.Lanes {
		find(lane.Models)
	}
	find(view.Split)
	find(view.Unpinned)
	if len(selected) == 0 {
		return nil
	}
	has := map[int]bool{}
	for _, x := range selected {
		has[x] = true
	}
	var out []string
	for _, lane := range view.Lanes {
		for _, x := range lane.Models {
			if x.State != "ready" && x.State != "starting" {
				continue
			}
			if overlaps(x.GPUs, has) {
				out = append(out, x.ID)
			}
		}
	}
	for _, x := range view.Split {
		if (x.State == "ready" || x.State == "starting") && overlaps(x.GPUs, has) {
			out = append(out, x.ID)
		}
	}
	return uniqueStrings(out)
}

func overlaps(gpus []int, selected map[int]bool) bool {
	for _, g := range gpus {
		if selected[g] {
			return true
		}
	}
	return false
}
func uniqueStrings(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

func (m *ModelsService) runQuickTune(ctx context.Context, id string, run *quickTuneRun) {
	// Release the run's timeout as soon as the tune ends.
	defer run.cancel()
	result, err := m.buildAndRunTune(ctx, id)
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		m.finishTune(QuickTuneStatus{State: "cancelled", Error: "quick tune cancelled", Progress: QuickTuneProgress{ModelID: id, State: "cancelled", Message: "Quick tune cancelled"}})
		return
	}
	if err != nil {
		m.finishTune(QuickTuneStatus{State: "failed", Error: err.Error(), Progress: QuickTuneProgress{ModelID: id, State: "failed", Error: err.Error()}})
		return
	}
	m.finishTune(QuickTuneStatus{State: "finished", Result: &result, Progress: QuickTuneProgress{ModelID: id, State: "finished", Message: result.Reason}})
}

type tuneTarget struct {
	gpu      tune.GPU
	physical gpu.GPU
	device   string
}

func (m *ModelsService) buildAndRunTune(ctx context.Context, id string) (QuickTuneResult, error) {
	_, summary, c, err := m.tunedModel(id)
	if err != nil {
		return QuickTuneResult{}, err
	}
	if !c.LlamaServer {
		return QuickTuneResult{}, errors.New("quick tune supports llama-server models only")
	}
	if c.Model == "" {
		return QuickTuneResult{}, errors.New("model path is empty")
	}
	st, err := os.Stat(c.Model)
	if err != nil {
		return QuickTuneResult{}, fmt.Errorf("model file: %w", err)
	}
	framework := library.FrameworkOf(c.Binary)
	buildTag := library.VersionOf(c.Binary)
	if buildTag == "" {
		buildTag = filepath.Base(filepath.Dir(c.Binary))
	}
	all := m.lanes.gpuInfo()
	cat, flagErr := m.lanes.flags.List(ctx, c.Binary, library.ExpandEnv(summary.Env))
	warnings := []string{}
	if flagErr != nil {
		warnings = append(warnings, "could not read llama-server --help: "+flagErr.Error())
	}
	targets, err := m.tuneTargets(ctx, c, summary.Env, all)
	if err != nil {
		return QuickTuneResult{}, err
	}
	if len(targets) == 0 {
		return QuickTuneResult{}, errors.New("the model has no mapped discrete GPU targets; integrated GPUs are excluded")
	}
	ctxSize := c.Ctx
	if ctxSize <= 0 {
		ctxSize = defaultCtx
	}
	split := parseTuneSplit(c.TensorSplit)
	est, err := estimator.Estimate(estimator.Request{Model: c.Model, MMProj: c.MMProj, Ctx: ctxSize, KVTypeK: c.KV, KVTypeV: c.KVV, FlashAttn: strings.ToLower(c.FlashAttn) != "off", Split: split})
	if err != nil {
		return QuickTuneResult{}, fmt.Errorf("estimate: %w", err)
	}
	expertLayers, expertMiB := 0, 0
	if est.ExpertCount > 0 {
		expertLayers, expertMiB, _ = estimator.ExpertLayers(c.Model)
	}
	correctedEstimate := append([]int(nil), est.PerGPUMiB...)
	correction := m.lanes.correction(framework)
	for i := range correctedEstimate {
		correctedEstimate[i] = calibration.ApplyMiB(correctedEstimate[i], correction)
	}
	regime := tune.Classify(tune.RegimeInput{EstimateMiB: correctedEstimate, GPUs: targetGPUs(targets), FullOnGPU: est.FullOnGPU, ExpertCount: est.ExpertCount, ExpertLayerMiB: expertMiB})
	if regime.Regime == tune.DoesNotFit {
		return QuickTuneResult{ModelID: id, Regime: regime.Regime, RegimeReason: regime.Reason, Warnings: warnings}, nil
	}

	seed := tuneCandidate(c)
	seed.TensorSplit = split
	fitParams := filepath.Join(filepath.Dir(c.Binary), "llama-fit-params.exe")
	if _, statErr := os.Stat(fitParams); statErr == nil {
		if parsed, parseErr := runFitParams(ctx, fitParams, c.Model, ctxSize); parseErr == nil {
			if len(parsed.TensorSplit) == len(targets) {
				seed.TensorSplit = parsed.TensorSplit
			}
			if parsed.MainGPU >= 0 {
				seed.MainGPU = parsed.MainGPU
			}
			seed.OverrideTensor = parsed.OverrideTensor
		} else {
			warnings = append(warnings, "llama-fit-params seed unavailable: "+parseErr.Error())
		}
	} else {
		warnings = append(warnings, "llama-fit-params is not installed; seed came from placement and fit")
	}
	supports := map[string]bool{}
	for _, f := range cat {
		for _, n := range f.Names {
			supports[n] = true
		}
	}
	if len(cat) > 0 {
		for _, flag := range []string{"-ts", "-mg", "-ot", "-ub", "--n-cpu-moe"} {
			if !supports[flag] && !supports[canonicalAlias(flag)] {
				warnings = append(warnings, flag+" is not supported by this build and was dropped")
			}
		}
	}
	if regime.Regime == tune.MoESpill && len(cat) > 0 && !supports["-ncmoe"] && !supports["--n-cpu-moe"] {
		return QuickTuneResult{ModelID: id, Regime: regime.Regime, RegimeReason: "this build cannot vary --n-cpu-moe", Warnings: warnings}, nil
	}
	if len(cat) > 0 && !supports["--fit"] && !supports["-fit"] {
		warnings = append(warnings, "--fit off is not supported by this build; the temporary server may use its default fit mode")
	}
	grid := tune.Grid(tune.GridInput{Seed: seed, Regime: regime.Regime, GPUCount: len(targets), Supports: supports})
	defaultCandidate := tuneCandidate(c)
	defaultCandidate.TensorSplit = split
	if defaultCandidate.Ubatch <= 0 {
		defaultCandidate.Ubatch = 512
	}
	runner := &llamaTuneRunner{models: m, binary: c.Binary, baseCmd: c, env: library.ExpandEnv(summary.Env), ctxSize: ctxSize, targets: targets, supports: supports}
	defer runner.Close()
	engine := tune.Engine{Runner: runner, Repeats: 3, Progress: func(p tune.Progress) {
		m.emitTune(QuickTuneProgress{ModelID: id, State: "running", Config: p.Config, Configs: p.Configs, Run: p.Run, Repeats: p.Repeats, Message: p.Message})
	}, Fits: func(candidate tune.Candidate) (bool, []int) {
		return m.tuneCandidateFits(candidate, c, targets, ctxSize, expertLayers, expertMiB)
	}}
	out, err := engine.Run(ctx, defaultCandidate, grid)
	if err != nil {
		return QuickTuneResult{}, err
	}
	for _, skipped := range out.Skipped {
		warnings = append(warnings, "skipped a candidate: "+skipped)
	}
	fp := tune.Fingerprint{BuildTag: buildTag, Backend: framework, OS: runtime.GOOS + "/" + runtime.GOARCH, ModelPath: c.Model, ModelSize: st.Size(), ModelMTime: st.ModTime()}
	for _, target := range targets {
		fp.GPUIdentities = append(fp.GPUIdentities, target.gpu.Identity)
		fp.DriverVersions = append(fp.DriverVersions, target.physical.DriverVersion)
	}
	flags := tune.RenderSupported(out.Best, supports)
	result := QuickTuneResult{ModelID: id, Fingerprint: fp, FingerprintState: string(tune.FingerprintCurrent), CurrentBuildTag: fp.BuildTag, Regime: regime.Regime, RegimeReason: regime.Reason, Default: out.DefaultScore, Best: out.BestScore, Candidate: out.Best, Flags: flags, Improved: out.Improved, Reason: out.Reason, Headroom: targetGPUs(targets), Quality: out.Quality, Warnings: warnings, PreviousCmd: summary.Cmd}
	for i, free := range out.BestVRAMMiB {
		if i < len(result.Headroom) && free > 0 {
			result.Headroom[i].FreeMiB = free
		}
	}
	for i := range result.Headroom {
		result.Headroom[i].MarginMiB = max(0, result.Headroom[i].FreeMiB-result.Headroom[i].Headroom)
	}
	m.tuneMu.Lock()
	m.ensureTuneHistory()
	if m.tuneRun != nil && m.tuneRun.status.Result == nil {
		m.tuneRun.status.Result = &result
	}
	m.tuneMu.Unlock()
	_ = expertLayers
	return result, nil
}

func targetGPUs(in []tuneTarget) []tune.GPU {
	out := make([]tune.GPU, len(in))
	for i, x := range in {
		out[i] = x.gpu
	}
	return out
}

func (m *ModelsService) tuneTargets(ctx context.Context, c lanes.Cmd, env []string, all []gpu.GPU) ([]tuneTarget, error) {
	refreshCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	ds, err := m.lanes.refreshDevices(refreshCtx, c.Binary, library.ExpandEnv(env))
	if err != nil {
		return nil, err
	}
	mapped := devices.Match(all, ds)
	byIndex := map[int]gpu.GPU{}
	for _, g := range all {
		byIndex[g.Index] = g
	}
	byName := map[string]devices.Mapped{}
	for _, d := range mapped {
		byName[d.Name] = d
	}
	free := m.freeMiB()
	var out []tuneTarget
	for _, name := range c.Devices {
		d, ok := byName[name]
		if !ok || d.GPU < 0 {
			continue
		}
		g := byIndex[d.GPU]
		if g.Integrated {
			continue
		}
		p := m.lanes.gpuPreference(g)
		available := free[g.Index]
		out = append(out, tuneTarget{gpu: tune.GPU{Index: g.Index, Identity: gpu.IdentityOf(g), Name: g.Name, FreeMiB: available, Headroom: p.HeadroomMiB, Known: available > 0, Integrated: g.Integrated}, physical: g, device: name})
	}
	return out, nil
}

func (m *ModelsService) tuneCandidateFits(candidate tune.Candidate, c lanes.Cmd, targets []tuneTarget, ctxSize, expertLayers, expertMiB int) (bool, []int) {
	split := candidate.TensorSplit
	if len(split) == 0 && len(targets) > 1 {
		split = equalTuneSplit(len(targets))
	}
	kvK, kvV, flash := candidate.KV, candidate.KVV, candidate.FlashAttn
	if kvK == "" {
		kvK = c.KV
	}
	if kvV == "" {
		kvV = c.KVV
	}
	if flash == "" {
		flash = c.FlashAttn
	}
	est, err := estimator.Estimate(estimator.Request{Model: c.Model, MMProj: c.MMProj, Ctx: ctxSize, KVTypeK: kvK, KVTypeV: kvV, FlashAttn: strings.ToLower(flash) != "off", Split: split})
	if err != nil || len(est.PerGPUMiB) != len(targets) {
		return false, nil
	}
	need := append([]int(nil), est.PerGPUMiB...)
	for i := range need {
		need[i] = max(0, need[i]-candidate.CPUMoE*expertMiB)
	}
	fitTargets := make([]fitcheck.Target, len(targets))
	for i, t := range targets {
		fitTargets[i] = fitcheck.Target{GPU: t.gpu.Index, Identity: t.gpu.Identity, Name: t.gpu.Name, FreeMiB: t.gpu.FreeMiB, HeadroomMiB: t.gpu.Headroom, Integrated: t.gpu.Integrated, Known: true}
	}
	r := fitcheck.Check(fitcheck.Input{EstimateMiB: need, Split: split, Context: ctxSize, Correction: m.lanes.correction(library.FrameworkOf(c.Binary)), Targets: fitTargets})
	if r.Overall == fitcheck.WontFit {
		return false, need
	}
	return true, need
}

func parseTuneSplit(raw string) []int {
	if raw == "" {
		return nil
	}
	var out []int
	for _, s := range strings.Split(raw, ",") {
		n, err := strconv.Atoi(strings.TrimSpace(s))
		if err != nil || n <= 0 {
			return nil
		}
		out = append(out, n)
	}
	return out
}
func equalTuneSplit(n int) []int {
	out := make([]int, n)
	for i := range out {
		out[i] = 100 / n
	}
	for i := 0; i < 100%n; i++ {
		out[i]++
	}
	return out
}
func mainGPU(c lanes.Cmd) int {
	if len(c.Devices) <= 1 {
		return -1
	}
	if c.MainGPU >= 0 {
		return c.MainGPU
	}
	return 0
}

func tuneCandidate(c lanes.Cmd) tune.Candidate {
	return tune.Candidate{TensorSplit: parseTuneSplit(c.TensorSplit), Context: c.Ctx, Batch: c.Batch, Ubatch: c.UBatch, CPUMoE: c.CPUMoE, Threads: c.Threads, CacheRAM: c.CacheRam, CacheRAMSet: c.HasCacheRam(), KV: c.KV, KVV: c.KVV, FlashAttn: c.FlashAttn, MainGPU: mainGPU(c), OverrideTensor: append([]string(nil), c.OverrideTensor...), DraftType: firstTuneArgValue(c.Args, "--spec-type", "--draft-type"), DraftMax: firstTuneArgInt(c.Args, "--spec-draft-n-max", "--draft-max")}
}

func firstTuneArgValue(args []string, flags ...string) string {
	for _, flag := range flags {
		if value := tuneArgValue(args, flag); value != "" {
			return value
		}
	}
	return ""
}

func firstTuneArgInt(args []string, flags ...string) int {
	for _, flag := range flags {
		if value := tuneArgInt(args, flag); value > 0 {
			return value
		}
	}
	return 0
}

func tuneArgValue(args []string, flag string) string {
	for i, arg := range args {
		if arg == flag && i+1 < len(args) {
			return args[i+1]
		}
		if strings.HasPrefix(arg, flag+"=") {
			return strings.TrimPrefix(arg, flag+"=")
		}
	}
	return ""
}

func tuneArgInt(args []string, flag string) int {
	n, _ := strconv.Atoi(tuneArgValue(args, flag))
	return n
}
func canonicalAlias(flag string) string {
	return map[string]string{"-ub": "--ubatch-size", "--n-cpu-moe": "-ncmoe", "-ts": "--tensor-split", "-mg": "--main-gpu", "-ot": "--override-tensor"}[flag]
}

func runFitParams(ctx context.Context, exe, model string, contextSize int) (tune.FitParams, error) {
	fitCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(fitCtx, exe, "-m", model, "-c", strconv.Itoa(contextSize))
	out, err := cmd.CombinedOutput()
	if err != nil {
		return tune.FitParams{}, err
	}
	parsed := tune.ParseFitParams(string(out))
	if len(parsed.TensorSplit) == 0 && parsed.MainGPU < 0 && len(parsed.OverrideTensor) == 0 {
		return tune.FitParams{}, errors.New("output contained no recognised placement flags")
	}
	return parsed, nil
}

func (m *ModelsService) ensureTuneHistory() {
	if m.tuneHistory != nil {
		return
	}
	dir, err := os.UserCacheDir()
	if err != nil {
		return
	}
	h, err := tune.OpenHistory(filepath.Join(dir, "Packstring", "tune-history.json"))
	if err == nil {
		m.tuneHistory = h
	}
}

func (m *ModelsService) QuickTuneHistory(id string) []tune.Version {
	m.tuneMu.Lock()
	defer m.tuneMu.Unlock()
	m.ensureTuneHistory()
	return m.tuneHistory.List(id)
}

func (m *ModelsService) QuickTunePreview(id string) (ConfigPreview, error) {
	m.tuneMu.Lock()
	defer m.tuneMu.Unlock()
	if m.tuneRun == nil || m.tuneRun.status.Result == nil {
		return ConfigPreview{}, errors.New("no quick tune result")
	}
	r := *m.tuneRun.status.Result
	if r.ModelID != id {
		return ConfigPreview{}, errors.New("the latest quick tune belongs to another model")
	}
	if current, err := m.currentTuneFingerprint(id); err == nil {
		r.FingerprintState = string(tune.CompareFingerprint(r.Fingerprint, current))
		r.Stale = r.FingerprintState == string(tune.FingerprintStale)
		r.CurrentBuildTag = current.BuildTag
		m.tuneRun.status.Result.Stale = r.Stale
	}
	if r.Stale {
		return ConfigPreview{}, errors.New("quick tune result is stale; run it again")
	}
	d, s, c, err := m.tunedModel(id)
	if err != nil {
		return ConfigPreview{}, err
	}
	cmd, err := rewriteQuickCmd(s.Cmd, c, r.Candidate)
	if err != nil {
		return ConfigPreview{}, err
	}
	text, err := configstore.SetValue(d.Text, []string{"models", id, "cmd"}, cmd)
	if err != nil {
		return ConfigPreview{}, err
	}
	return ConfigPreview{Current: d.Text, Text: normalizeConfigText(text), BaseHash: d.Hash, ID: id, Notes: []string{"applies Quick tune flags to " + filepath.Base(c.Model)}, Warnings: append([]string(nil), r.Warnings...)}, nil
}

func (m *ModelsService) SaveQuickTune(id string, p ConfigPreview) TuneResult {
	res := m.SaveTune(id, p)
	if !res.Tuned {
		return res
	}
	m.tuneMu.Lock()
	defer m.tuneMu.Unlock()
	if m.tuneRun == nil || m.tuneRun.status.Result == nil {
		return res
	}
	m.ensureTuneHistory()
	if m.tuneHistory == nil {
		res.Error = "tune history is unavailable"
		res.Tuned = false
		return res
	}
	r := *m.tuneRun.status.Result
	rCmd := p.Text
	if models, err := configstore.Models(p.Text); err == nil {
		for _, model := range models {
			if model.ID == id {
				rCmd = model.Cmd
				break
			}
		}
	}
	if err := m.tuneHistory.Add(id, tune.Version{Fingerprint: r.Fingerprint, Flags: r.Flags, Score: r.Best, Default: r.Default, PreviousCmd: r.PreviousCmd, Cmd: rCmd}); err != nil {
		res.Warnings = append(res.Warnings, "could not save tune history: "+err.Error())
	}
	return res
}

func (m *ModelsService) QuickTuneRollbackPreview(id string, historyIndex int) (ConfigPreview, error) {
	m.tuneMu.Lock()
	m.ensureTuneHistory()
	if m.tuneHistory == nil {
		m.tuneMu.Unlock()
		return ConfigPreview{}, errors.New("tune history is unavailable")
	}
	versions := m.tuneHistory.List(id)
	m.tuneMu.Unlock()
	if historyIndex < 0 || historyIndex >= len(versions) {
		return ConfigPreview{}, errors.New("unknown tune history version")
	}
	d, _, c, err := m.tunedModel(id)
	if err != nil {
		return ConfigPreview{}, err
	}
	text, err := configstore.SetValue(d.Text, []string{"models", id, "cmd"}, versions[historyIndex].PreviousCmd)
	if err != nil {
		return ConfigPreview{}, err
	}
	return ConfigPreview{Current: d.Text, Text: normalizeConfigText(text), BaseHash: d.Hash, ID: id,
		Notes:    []string{"rolls back the Quick tune for " + filepath.Base(c.Model)},
		Warnings: []string{"This restores the command recorded before the selected tune was applied."}}, nil
}

func rewriteQuickCmd(raw string, c lanes.Cmd, candidate tune.Candidate) (string, error) {
	// Every owned flag is stripped below, so a value the candidate leaves
	// empty (an older saved tune, or a knob the tuner did not touch) keeps
	// the command's current value instead of being dropped.
	current := tuneCandidate(c)
	if candidate.Context <= 0 {
		candidate.Context = current.Context
	}
	if candidate.Batch <= 0 {
		candidate.Batch = current.Batch
	}
	if candidate.Threads <= 0 {
		candidate.Threads = current.Threads
	}
	if candidate.CacheRAM <= 0 && !candidate.CacheRAMSet {
		candidate.CacheRAM = current.CacheRAM
		candidate.CacheRAMSet = current.CacheRAMSet
	}
	if candidate.KV == "" {
		candidate.KV = current.KV
	}
	if candidate.KVV == "" {
		candidate.KVV = current.KVV
	}
	if candidate.FlashAttn == "" {
		candidate.FlashAttn = current.FlashAttn
	}
	if candidate.DraftType == "" {
		candidate.DraftType = current.DraftType
	}
	if candidate.DraftMax <= 0 {
		candidate.DraftMax = current.DraftMax
	}
	kept := append([]string{c.Binary}, stripArgs(c.Args, tunedFlags)...)
	kept = append(kept, tune.Render(candidate)...)
	return quoteTuneArgs(kept), nil
}

// tunedFlags are the flags Quick tune owns. They are removed from the base
// command before the candidate's values are added, so a flag is never given
// twice (a repeated -ot would add to the first instead of replacing it).
var tunedFlags = map[string]bool{"-c": true, "--ctx-size": true, "-ts": true, "--tensor-split": true, "-mg": true, "--main-gpu": true, "-ot": true, "--override-tensor": true, "-b": true, "--batch-size": true, "-ub": true, "--ubatch-size": true, "-ncmoe": true, "--n-cpu-moe": true, "-t": true, "--threads": true, "--cache-ram": true, "-ctk": true, "--cache-type-k": true, "-ctv": true, "--cache-type-v": true, "-fa": true, "--flash-attn": true, "--spec-type": true, "--draft-type": true, "--spec-draft-n-max": true, "--draft-max": true}

var tuneCompletionClient = &http.Client{Timeout: 2 * time.Minute}

// stripArgs drops each flag in drop together with its value.
func stripArgs(args []string, drop map[string]bool) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		flag := strings.SplitN(args[i], "=", 2)[0]
		if !drop[flag] {
			out = append(out, args[i])
			continue
		}
		if !strings.Contains(args[i], "=") && i+1 < len(args) {
			i++
		}
	}
	return out
}

func quoteTuneArgs(args []string) string {
	out := make([]string, len(args))
	for i, a := range args {
		if strings.ContainsAny(a, " \t") && !(strings.HasPrefix(a, `"`) && strings.HasSuffix(a, `"`)) {
			out[i] = `"` + a + `"`
		} else {
			out[i] = a
		}
	}
	return strings.Join(out, " ")
}

type llamaTuneRunner struct {
	models   *ModelsService
	binary   string
	baseCmd  lanes.Cmd
	env      []string
	ctxSize  int
	targets  []tuneTarget
	supports map[string]bool

	// One temporary server serves every repeat of a candidate, so each
	// config loads the model once rather than once per run.
	cmd  *exec.Cmd
	key  string
	base string
	fit  string
}

// tunePrompt is long enough (roughly 400 tokens) to give a usable prompt
// speed. cache_prompt is off so repeats on one server don't reuse it.
var tunePrompt = strings.Repeat("Packstring measures how fast this model reads a prompt and writes a reply on the GPUs it was given. ", 20) + "Reply with a short numbered list of ten colours."

// Close stops the temporary server, if one is running.
func (r *llamaTuneRunner) Close() {
	if r.cmd == nil {
		return
	}
	if r.cmd.Process != nil {
		if err := procs.KillTree(r.cmd.Process.Pid); err != nil {
			_ = r.cmd.Process.Kill()
		}
	}
	_ = r.cmd.Wait()
	r.cmd, r.key, r.base, r.fit = nil, "", "", ""
}

func (r *llamaTuneRunner) start(ctx context.Context, candidate tune.Candidate) error {
	return r.startMode(ctx, candidate, "off")
}

func (r *llamaTuneRunner) startMode(ctx context.Context, candidate tune.Candidate, fit string) error {
	// Key on the context the server really starts with, so a server
	// started for one context size is never reused for another.
	actualCtx := r.ctxSize
	if candidate.Context > 0 {
		actualCtx = candidate.Context
	}
	key := fmt.Sprintf("%q|ctx=%d|fit=%s", tune.RenderSupported(candidate, r.supports), actualCtx, fit)
	if r.cmd != nil && r.key == key && r.fit == fit {
		return nil
	}
	r.Close()
	port, err := freeTunePort()
	if err != nil {
		return err
	}
	args := tuneServerArgsWithFit(r.baseCmd, candidate, port, r.ctxSize, r.supports, fit)
	// Not CommandContext: Close owns the process tree, and a cancel must
	// still go through KillTree.
	cmd := exec.Command(r.binary, args...)
	cmd.Env = append(os.Environ(), r.env...)
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	procs.HideWindow(cmd)
	if err := cmd.Start(); err != nil {
		return err
	}
	r.cmd, r.key, r.base, r.fit = cmd, key, fmt.Sprintf("http://127.0.0.1:%d", port), fit
	if err := waitTuneHealth(ctx, r.base); err != nil {
		r.Close()
		return err
	}
	return nil
}

// Run scores one candidate. The engine treats context errors as the user
// cancelling, so a timeout inside this run (a slow load or reply) is returned
// as a plain error unless the tune's own context has ended: the engine then
// skips this candidate instead of stopping the tune.
func (r *llamaTuneRunner) Run(ctx context.Context, candidate tune.Candidate, run int) (tune.Run, error) {
	out, err := r.runWorkload(ctx, candidate, run, tunePrompt, 128)
	if err != nil && ctx.Err() == nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
		return tune.Run{}, fmt.Errorf("candidate timed out: %v", err)
	}
	return out, err
}

func (r *llamaTuneRunner) run(ctx context.Context, candidate tune.Candidate, _ int) (tune.Run, error) {
	return r.runWorkload(ctx, candidate, 0, tunePrompt, 128)
}

func (r *llamaTuneRunner) runWorkload(ctx context.Context, candidate tune.Candidate, _ int, prompt string, generated int) (tune.Run, error) {
	base, remaining, err := r.prepare(ctx, candidate)
	if err != nil {
		return tune.Run{}, err
	}
	return completeTuneRun(ctx, base, remaining, prompt, generated, false)
}

// prepare starts (or reuses) the candidate's server and checks VRAM
// headroom. It changes runner state, so only one goroutine may call it.
func (r *llamaTuneRunner) prepare(ctx context.Context, candidate tune.Candidate) (string, []int, error) {
	return r.prepareMode(ctx, candidate, "off")
}

func (r *llamaTuneRunner) prepareMode(ctx context.Context, candidate tune.Candidate, fit string) (string, []int, error) {
	if err := r.startMode(ctx, candidate, fit); err != nil {
		return "", nil, err
	}
	base := r.base
	free := r.models.freeMiB()
	remaining := make([]int, len(r.targets))
	for _, target := range r.targets {
		if left, ok := free[target.gpu.Index]; ok {
			for i, candidate := range r.targets {
				if candidate.gpu.Index == target.gpu.Index {
					remaining[i] = left
				}
			}
		}
		if left, ok := free[target.gpu.Index]; ok && left > 0 && left < target.gpu.Headroom {
			return "", nil, fmt.Errorf("%s left only %d MiB of its %d MiB headroom", target.gpu.Name, left, target.gpu.Headroom)
		}
	}
	return base, remaining, nil
}

// completeTuneRun sends one completion to a running server. It reads no
// runner state, so Serve profiles can call it from several goroutines.
// allowLimit accepts a reply that stopped at n_predict, which is expected
// when replaying a workload's reply length.
func completeTuneRun(ctx context.Context, base string, remaining []int, prompt string, generated int, allowLimit bool) (tune.Run, error) {
	payload := map[string]any{"prompt": prompt, "n_predict": generated, "temperature": 0, "seed": 172, "stream": false, "cache_prompt": false}
	b, _ := json.Marshal(payload)
	requestCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(requestCtx, http.MethodPost, base+"/completion", bytes.NewReader(b))
	if err != nil {
		return tune.Run{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := tuneCompletionClient.Do(req)
	if err != nil {
		return tune.Run{}, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode/100 != 2 {
		return tune.Run{}, fmt.Errorf("completion returned %s", resp.Status)
	}
	var decoded struct {
		Content   string `json:"content"`
		StopType  string `json:"stop_type"`
		Truncated bool   `json:"truncated"`
		Timings   struct {
			PromptPerSecond     float64 `json:"prompt_per_second"`
			PredictedPerSecond  float64 `json:"predicted_per_second"`
			GenerationPerSecond float64 `json:"generation_per_second"`
		} `json:"timings"`
	}
	if err := json.Unmarshal(body, &decoded); err != nil {
		return tune.Run{}, err
	}
	if decoded.Truncated || !allowLimit && (strings.EqualFold(decoded.StopType, "limit") || strings.EqualFold(decoded.StopType, "length")) {
		return tune.Run{}, errors.New("completion did not finish normally")
	}
	gen := decoded.Timings.PredictedPerSecond
	if gen <= 0 {
		gen = decoded.Timings.GenerationPerSecond
	}
	if decoded.Timings.PromptPerSecond <= 0 || gen <= 0 {
		return tune.Run{}, errors.New("completion response had no timings")
	}
	return tune.Run{PromptTokS: decoded.Timings.PromptPerSecond, GenerationTokS: gen, Output: decoded.Content, VRAMMiB: remaining}, nil
}

func (r *llamaTuneRunner) RunProfile(ctx context.Context, candidate tune.Candidate, profile tune.WorkloadProfile, _ int) (tune.Run, error) {
	base, remaining, err := r.prepare(ctx, candidate)
	if err != nil {
		return tune.Run{}, err
	}
	return completeTuneProfile(ctx, base, remaining, profile)
}

func completeTuneProfile(ctx context.Context, base string, remaining []int, profile tune.WorkloadProfile) (tune.Run, error) {
	prompt := tune.BuildLongPrompt(profile.Prompt)
	if profile.Slots <= 1 {
		return completeTuneRun(ctx, base, remaining, prompt, profile.Generated, true)
	}
	// Each slot sends its own request to the one server; speeds are summed
	// so the result is the aggregate throughput across slots.
	runs := make([]tune.Run, profile.Slots)
	errs := make([]error, profile.Slots)
	var wg sync.WaitGroup
	for slot := range profile.Slots {
		wg.Add(1)
		go func() {
			defer wg.Done()
			runs[slot], errs[slot] = completeTuneRun(ctx, base, remaining, prompt, profile.Generated, true)
		}()
	}
	wg.Wait()
	var combined tune.Run
	for slot := range profile.Slots {
		if errs[slot] != nil {
			return tune.Run{}, errs[slot]
		}
		if ok, reason := tune.QualityCheck(runs[slot].Output); !ok {
			return tune.Run{}, errors.New(reason)
		}
		combined.PromptTokS += runs[slot].PromptTokS
		combined.GenerationTokS += runs[slot].GenerationTokS
		if combined.Output == "" {
			combined.Output = runs[slot].Output
		}
	}
	combined.VRAMMiB = remaining
	return combined, nil
}

func (r *llamaTuneRunner) RunFitProfile(ctx context.Context, candidate tune.Candidate, profile tune.WorkloadProfile) (tune.Run, error) {
	base, remaining, err := r.prepareMode(ctx, candidate, "on")
	if err != nil {
		return tune.Run{}, err
	}
	return completeTuneProfile(ctx, base, remaining, profile)
}

func (r *llamaTuneRunner) ProbeContext(ctx context.Context, candidate tune.Candidate, contextSize int) error {
	old := r.ctxSize
	r.ctxSize = contextSize
	defer func() { r.ctxSize = old }()
	candidate.Context = 0
	// Leave room for the reply and the chat wrapper.
	run, err := r.runWorkload(ctx, candidate, 1, tune.BuildLongPrompt(contextSize*9/10), 32)
	if err == nil && strings.TrimSpace(run.Output) == "" {
		return errors.New("context probe returned an empty answer")
	}
	return err
}

func (r *llamaTuneRunner) Needle(ctx context.Context, candidate tune.Candidate, contextSize int, needle string, depth float64) (string, error) {
	old := r.ctxSize
	r.ctxSize = contextSize
	defer func() { r.ctxSize = old }()
	candidate.Context = contextSize
	run, err := r.runWorkload(ctx, candidate, 1, tune.BuildNeedlePrompt(contextSize*9/10, needle, depth), 32)
	if err != nil {
		return "", err
	}
	return run.Output, nil
}

// ToolCall checks the candidate's temporary server, so the gate measures the
// same flags as the throughput run rather than the saved config.
func (r *llamaTuneRunner) ToolCall(ctx context.Context, candidate tune.Candidate) error {
	if err := r.start(ctx, candidate); err != nil {
		return err
	}
	payload := map[string]any{"messages": []map[string]string{{"role": "user", "content": "What is the weather in Paris? Use the get_weather tool."}}, "tools": []map[string]any{{"type": "function", "function": map[string]any{"name": "get_weather", "description": "Get the weather for a city", "parameters": map[string]any{"type": "object", "properties": map[string]any{"city": map[string]string{"type": "string"}}, "required": []string{"city"}}}}}, "tool_choice": "auto", "temperature": 0, "max_tokens": 128, "stream": false}
	b, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	requestCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(requestCtx, http.MethodPost, r.base+"/v1/chat/completions", bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := tuneCompletionClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("tool call returned %s", resp.Status)
	}
	checked := toolcall.CheckReply(body, "get_weather")
	if !checked.Passed {
		return errors.New(checked.Message)
	}
	return nil
}

func tuneServerArgs(base lanes.Cmd, candidate tune.Candidate, port, ctxSize int, supports map[string]bool) []string {
	return tuneServerArgsWithFit(base, candidate, port, ctxSize, supports, "off")
}

func tuneServerArgsWithFit(base lanes.Cmd, candidate tune.Candidate, port, ctxSize int, supports map[string]bool, fit string) []string {
	drop := map[string]bool{"--port": true, "-p": true, "-c": true, "--ctx-size": true, "--fit": true, "-fit": true}
	for flag := range tunedFlags {
		drop[flag] = true
	}
	out := stripArgs(base.Args, drop)
	if candidate.Context > 0 {
		ctxSize = candidate.Context
	}
	out = append(out, "--port", strconv.Itoa(port), "-c", strconv.Itoa(ctxSize))
	if len(supports) == 0 || supports["--fit"] || supports["-fit"] {
		flag := "--fit"
		if len(supports) > 0 && !supports["--fit"] && supports["-fit"] {
			flag = "-fit"
		}
		out = append(out, flag, fit)
	}
	serverCandidate := candidate
	serverCandidate.Context = 0 // context is already appended above
	return append(out, tune.RenderSupported(serverCandidate, supports)...)
}
func freeTunePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}
func waitTuneHealth(ctx context.Context, base string) error {
	healthCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	client := &http.Client{Timeout: 10 * time.Second}
	for {
		req, err := http.NewRequestWithContext(healthCtx, http.MethodGet, base+"/health", nil)
		if err != nil {
			return err
		}
		resp, err := client.Do(req)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode/100 == 2 {
				return nil
			}
		}
		select {
		case <-healthCtx.Done():
			if err := ctx.Err(); err != nil {
				return err
			}
			return errors.New("temporary llama-server did not become healthy")
		case <-tick.C:
		}
	}
}
