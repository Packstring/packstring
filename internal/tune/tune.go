// Package tune contains the platform-independent parts of Quick tune.
//
// Process execution, HTTP and live GPU sampling stay outside this package so
// the search and its safety rules can be tested without a llama.cpp build.
package tune

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/packstring/packstring/internal/gpu"
)

type Regime string

const (
	DenseFits  Regime = "dense-fits"
	MoESpill   Regime = "moe-spill"
	DoesNotFit Regime = "doesn't fit"
)

type GPU struct {
	Index      int          `json:"index"`
	Identity   gpu.Identity `json:"identity"`
	Name       string       `json:"name"`
	FreeMiB    int          `json:"freeMiB"`
	Headroom   int          `json:"headroomMiB"`
	MarginMiB  int          `json:"marginMiB"`
	Known      bool         `json:"known"`
	Integrated bool         `json:"integrated"`
}

type Fingerprint struct {
	BuildTag       string         `json:"buildTag"`
	Backend        string         `json:"backend"`
	GPUIdentities  []gpu.Identity `json:"gpuIdentities"`
	DriverVersions []string       `json:"driverVersions,omitempty"`
	OS             string         `json:"os"`
	ModelPath      string         `json:"modelPath"`
	ModelSize      int64          `json:"modelSize"`
	ModelMTime     time.Time      `json:"modelMTime"`
}

type FingerprintState string

const (
	FingerprintUnknown FingerprintState = "unknown"
	FingerprintCurrent FingerprintState = "current"
	FingerprintStale   FingerprintState = "stale"
)

// Known distinguishes old stored results, which predate fingerprints, from a
// result that was measured and is now different.
func (f Fingerprint) Known() bool {
	return f.BuildTag != "" && f.Backend != "" && len(f.GPUIdentities) > 0
}

func CompareFingerprint(saved, now Fingerprint) FingerprintState {
	if !saved.Known() || !now.Known() {
		return FingerprintUnknown
	}
	if saved.Stale(now) {
		return FingerprintStale
	}
	return FingerprintCurrent
}

func (f Fingerprint) Stale(now Fingerprint) bool {
	if !f.Known() || !now.Known() {
		return false
	}
	if f.BuildTag != now.BuildTag || !strings.EqualFold(f.Backend, now.Backend) || f.OS != now.OS ||
		f.ModelPath != now.ModelPath || f.ModelSize != now.ModelSize || !f.ModelMTime.Equal(now.ModelMTime) {
		return true
	}
	if len(f.GPUIdentities) != len(now.GPUIdentities) || len(f.DriverVersions) != len(now.DriverVersions) {
		return true
	}
	for i := range f.GPUIdentities {
		if !gpu.SameIdentity(f.GPUIdentities[i], now.GPUIdentities[i]) {
			return true
		}
	}
	for i := range f.DriverVersions {
		if f.DriverVersions[i] != now.DriverVersions[i] {
			return true
		}
	}
	return false
}

type RegimeInput struct {
	EstimateMiB    []int
	GPUs           []GPU
	FullOnGPU      bool
	ExpertCount    int
	ExpertLayerMiB int
}

type RegimeResult struct {
	Regime Regime `json:"regime"`
	Reason string `json:"reason"`
}

func Classify(in RegimeInput) RegimeResult {
	if len(in.EstimateMiB) == 0 || len(in.EstimateMiB) != len(in.GPUs) {
		return RegimeResult{Regime: DoesNotFit, Reason: "the model estimate has no usable GPU placement"}
	}
	allFit := true
	for i, need := range in.EstimateMiB {
		g := in.GPUs[i]
		if g.Integrated || !g.Known || need > g.FreeMiB-g.Headroom {
			allFit = false
		}
	}
	if allFit && in.FullOnGPU {
		return RegimeResult{Regime: DenseFits, Reason: "all layers fit inside the measured GPU headroom"}
	}
	if in.ExpertCount > 0 && in.ExpertLayerMiB > 0 {
		// A MoE model that misses only because its experts consume the
		// remaining space can be rescued by moving expert layers to RAM.
		for cpu := 1; cpu <= 4; cpu++ {
			fits := true
			for i, need := range in.EstimateMiB {
				if need-cpu*in.ExpertLayerMiB > in.GPUs[i].FreeMiB-in.GPUs[i].Headroom {
					fits = false
				}
			}
			if fits {
				return RegimeResult{Regime: MoESpill, Reason: "expert weights can move to CPU memory within the GPU headroom"}
			}
		}
	}
	return RegimeResult{Regime: DoesNotFit, Reason: "the model exceeds GPU headroom, including the available MoE spill range"}
}

