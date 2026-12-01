package main

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"

	"github.com/packstring/packstring/internal/configstore"
	"github.com/packstring/packstring/internal/estimator"
	"github.com/packstring/packstring/internal/lanes"
	"github.com/packstring/packstring/internal/library"
	"github.com/packstring/packstring/internal/tune"
)

const DeepTuneProgressEvent = "tune:deep-progress"

func init() { application.RegisterEvent[DeepTuneProgress](DeepTuneProgressEvent) }

type DeepTuneProgress struct {
	ModelID          string `json:"modelID"`
	State            string `json:"state"`
	Stage            string `json:"stage"`
	Completed        int    `json:"completed"`
	Total            int    `json:"total"`
	Runs             int    `json:"runs"`
	ElapsedSeconds   int    `json:"elapsedSeconds"`
	EstimatedSeconds int    `json:"estimatedSeconds"`
	Message          string `json:"message"`
	Error            string `json:"error"`
}

type DeepProfileResult struct {
	Name           string     `json:"name"`
	Prompt         int        `json:"prompt"`
	Generated      int        `json:"generated"`
	Slots          int        `json:"slots"`
	Current        tune.Score `json:"current"`
	Best           tune.Score `json:"best"`
	GainGeneration float64    `json:"gainGeneration"`
	AggregateTokS  float64    `json:"aggregateTokS"`
	// CurrentTokS and BestTokS are the profile's effective tok/s (see
	// tune.ProfileTokS); GainPercent compares them.
	CurrentTokS float64 `json:"currentTokS"`
	BestTokS    float64 `json:"bestTokS"`
	GainPercent float64 `json:"gainPercent"`
}

type DeepTuneResult struct {
	ModelID          string              `json:"modelID"`
	Fingerprint      tune.Fingerprint    `json:"fingerprint"`
	FingerprintState string              `json:"fingerprintState"`
	Stale            bool                `json:"stale"`
	CurrentBuildTag  string              `json:"currentBuildTag"`
	SelectedProfile  string              `json:"selectedProfile"`
	Profiles         []DeepProfileResult `json:"profiles"`
	Candidate        tune.Candidate      `json:"candidate"`
	Flags            []string            `json:"flags"`
	DroppedKnobs     []string            `json:"droppedKnobs"`
	MaxContext       int                 `json:"maxContext"`
	Runs             int                 `json:"runs"`
	DurationSeconds  int                 `json:"durationSeconds"`
	Warnings         []string            `json:"warnings"`
	PreviousCmd      string              `json:"previousCmd"`
}

type DeepTuneStatus struct {
	State    string           `json:"state"`
	Result   *DeepTuneResult  `json:"result,omitempty"`
	Error    string           `json:"error"`
	Progress DeepTuneProgress `json:"progress"`
}

type deepTuneRun struct {
	cancel         context.CancelFunc
	status         DeepTuneStatus
	staleCheckedAt time.Time
}