type Candidate struct {
	TensorSplit    []int    `json:"tensorSplit,omitempty"`
	Context        int      `json:"context,omitempty"`
	Batch          int      `json:"batch,omitempty"`
	Ubatch         int      `json:"ubatch"`
	CPUMoE         int      `json:"cpuMoe,omitempty"`
	Threads        int      `json:"threads,omitempty"`
	CacheRAM       int      `json:"cacheRam,omitempty"`
	CacheRAMSet    bool     `json:"cacheRamSet,omitempty"`
	KV             string   `json:"kv,omitempty"`
	KVV            string   `json:"kvV,omitempty"`
	FlashAttn      string   `json:"flashAttn,omitempty"`
	DraftType      string   `json:"draftType,omitempty"`
	DraftMax       int      `json:"draftMax,omitempty"`
	MainGPU        int      `json:"mainGPU"`
	OverrideTensor []string `json:"overrideTensor,omitempty"`
}

type GridInput struct {
	Seed     Candidate
	Regime   Regime
	GPUCount int
	Supports map[string]bool
}

func Grid(in GridInput) []Candidate {
	if in.GPUCount <= 0 {
		return nil
	}
	seed := in.Seed
	if len(in.Supports) > 0 {
		if !in.Supports["-ts"] && !in.Supports["--tensor-split"] {
			seed.TensorSplit = nil
		}
		if !in.Supports["-mg"] && !in.Supports["--main-gpu"] {
			seed.MainGPU = -1
		}
		if !in.Supports["-ot"] && !in.Supports["--override-tensor"] {
			seed.OverrideTensor = nil
		}
	}
	if seed.Ubatch <= 0 {
		seed.Ubatch = 512
	}
	if len(seed.TensorSplit) == 0 && in.GPUCount > 1 && (len(in.Supports) == 0 || in.Supports["-ts"] || in.Supports["--tensor-split"]) {
		seed.TensorSplit = equalSplit(in.GPUCount)
	}
	vals := []int{max(128, seed.Ubatch/2), seed.Ubatch, seed.Ubatch * 2}
	if len(in.Supports) > 0 && !in.Supports["-ub"] && !in.Supports["--ubatch-size"] {
		vals = []int{seed.Ubatch}
	}
	var out []Candidate
	add := func(c Candidate) {
		if len(out) >= 12 || contains(out, c) {
			return
		}
		out = append(out, c)
	}
	if in.Regime == MoESpill {
		for _, cpu := range []int{0, max(1, seed.CPUMoE), max(2, seed.CPUMoE*2)} {
			for _, ub := range vals {
				c := seed
				c.CPUMoE, c.Ubatch = cpu, ub
				add(c)
			}
		}
	} else {
		for _, ub := range vals {
			c := seed
			c.Ubatch = ub
			add(c)
		}
		for _, split := range nearbySplits(seed.TensorSplit) {
			c := seed
			c.TensorSplit = split
			add(c)
		}
	}
	return out
}

func equalSplit(n int) []int {
	out := make([]int, n)
	for i := range out {
		out[i] = 100 / n
	}
	for i := 0; i < 100%n; i++ {
		out[i]++
	}
	return out
}

func nearbySplits(seed []int) [][]int {
	if len(seed) != 2 {
		return nil
	}
	first := seed[0]
	var out [][]int
	for _, n := range []int{first - 10, first - 5, first + 5, first + 10} {
		if n >= 5 && n <= 95 {
			out = append(out, []int{n, 100 - n})
		}
	}
	return out
}

func contains(xs []Candidate, want Candidate) bool {
	for _, x := range xs {
		if x.Context == want.Context && x.Batch == want.Batch && x.Ubatch == want.Ubatch && x.CPUMoE == want.CPUMoE && x.Threads == want.Threads && x.CacheRAM == want.CacheRAM && x.CacheRAMSet == want.CacheRAMSet && x.KV == want.KV && x.KVV == want.KVV && x.FlashAttn == want.FlashAttn && x.DraftType == want.DraftType && x.DraftMax == want.DraftMax && x.MainGPU == want.MainGPU && slicesEqual(x.TensorSplit, want.TensorSplit) {
			return true
		}
	}
	return false
}