func (m *ModelsService) StartDeepTune(id, profile string, unloadConfirmed bool) error {
	if profile == "" {
		profile = "Chat"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Hour)
	run := &deepTuneRun{cancel: cancel, status: DeepTuneStatus{State: "running", Progress: DeepTuneProgress{ModelID: id, State: "running", Stage: "starting", EstimatedSeconds: 3600, Message: "Preparing deep tune"}}}
	m.tuneMu.Lock()
	if (m.tuneRun != nil && m.tuneRun.status.State == "running") || (m.deepRun != nil && m.deepRun.status.State == "running") {
		m.tuneMu.Unlock()
		cancel()
		return errors.New("a tune is already running")
	}
	previous := m.deepRun
	m.deepRun = run
	m.tuneMu.Unlock()
	release := func(err error) error {
		cancel()
		m.tuneMu.Lock()
		if m.deepRun == run {
			m.deepRun = previous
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
	go m.runDeepTune(ctx, id, profile, run)
	return nil
}

func (m *ModelsService) CancelDeepTune() {
	m.tuneMu.Lock()
	defer m.tuneMu.Unlock()
	if m.deepRun != nil && m.deepRun.cancel != nil {
		m.deepRun.cancel()
	}
}

func (m *ModelsService) DeepTuneStatus() DeepTuneStatus {
	m.tuneMu.Lock()
	if m.deepRun == nil {
		m.tuneMu.Unlock()
		return DeepTuneStatus{State: "idle"}
	}
	run := m.deepRun
	var result *DeepTuneResult
	if run.status.State != "running" && run.status.Result != nil && !run.status.Result.Stale && time.Since(run.staleCheckedAt) > 30*time.Second {
		run.staleCheckedAt = time.Now()
		copy := *run.status.Result
		result = &copy
	}
	status := run.status
	m.tuneMu.Unlock()
	if result != nil {
		if current, err := m.currentTuneFingerprint(result.ModelID); err == nil {
			result.FingerprintState = string(tune.CompareFingerprint(result.Fingerprint, current))
			result.Stale = result.FingerprintState == string(tune.FingerprintStale)
			result.CurrentBuildTag = current.BuildTag
			m.tuneMu.Lock()
			if m.deepRun == run {
				run.status.Result = result
				status = run.status
			}
			m.tuneMu.Unlock()
		}
	}
	return status
}

func (m *ModelsService) emitDeepProgress(progress DeepTuneProgress) {
	m.tuneMu.Lock()
	if m.deepRun != nil {
		m.deepRun.status.Progress = progress
	}
	m.tuneMu.Unlock()
	if app := application.Get(); app != nil {
		app.Event.Emit(DeepTuneProgressEvent, progress)
	}
}

func (m *ModelsService) finishDeep(status DeepTuneStatus) {
	m.tuneMu.Lock()
	if m.deepRun != nil {
		m.deepRun.status = status
	}
	m.tuneMu.Unlock()
}

type deepOption struct {
	knob      tune.Knob
	label     string
	candidate tune.Candidate
}

func (m *ModelsService) runDeepTune(ctx context.Context, id, selectedName string, run *deepTuneRun) {
	started := time.Now()
	defer run.cancel()
	result, err := m.buildAndRunDeepTune(ctx, id, selectedName, started)
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		m.finishDeep(DeepTuneStatus{State: "cancelled", Error: "deep tune cancelled", Progress: DeepTuneProgress{ModelID: id, State: "cancelled", Stage: "cancelled", Message: "Deep tune cancelled"}})
		return
	}
	if err != nil {
		m.finishDeep(DeepTuneStatus{State: "failed", Error: err.Error(), Progress: DeepTuneProgress{ModelID: id, State: "failed", Stage: "failed", Error: err.Error()}})
		return
	}
	m.finishDeep(DeepTuneStatus{State: "finished", Result: &result, Progress: DeepTuneProgress{ModelID: id, State: "finished", Stage: "finished", Runs: result.Runs, Message: "Deep tune complete"}})
}

func (m *ModelsService) buildAndRunDeepTune(ctx context.Context, id, selectedName string, started time.Time) (DeepTuneResult, error) {
	_, summary, c, err := m.tunedModel(id)
	if err != nil {
		return DeepTuneResult{}, err
	}
	if !c.LlamaServer || c.Model == "" {
		return DeepTuneResult{}, errors.New("deep tune supports llama-server models with a model path")
	}
	st, err := os.Stat(c.Model)
	if err != nil {
		return DeepTuneResult{}, fmt.Errorf("model file: %w", err)
	}
	ctxSize := c.Ctx
	if ctxSize <= 0 {
		ctxSize = defaultCtx
	}
	targets, err := m.tuneTargets(ctx, c, summary.Env, m.lanes.gpuInfo())
	if err != nil || len(targets) == 0 {
		if err == nil {
			err = errors.New("the model has no mapped discrete GPU targets")
		}
		return DeepTuneResult{}, err
	}
	cat, flagErr := m.lanes.flags.List(ctx, c.Binary, library.ExpandEnv(summary.Env))
	if flagErr != nil {
		return DeepTuneResult{}, fmt.Errorf("read llama-server flags: %w", flagErr)
	}
	supports := map[string]bool{}
	for _, flag := range cat {
		for _, name := range flag.Names {
			supports[name] = true
		}
	}
	est, err := estimator.Estimate(estimator.Request{Model: c.Model, MMProj: c.MMProj, Ctx: ctxSize, KVTypeK: c.KV, KVTypeV: c.KVV, FlashAttn: strings.ToLower(c.FlashAttn) != "off", Split: parseTuneSplit(c.TensorSplit)})
	if err != nil {
		return DeepTuneResult{}, fmt.Errorf("estimate: %w", err)
	}
	expertLayers, expertMiB := 0, 0
	if est.ExpertCount > 0 {
		expertLayers, expertMiB, _ = estimator.ExpertLayers(c.Model)
	}
	_ = expertLayers
	profiles := tune.BuildProfiles(m.deepHistory(), id)
	progress := func(stage string, completed, total, runs int, message string) {
		elapsed := int(time.Since(started).Seconds())
		estimated := 3600
		if completed > 0 && elapsed > 0 && total > 0 {
			estimated = elapsed * total / completed
		}
		m.emitDeepProgress(DeepTuneProgress{ModelID: id, State: "running", Stage: stage, Completed: completed, Total: total, Runs: runs, ElapsedSeconds: elapsed, EstimatedSeconds: estimated, Message: message})
	}
	selected := profiles[1]
	for _, profile := range profiles {
		if strings.EqualFold(profile.Name, selectedName) || (strings.EqualFold(selectedName, "Serve") && strings.HasPrefix(profile.Name, "Serve ")) {
			selected = profile
		}
	}
	if selectedName != "" {
		found := false
		for _, profile := range profiles {
			if strings.EqualFold(profile.Name, selectedName) || (strings.EqualFold(selectedName, "Serve") && strings.HasPrefix(profile.Name, "Serve ")) {
				found = true
				break
			}
		}
		if !found {
			return DeepTuneResult{}, fmt.Errorf("unknown workload profile %q", selectedName)
		}
	}

	defaultCandidate := tuneCandidate(c)
	defaultCandidate.Context = ctxSize
	if defaultCandidate.Batch <= 0 {
		defaultCandidate.Batch = 512
	}
	if defaultCandidate.Ubatch <= 0 {
		defaultCandidate.Ubatch = 512
	}
	if defaultCandidate.Threads <= 0 {
		defaultCandidate.Threads = 8
	}
	if defaultCandidate.KV == "" {
		defaultCandidate.KV = "f16"
	}
	if defaultCandidate.KVV == "" {
		defaultCandidate.KVV = "f16"
	}
	if defaultCandidate.FlashAttn == "" {
		defaultCandidate.FlashAttn = "auto"
	}
	runner := &llamaTuneRunner{models: m, binary: c.Binary, baseCmd: c, env: library.ExpandEnv(summary.Env), ctxSize: ctxSize, targets: targets, supports: supports}
	defer runner.Close()
	fit := func(candidate tune.Candidate) bool {
		probeCtx := candidate.Context
		if probeCtx <= 0 {
			probeCtx = ctxSize
		}
		ok, _ := m.tuneCandidateFits(candidate, c, targets, probeCtx, expertLayers, expertMiB)
		return ok
	}
	if !fit(defaultCandidate) {
		return DeepTuneResult{}, errors.New("current settings do not fit the mapped GPUs")
	}

	rng := rand.New(rand.NewSource(time.Now().UnixNano()))
	// The first run is intentionally discarded to warm the driver and model.
	if _, err := runner.RunProfile(ctx, defaultCandidate, selected, 0); err != nil {
		return DeepTuneResult{}, fmt.Errorf("warm-up: %w", err)
	}
	baseline, err := deepMeasure(ctx, runner, defaultCandidate, selected, c.ChatTemplate != "" || c.ChatTemplateFile != "")
	if err != nil {
		return DeepTuneResult{}, fmt.Errorf("baseline: %w", err)
	}
	options := deepOptions(defaultCandidate, c, est, supports, len(targets))
	runsTotal := 1 + len(baseline.Runs)
	if len(options) > 1 {
		rng.Shuffle(len(options), func(i, j int) { options[i], options[j] = options[j], options[i] })
	}

	observations := make([]tune.ScreenObservation, 0)
	knobs := uniqueKnobs(options)
	progress("screening", 0, len(knobs), runsTotal, "Screening settings")
	for i, knob := range knobs {
		values := map[string][]tune.Run{}
		for _, option := range options {
			if option.knob != knob || !fit(option.candidate) {
				continue
			}
			runs, runErr := deepMeasureRuns(ctx, runner, option.candidate, selected, c.ChatTemplate != "" || c.ChatTemplateFile != "")
			if runErr != nil && ctx.Err() != nil {
				return DeepTuneResult{}, ctx.Err()
			}
			if runErr == nil {
				runsTotal += len(runs)
				values[option.label] = runs
			}
		}
		observations = append(observations, tune.ScreenObservation{Knob: knob, Baseline: baseline.Runs, Values: values})
		progress("screening", i+1, len(knobs), runsTotal, "Screened "+string(knob))
	}
	decisions := tune.Screen(observations)
	dropped := make([]string, 0)
	kept := map[tune.Knob]bool{}
	for _, decision := range decisions {
		if decision.Dropped {
			dropped = append(dropped, string(decision.Knob))
		} else {
			kept[decision.Knob] = true
		}
	}

	best := defaultCandidate
	bestScore := baseline.Score
	progress("search", 0, len(knobs), runsTotal, "Searching kept settings")
	for i, knob := range knobs {
		if !kept[knob] {
			continue
		}
		candidates := make([]deepOption, 0)
		for _, option := range options {
			if option.knob == knob && fit(option.candidate) {
				option.candidate = mergeDeepCandidate(best, option.candidate, knob)
				candidates = append(candidates, option)
			}
		}
		rng.Shuffle(len(candidates), func(i, j int) { candidates[i], candidates[j] = candidates[j], candidates[i] })
		for _, option := range candidates {
			score, measureErr := deepMeasure(ctx, runner, option.candidate, selected, c.ChatTemplate != "" || c.ChatTemplateFile != "")
			if measureErr != nil {
				if ctx.Err() != nil {
					return DeepTuneResult{}, ctx.Err()
				}
				continue
			}
			runsTotal += score.Score.Runs
			if tune.ProfileTokS(score.Score, selected) > tune.ProfileTokS(bestScore, selected) {
				best, bestScore = option.candidate, score.Score
			}
		}
		progress("search", i+1, len(knobs), runsTotal, "Searched "+string(knob))
	}
	// Refine numeric winners around half the coarse step.
	for _, knob := range []tune.Knob{tune.KnobBatch, tune.KnobUBatch, tune.KnobThreads, tune.KnobDraftMax} {
		if !kept[knob] {
			continue
		}
		value := deepKnobInt(best, knob)
		if value <= 0 {
			continue
		}
		limit := 8192
		if knob == tune.KnobThreads {
			limit = runtime.NumCPU()
		}
		for _, refined := range tune.RefineGrid(value, deepMaxInt(2, value/2), 1, limit) {
			candidate := withDeepKnob(best, knob, refined)
			if !fit(candidate) {
				continue
			}
			score, measureErr := deepMeasure(ctx, runner, candidate, selected, c.ChatTemplate != "" || c.ChatTemplateFile != "")
			if measureErr != nil && ctx.Err() != nil {
				return DeepTuneResult{}, ctx.Err()
			}
			if measureErr == nil {
				runsTotal += score.Score.Runs
				if tune.ProfileTokS(score.Score, selected) > tune.ProfileTokS(bestScore, selected) {
					best, bestScore = candidate, score.Score
				}
			}
		}
	}

	maxContext := ctxSize
	upper := m.deepFitContextUpper(c, targets, best, est.MaxCtx, expertLayers, expertMiB)
	if upper >= 512 {
		progress("context", 0, 1, runsTotal, "Finding maximum context")
		if found, contextErr := tune.FindMaxContext(ctx, upper, est.MaxCtx, func(probeCtx context.Context, size int, _ string) error {
			return runner.ProbeContext(probeCtx, best, size)
		}); contextErr == nil && found > 0 {
			// Reported only. Raising -c to the maximum would cost VRAM and
			// speed the user did not ask for.
			maxContext = found
		}
	}

	if err := ctx.Err(); err != nil {
		return DeepTuneResult{}, err
	}
	profileResults := make([]DeepProfileResult, 0, len(profiles))
	for _, profile := range profiles {
		current := baseline
		if !strings.EqualFold(profile.Name, selected.Name) {
			current, err = deepMeasure(ctx, runner, defaultCandidate, profile, c.ChatTemplate != "" || c.ChatTemplateFile != "")
			if err != nil {
				if ctx.Err() != nil {
					return DeepTuneResult{}, ctx.Err()
				}
				continue
			}
			runsTotal += current.Score.Runs
		}
		bestProfile, bestErr := deepMeasure(ctx, runner, best, profile, c.ChatTemplate != "" || c.ChatTemplateFile != "")
		if bestErr != nil {
			if ctx.Err() != nil {
				return DeepTuneResult{}, ctx.Err()
			}
			continue
		}
		runsTotal += bestProfile.Score.Runs
		profileResults = append(profileResults, DeepProfileResult{Name: profile.Name, Prompt: profile.Prompt, Generated: profile.Generated, Slots: profile.Slots, Current: current.Score, Best: bestProfile.Score, GainGeneration: bestProfile.Score.GenerationTokS - current.Score.GenerationTokS, AggregateTokS: bestProfile.Score.GenerationTokS, CurrentTokS: tune.ProfileTokS(current.Score, profile), BestTokS: tune.ProfileTokS(bestProfile.Score, profile), GainPercent: gainPercent(tune.ProfileTokS(current.Score, profile), tune.ProfileTokS(bestProfile.Score, profile))})
	}

	fp := tune.Fingerprint{BuildTag: library.VersionOf(c.Binary), Backend: library.FrameworkOf(c.Binary), OS: runtime.GOOS + "/" + runtime.GOARCH, ModelPath: c.Model, ModelSize: st.Size(), ModelMTime: st.ModTime()}
	if fp.BuildTag == "" {
		fp.BuildTag = filepath.Base(filepath.Dir(c.Binary))
	}
	for _, target := range targets {
		fp.GPUIdentities = append(fp.GPUIdentities, target.gpu.Identity)
		fp.DriverVersions = append(fp.DriverVersions, target.physical.DriverVersion)
	}
	result := DeepTuneResult{ModelID: id, Fingerprint: fp, FingerprintState: string(tune.FingerprintCurrent), CurrentBuildTag: fp.BuildTag, SelectedProfile: selected.Name, Profiles: profileResults, Candidate: best, Flags: tune.RenderSupported(best, supports), DroppedKnobs: dropped, MaxContext: maxContext, Runs: runsTotal, DurationSeconds: int(time.Since(started).Seconds()), PreviousCmd: summary.Cmd, Warnings: []string{"KLD, needle-in-a-haystack and soak checks are planned for part 2."}}
	m.tuneMu.Lock()
	if m.deepRun != nil {
		m.deepRun.status.Result = &result
	}
	m.tuneMu.Unlock()
	return result, nil
}

func gainPercent(current, best float64) float64 {
	if current <= 0 {
		return 0
	}
	return (best - current) / current * 100
}

type deepMeasured struct {
	Score tune.Score
	Runs  []tune.Run
}

func deepMeasure(ctx context.Context, runner *llamaTuneRunner, candidate tune.Candidate, profile tune.WorkloadProfile, toolGate bool) (deepMeasured, error) {
	runs, err := deepMeasureRuns(ctx, runner, candidate, profile, toolGate)
	if err != nil {
		return deepMeasured{}, err
	}
	score, err := tune.ScoreRuns(runs)
	if err != nil {
		return deepMeasured{}, err
	}
	return deepMeasured{Score: score, Runs: runs}, nil
}

func deepMeasureRuns(ctx context.Context, runner *llamaTuneRunner, candidate tune.Candidate, profile tune.WorkloadProfile, toolGate bool) ([]tune.Run, error) {
	order := []int{0, 1, 2}
	rand.New(rand.NewSource(time.Now().UnixNano())).Shuffle(len(order), func(i, j int) { order[i], order[j] = order[j], order[i] })
	runs := make([]tune.Run, 0, 3)
	for _, number := range order {
		run, err := runner.RunProfile(ctx, candidate, profile, number)
		if err != nil {
			return nil, err
		}
		if ok, reason := tune.QualityCheck(run.Output); !ok {
			return nil, errors.New(reason)
		}
		runs = append(runs, run)
	}
	if toolGate {
		if err := runner.ToolCall(ctx, candidate); err != nil {
			return nil, err
		}
	}
	return runs, nil
}

func uniqueKnobs(options []deepOption) []tune.Knob {
	seen := map[tune.Knob]bool{}
	var out []tune.Knob
	for _, option := range options {
		if !seen[option.knob] {
			seen[option.knob] = true
			out = append(out, option.knob)
		}
	}
	return out
}

func deepOptions(current tune.Candidate, c lanes.Cmd, est estimator.Result, supports map[string]bool, gpuCount int) []deepOption {
	var out []deepOption
	add := func(knob tune.Knob, label string, candidate tune.Candidate) {
		if !sameDeepCandidate(candidate, current) {
			out = append(out, deepOption{knob: knob, label: label, candidate: candidate})
		}
	}
	has := func(names ...string) bool {
		for _, name := range names {
			if supports[name] {
				return true
			}
		}
		return len(supports) == 0
	}
	if gpuCount > 1 && has("-ts", "--tensor-split") {
		split := append([]int(nil), current.TensorSplit...)
		if len(split) != 2 {
			split = []int{50, 50}
		}
		for _, n := range []int{split[0] - 10, split[0] + 10} {
			if n >= 5 && n <= 95 {
				candidate := current
				candidate.TensorSplit = []int{n, 100 - n}
				add(tune.KnobTensorSplit, fmt.Sprintf("%d,%d", n, 100-n), candidate)
			}
		}
	}
	if gpuCount > 1 && has("-mg", "--main-gpu") {
		for _, n := range []int{0, 1} {
			candidate := current
			candidate.MainGPU = n
			add(tune.KnobMainGPU, strconv.Itoa(n), candidate)
		}
	}
	if est.ExpertCount > 0 && has("-ncmoe", "--n-cpu-moe") {
		for _, n := range []int{0, deepMaxInt(1, current.CPUMoE), deepMaxInt(2, current.CPUMoE*2)} {
			candidate := current
			candidate.CPUMoE = n
			add(tune.KnobCPUMoE, strconv.Itoa(n), candidate)
		}
	}
	for _, item := range []struct {
		knob  tune.Knob
		value int
		name  string
	}{{tune.KnobBatch, current.Batch, "batch"}, {tune.KnobUBatch, current.Ubatch, "ubatch"}, {tune.KnobThreads, current.Threads, "threads"}} {
		supported := map[tune.Knob][]string{
			tune.KnobBatch:   {"-b", "--batch-size"},
			tune.KnobUBatch:  {"-ub", "--ubatch-size"},
			tune.KnobThreads: {"-t", "--threads"},
		}[item.knob]
		if item.value <= 0 || !has(supported...) {
			continue
		}
		for _, n := range []int{deepMaxInt(1, item.value/2), item.value * 2} {
			candidate := current
			if item.knob == tune.KnobBatch {
				candidate.Batch = n
			}
			if item.knob == tune.KnobUBatch {
				candidate.Ubatch = n
			}
			if item.knob == tune.KnobThreads {
				candidate.Threads = n
			}
			add(item.knob, fmt.Sprintf("%s=%d", item.name, n), candidate)
		}
	}
	if has("-ctk", "--cache-type-k", "-ctv", "--cache-type-v") {
		for _, value := range []string{"f16", "q8_0", "q4_0"} {
			candidate := current
			candidate.KV, candidate.KVV = value, value
			add(tune.KnobKV, value, candidate)
		}
	}
	if has("-fa", "--flash-attn") {
		for _, value := range []string{"on", "auto", "off"} {
			candidate := current
			candidate.FlashAttn = value
			add(tune.KnobFlash, value, candidate)
		}
	}
	if tuneArgValue(c.Args, "--model-draft") != "" || tuneArgValue(c.Args, "-md") != "" {
		if has("--spec-type", "--draft-type") {
			for _, value := range []string{"draft-simple", "draft-eagle3", "ngram-simple"} {
				candidate := current
				candidate.DraftType = value
				add(tune.KnobDraftType, value, candidate)
			}
		}
		if has("--spec-draft-n-max", "--draft-max") {
			for _, value := range []int{deepMaxInt(1, current.DraftMax/2), deepMaxInt(4, current.DraftMax), deepMaxInt(8, current.DraftMax*2)} {
				candidate := current
				candidate.DraftMax = value
				add(tune.KnobDraftMax, strconv.Itoa(value), candidate)
			}
		}
	}
	return out
}

func sameDeepCandidate(a, b tune.Candidate) bool {
	return fmt.Sprintf("%#v", a) == fmt.Sprintf("%#v", b)
}

func mergeDeepCandidate(base, variant tune.Candidate, knob tune.Knob) tune.Candidate {
	out := base
	return withDeepCandidate(out, variant, knob)
}
func withDeepCandidate(base, value tune.Candidate, knob tune.Knob) tune.Candidate {
	switch knob {
	case tune.KnobTensorSplit:
		base.TensorSplit = append([]int(nil), value.TensorSplit...)
	case tune.KnobMainGPU:
		base.MainGPU = value.MainGPU
	case tune.KnobCPUMoE:
		base.CPUMoE = value.CPUMoE
	case tune.KnobBatch:
		base.Batch = value.Batch
	case tune.KnobUBatch:
		base.Ubatch = value.Ubatch
	case tune.KnobThreads:
		base.Threads = value.Threads
	case tune.KnobKV:
		base.KV, base.KVV = value.KV, value.KVV
	case tune.KnobFlash:
		base.FlashAttn = value.FlashAttn
	case tune.KnobDraftType:
		base.DraftType = value.DraftType
	case tune.KnobDraftMax:
		base.DraftMax = value.DraftMax
	}
	return base
}
func deepKnobInt(c tune.Candidate, knob tune.Knob) int {
	switch knob {
	case tune.KnobBatch:
		return c.Batch
	case tune.KnobUBatch:
		return c.Ubatch
	case tune.KnobThreads:
		return c.Threads
	case tune.KnobDraftMax:
		return c.DraftMax
	}
	return 0
}

func withDeepKnob(base tune.Candidate, knob tune.Knob, value int) tune.Candidate {
	switch knob {
	case tune.KnobBatch:
		base.Batch = value
	case tune.KnobUBatch:
		base.Ubatch = value
	case tune.KnobThreads:
		base.Threads = value
	case tune.KnobDraftMax:
		base.DraftMax = value
	}
	return base
}

func deepMaxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func (m *ModelsService) deepHistory() []tune.HistorySample {
	if m.history == nil {
		return nil
	}
	// The newest 2000 requests are plenty for percentiles and keep the
	// peak-concurrency scan quick.
	page := m.history.Get(HistoryFilter{Limit: 2000})
	out := make([]tune.HistorySample, 0, len(page.Records))
	for _, record := range page.Records {
		out = append(out, tune.HistorySample{Model: record.Model, Prompt: int(record.Tokens.InputTokens), Generated: int(record.Tokens.OutputTokens), FinishedAt: record.Timestamp, DurationMS: record.DurationMS})
	}
	return out
}

func (m *ModelsService) deepFitContextUpper(c lanes.Cmd, targets []tuneTarget, candidate tune.Candidate, trained, expertLayers, expertMiB int) int {
	upper := trained
	if upper <= 0 {
		upper = 262144
	}
	low, high, best := 512, upper, 0
	for low <= high {
		mid := low + (high-low)/2
		candidate.Context = mid
		if ok, _ := m.tuneCandidateFits(candidate, c, targets, mid, expertLayers, expertMiB); ok {
			best = mid
			low = mid + 1
		} else {
			high = mid - 1
		}
	}
	return best
}

func (m *ModelsService) DeepTunePreview(id string) (ConfigPreview, error) {
	m.tuneMu.Lock()
	if m.deepRun == nil || m.deepRun.status.Result == nil {
		m.tuneMu.Unlock()
		return ConfigPreview{}, errors.New("no deep tune result")
	}
	r := *m.deepRun.status.Result
	m.tuneMu.Unlock()
	if r.ModelID != id {
		return ConfigPreview{}, errors.New("deep tune result belongs to another model")
	}
	if current, err := m.currentTuneFingerprint(id); err == nil {
		r.FingerprintState = string(tune.CompareFingerprint(r.Fingerprint, current))
		r.CurrentBuildTag = current.BuildTag
		r.Stale = r.FingerprintState == string(tune.FingerprintStale)
	}
	if r.Stale {
		return ConfigPreview{}, errors.New("deep tune result is stale; run it again")
	}
	d, s, c, err := m.tunedModel(id)
	if err != nil {
		return ConfigPreview{}, err
	}
	rewritten, err := rewriteQuickCmd(s.Cmd, c, r.Candidate)
	if err != nil {
		return ConfigPreview{}, err
	}
	text, err := configstore.SetValue(d.Text, []string{"models", id, "cmd"}, rewritten)
	if err != nil {
		return ConfigPreview{}, err
	}
	return ConfigPreview{Current: d.Text, Text: normalizeConfigText(text), BaseHash: d.Hash, ID: id, Notes: []string{"applies Deep tune flags to " + filepath.Base(c.Model)}, Warnings: append([]string(nil), r.Warnings...)}, nil
}

func (m *ModelsService) SaveDeepTune(id string, p ConfigPreview) TuneResult {
	res := m.SaveTune(id, p)
	if !res.Tuned {
		return res
	}
	m.tuneMu.Lock()
	defer m.tuneMu.Unlock()
	if m.deepRun == nil || m.deepRun.status.Result == nil {
		return res
	}
	m.ensureTuneHistory()
	if m.tuneHistory == nil {
		res.Warnings = append(res.Warnings, "tune history is unavailable")
		return res
	}
	r := *m.deepRun.status.Result
	cmd := p.Text
	if models, err := configstore.Models(p.Text); err == nil {
		for _, model := range models {
			if model.ID == id {
				cmd = model.Cmd
				break
			}
		}
	}
	if err := m.tuneHistory.Add(id, tune.Version{Mode: "deep", Fingerprint: r.Fingerprint, Flags: r.Flags, Score: selectedDeepScore(r), Default: selectedDeepDefault(r), PreviousCmd: r.PreviousCmd, Cmd: cmd}); err != nil {
		res.Warnings = append(res.Warnings, "could not save tune history: "+err.Error())
	}
	return res
}

func selectedDeepScore(r DeepTuneResult) tune.Score {
	for _, p := range r.Profiles {
		if p.Name == r.SelectedProfile {
			return p.Best
		}
	}
	return tune.Score{}
}
func selectedDeepDefault(r DeepTuneResult) tune.Score {
	for _, p := range r.Profiles {
		if p.Name == r.SelectedProfile {
			return p.Current
		}
	}
	return tune.Score{}
}

// ExportRouterINI writes current model settings after the same native save
// prompt used by other user-requested exports.
func (m *ModelsService) ExportRouterINI() (string, error) {
	d, err := m.loadConfig()
	if err != nil {
		return "", err
	}
	models, err := configstore.Models(d.Text)
	if err != nil {
		return "", err
	}
	global := configstore.GlobalMacros(d.Text)
	entries := make([]tune.RouterModel, 0, len(models))
	for _, model := range models {
		c := lanes.Parse(lanes.Expand(model.Cmd, model.ID, model.Macros, global))
		if !c.LlamaServer || c.Model == "" {
			continue
		}
		entries = append(entries, tune.RouterModel{Name: model.ID, Model: c.Model, Settings: routerSettings(model.ID, c)})
	}
	text, err := tune.WriteRouterINI(entries)
	if err != nil {
		return "", err
	}
	path, err := application.Get().Dialog.SaveFile().SetMessage("Choose where to save the llama.cpp router preset").SetFilename("packstring-models.ini").AddFilter("INI file", "*.ini").PromptForSingleSelection()
	if err != nil || path == "" {
		return "", err
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		return "", err
	}
	return path, nil
}

func routerSettings(id string, c lanes.Cmd) []tune.RouterSetting {
	settings := []tune.RouterSetting{{Key: "alias", Value: id}}
	add := func(key, value string) {
		if value != "" {
			settings = append(settings, tune.RouterSetting{Key: key, Value: value})
		}
	}
	add("device", strings.Join(c.Devices, ","))
	add("split-mode", c.SplitMode)
	add("tensor-split", c.TensorSplit)
	if c.MainGPU >= 0 {
		add("main-gpu", strconv.Itoa(c.MainGPU))
	}
	if c.Ctx > 0 {
		add("ctx-size", strconv.Itoa(c.Ctx))
	}
	if c.Batch > 0 {
		add("batch-size", strconv.Itoa(c.Batch))
	}
	if c.UBatch > 0 {
		add("ubatch-size", strconv.Itoa(c.UBatch))
	}
	add("cache-type-k", c.KV)
	add("cache-type-v", c.KVV)
	add("flash-attn", c.FlashAttn)
	if c.GPULayers != 0 {
		add("gpu-layers", strconv.Itoa(c.GPULayers))
	}
	if c.CPUMoE > 0 {
		add("n-cpu-moe", strconv.Itoa(c.CPUMoE))
	}
	if c.Threads > 0 {
		add("threads", strconv.Itoa(c.Threads))
	}
	return settings
}