func slicesEqual(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

type Run struct {
	PromptTokS     float64 `json:"promptTokS"`
	GenerationTokS float64 `json:"generationTokS"`
	Output         string  `json:"output,omitempty"`
	VRAMMiB        []int   `json:"vramMiB,omitempty"`
}

type Score struct {
	PromptTokS      float64 `json:"promptTokS"`
	GenerationTokS  float64 `json:"generationTokS"`
	PromptNoise     float64 `json:"promptNoise"`
	GenerationNoise float64 `json:"generationNoise"`
	Runs            int     `json:"runs"`
}

func ScoreRuns(runs []Run) (Score, error) {
	if len(runs) == 0 {
		return Score{}, errors.New("no tune runs")
	}
	p, g := make([]float64, len(runs)), make([]float64, len(runs))
	for i, r := range runs {
		if r.PromptTokS <= 0 || r.GenerationTokS <= 0 || !validateFinite(r.PromptTokS) || !validateFinite(r.GenerationTokS) {
			return Score{}, errors.New("tune run has no positive timings")
		}
		p[i], g[i] = r.PromptTokS, r.GenerationTokS
	}
	sort.Float64s(p)
	sort.Float64s(g)
	return Score{PromptTokS: median(p), GenerationTokS: median(g), PromptNoise: spread(p), GenerationNoise: spread(g), Runs: len(runs)}, nil
}

func median(v []float64) float64 {
	n := len(v)
	if n%2 == 1 {
		return v[n/2]
	}
	return (v[n/2-1] + v[n/2]) / 2
}
func spread(v []float64) float64 { return v[len(v)-1] - v[0] }

func Keep(defaultScore, candidate Score) (bool, string) {
	if candidate.GenerationTokS <= defaultScore.GenerationTokS+maxFloat(defaultScore.GenerationNoise, candidate.GenerationNoise) {
		return false, fmt.Sprintf("%.1f tok/s versus %.1f tok/s; the improvement is inside the noise band", candidate.GenerationTokS, defaultScore.GenerationTokS)
	}
	return true, fmt.Sprintf("%.1f tok/s versus %.1f tok/s", candidate.GenerationTokS, defaultScore.GenerationTokS)
}

func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func maxFloat(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}

// Render returns llama.cpp flags in stable order. -ot is always quoted: on
// Windows its semicolon-separated rules must remain one command argument.
func Render(c Candidate) []string {
	return RenderSupported(c, nil)
}

// RenderSupported omits a knob when a build's help catalogue does not list
// either its short or long spelling. A nil catalogue means the caller could
// not preflight and keeps the explicit seed flags.
func RenderSupported(c Candidate, supports map[string]bool) []string {
	has := func(short, long string) bool {
		return len(supports) == 0 || supports[short] || supports[long]
	}
	spell := func(short, long string) string {
		if len(supports) > 0 && !supports[short] && supports[long] {
			return long
		}
		return short
	}
	preferred := func(primary, alias string) string {
		if len(supports) > 0 && !supports[primary] && supports[alias] {
			return alias
		}
		return primary
	}
	var out []string
	if c.Context > 0 && has("-c", "--ctx-size") {
		out = append(out, spell("-c", "--ctx-size"), fmt.Sprint(c.Context))
	}
	if len(c.TensorSplit) > 0 && has("-ts", "--tensor-split") {
		out = append(out, spell("-ts", "--tensor-split"), ints(c.TensorSplit))
	}
	if c.MainGPU >= 0 && has("-mg", "--main-gpu") {
		out = append(out, spell("-mg", "--main-gpu"), fmt.Sprint(c.MainGPU))
	}
	if c.Batch > 0 && has("-b", "--batch-size") {
		out = append(out, spell("-b", "--batch-size"), fmt.Sprint(c.Batch))
	}
	if c.Ubatch > 0 && has("-ub", "--ubatch-size") {
		out = append(out, spell("-ub", "--ubatch-size"), fmt.Sprint(c.Ubatch))
	}
	if c.Threads > 0 && has("-t", "--threads") {
		out = append(out, spell("-t", "--threads"), fmt.Sprint(c.Threads))
	}
	if (c.CacheRAM > 0 || c.CacheRAMSet) && (len(supports) == 0 || supports["--cache-ram"]) {
		out = append(out, "--cache-ram", fmt.Sprint(c.CacheRAM))
	}
	if c.KV != "" && has("-ctk", "--cache-type-k") {
		out = append(out, spell("-ctk", "--cache-type-k"), c.KV)
	}
	if c.KVV != "" && has("-ctv", "--cache-type-v") {
		out = append(out, spell("-ctv", "--cache-type-v"), c.KVV)
	}
	if c.FlashAttn != "" && has("-fa", "--flash-attn") {
		out = append(out, spell("-fa", "--flash-attn"), c.FlashAttn)
	}
	if c.CPUMoE > 0 && has("-ncmoe", "--n-cpu-moe") {
		out = append(out, spell("-ncmoe", "--n-cpu-moe"), fmt.Sprint(c.CPUMoE))
	}
	if c.DraftMax > 0 && has("--spec-draft-n-max", "--draft-max") {
		out = append(out, preferred("--spec-draft-n-max", "--draft-max"), fmt.Sprint(c.DraftMax))
	}
	if c.DraftType != "" && has("--spec-type", "--draft-type") {
		out = append(out, preferred("--spec-type", "--draft-type"), c.DraftType)
	}
	if len(c.OverrideTensor) > 0 && has("-ot", "--override-tensor") {
		out = append(out, spell("-ot", "--override-tensor"), `"`+strings.Join(c.OverrideTensor, ";")+`"`)
	}
	return out
}

func ints(v []int) string {
	out := make([]string, len(v))
	for i, n := range v {
		out[i] = fmt.Sprint(n)
	}
	return strings.Join(out, ",")
}

// Best returns the fastest candidate whose score is materially better than
// the default. Ties prefer the earlier grid entry for reproducibility.
func Best(defaultScore Score, candidates []Scored) (Scored, bool, string) {
	var best Scored
	found := false
	for _, c := range candidates {
		keep, reason := Keep(defaultScore, c.Score)
		if !keep {
			continue
		}
		if !found || c.Score.GenerationTokS > best.Score.GenerationTokS {
			best, found = c, true
			_ = reason
		}
	}
	if !found {
		return Scored{}, false, "no improvement found"
	}
	return best, true, fmt.Sprintf("%.1f tok/s beats the default by %.1f", best.Score.GenerationTokS, best.Score.GenerationTokS-defaultScore.GenerationTokS)
}

type Scored struct {
	Candidate Candidate `json:"candidate"`
	Score     Score     `json:"score"`
	Output    string    `json:"output,omitempty"`
	VRAMMiB   []int     `json:"vramMiB,omitempty"`
}

type Runner interface {
	Run(context.Context, Candidate, int) (Run, error)
}

type FitFunc func(Candidate) (bool, []int)

type Progress struct {
	Config  int    `json:"config"`
	Configs int    `json:"configs"`
	Run     int    `json:"run"`
	Repeats int    `json:"repeats"`
	Message string `json:"message"`
}

type Outcome struct {
	Default      Candidate `json:"default"`
	DefaultScore Score     `json:"defaultScore"`
	Best         Candidate `json:"best"`
	BestScore    Score     `json:"bestScore"`
	Candidates   []Scored  `json:"candidates"`
	Improved     bool      `json:"improved"`
	Reason       string    `json:"reason"`
	Quality      string    `json:"quality"`
	HeadroomMiB  []int     `json:"headroomMiB"`
	BestVRAMMiB  []int     `json:"bestVramMiB,omitempty"`
	// Skipped holds the errors of candidates that failed to run.
	Skipped []string `json:"skipped,omitempty"`
}

// Engine runs a bounded quick sweep. It deliberately owns no process or GPU
// state; a fake Runner and FitFunc can exercise cancellation and every
// decision branch in ordinary unit tests.
type Engine struct {
	Runner   Runner
	Fits     FitFunc
	Repeats  int
	Progress func(Progress)
}

func (e Engine) Run(ctx context.Context, defaultCandidate Candidate, candidates []Candidate) (Outcome, error) {
	if e.Runner == nil {
		return Outcome{}, errors.New("tune runner is unavailable")
	}
	repeats := e.Repeats
	if repeats < 3 {
		repeats = 3
	}
	all := append([]Candidate{defaultCandidate}, candidates...)
	var defaultRuns []Run
	for run := 1; run <= repeats; run++ {
		if err := ctx.Err(); err != nil {
			return Outcome{}, err
		}
		if e.Progress != nil {
			e.Progress(Progress{Config: 1, Configs: len(all), Run: run, Repeats: repeats, Message: "measuring default"})
		}
		r, err := e.Runner.Run(ctx, defaultCandidate, run)
		if err != nil {
			return Outcome{}, err
		}
		defaultRuns = append(defaultRuns, r)
	}
	defaultScore, err := ScoreRuns(defaultRuns)
	if err != nil {
		return Outcome{}, err
	}
	out := Outcome{Default: defaultCandidate, DefaultScore: defaultScore, Quality: "same as default"}
	for i, candidate := range candidates {
		if err := ctx.Err(); err != nil {
			return Outcome{}, err
		}
		if e.Fits != nil {
			if ok, _ := e.Fits(candidate); !ok {
				continue
			}
		}
		runs := make([]Run, 0, repeats)
		failed := false
		for run := 1; run <= repeats; run++ {
			if err := ctx.Err(); err != nil {
				return Outcome{}, err
			}
			if e.Progress != nil {
				e.Progress(Progress{Config: i + 2, Configs: len(all), Run: run, Repeats: repeats, Message: "measuring candidate"})
			}
			r, err := e.Runner.Run(ctx, candidate, run)
			if err != nil {
				if ctxErr := ctx.Err(); ctxErr != nil {
					return Outcome{}, ctxErr
				}
				if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
					return Outcome{}, err
				}
				// A candidate that fails to load or answer (for example out of
				// memory) is skipped; the default and the other candidates stand.
				out.Skipped = append(out.Skipped, err.Error())
				failed = true
				break
			}
			runs = append(runs, r)
		}
		if failed {
			continue
		}
		score, err := ScoreRuns(runs)
		if err != nil {
			return Outcome{}, err
		}
		output := ""
		if len(runs) > 0 {
			output = runs[0].Output
		}
		vram := []int(nil)
		if len(runs) > 0 {
			vram = append(vram, runs[0].VRAMMiB...)
		}
		out.Candidates = append(out.Candidates, Scored{Candidate: candidate, Score: score, Output: output, VRAMMiB: vram})
	}
	best, ok, reason := Best(defaultScore, out.Candidates)
	if !ok {
		out.Reason = reason
		return out, nil
	}
	out.Best, out.BestScore, out.Improved = best.Candidate, best.Score, true
	out.BestVRAMMiB = append([]int(nil), best.VRAMMiB...)
	out.Reason = reason
	if len(defaultRuns) > 0 {
		for _, c := range out.Candidates {
			if containsCandidate(c.Candidate, best.Candidate) && c.Output != defaultRuns[0].Output {
				out.Quality = "output differs from default"
			}
		}
	}
	return out, nil
}

func containsCandidate(a, b Candidate) bool {
	return a.Ubatch == b.Ubatch && a.CPUMoE == b.CPUMoE && a.CacheRAM == b.CacheRAM && a.CacheRAMSet == b.CacheRAMSet && slicesEqual(a.TensorSplit, b.TensorSplit)
}

func validateFinite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

// QualityCheck is the tier-1 gate shared by tuning and backend comparisons.
// A short deterministic response must contain useful text and must not be a
// single repeated token or character.
func QualityCheck(output string) (bool, string) {
	text := strings.TrimSpace(output)
	if text == "" {
		return false, "empty reply"
	}
	if len([]rune(text)) < 3 {
		return false, "reply was too short"
	}
	words := strings.Fields(text)
	if len(words) >= 6 {
		same := 1
		for i := 1; i < len(words); i++ {
			if strings.EqualFold(words[i], words[0]) {
				same++
			}
		}
		if same*2 >= len(words) {
			return false, "reply repeated the same token"
		}
	}
	for _, r := range []rune(text) {
		if r != ' ' && strings.Count(text, string(r)) >= len([]rune(text))*3/4 {
			return false, "reply repeated the same character"
		}
	}
	return true, "passed"
}
