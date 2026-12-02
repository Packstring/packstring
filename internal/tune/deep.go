package tune

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
)

// deepCorpus is fixed so a quality comparison is about settings, not changing
// prompt content.
//
//go:embed testdata/deep_corpus.txt
var deepCorpus string

func DeepCorpus() string { return deepCorpus }

// Knob names are kept as data so the UI can explain what screening removed.
type Knob string

const (
	KnobTensorSplit Knob = "tensor split"
	KnobMainGPU     Knob = "main GPU"
	KnobCPUMoE      Knob = "CPU expert layers"
	KnobBatch       Knob = "batch"
	KnobUBatch      Knob = "ubatch"
	KnobThreads     Knob = "threads"
	KnobCacheRAM    Knob = "prompt cache RAM"
	KnobKV          Knob = "KV cache"
	KnobFlash       Knob = "flash attention"
	KnobDraftType   Knob = "speculative type"
	KnobDraftMax    Knob = "draft max"
)

type ScreenObservation struct {
	Knob     Knob
	Baseline []Run
	Values   map[string][]Run
}

type ScreenDecision struct {
	Knob      Knob    `json:"knob"`
	Dropped   bool    `json:"dropped"`
	Effect    float64 `json:"effect"`
	Threshold float64 `json:"threshold"`
}

// Screen applies the conservative two-standard-deviations rule to one-factor
// observations. A knob is kept when any tested value moves either metric
// beyond twice that metric's three-run baseline noise. Effect and
// Threshold are reported for generation tok/s, the number users compare.
func Screen(observations []ScreenObservation) []ScreenDecision {
	out := make([]ScreenDecision, 0, len(observations))
	for _, observation := range observations {
		decision := ScreenDecision{Knob: observation.Knob}
		base, err := ScoreRuns(observation.Baseline)
		if err != nil {
			out = append(out, decision)
			continue
		}
		promptNoise := 2 * stddev(metricValues(observation.Baseline, true))
		genNoise := 2 * stddev(metricValues(observation.Baseline, false))
		decision.Threshold = genNoise
		keep := false
		for _, runs := range observation.Values {
			score, scoreErr := ScoreRuns(runs)
			if scoreErr != nil {
				continue
			}
			promptEffect := math.Abs(score.PromptTokS - base.PromptTokS)
			genEffect := math.Abs(score.GenerationTokS - base.GenerationTokS)
			if genEffect > decision.Effect {
				decision.Effect = genEffect
			}
			if promptEffect >= promptNoise && promptEffect > 0 || genEffect >= genNoise && genEffect > 0 {
				keep = true
			}
		}
		decision.Dropped = !keep
		out = append(out, decision)
	}
	return out
}

func metricValues(runs []Run, prompt bool) []float64 {
	out := make([]float64, len(runs))
	for i, run := range runs {
		if prompt {
			out[i] = run.PromptTokS
		} else {
			out[i] = run.GenerationTokS
		}
	}
	return out
}

func stddev(values []float64) float64 {
	if len(values) == 0 {
		return 0
	}
	mean := 0.0
	for _, value := range values {
		mean += value
	}
	mean /= float64(len(values))
	variance := 0.0
	for _, value := range values {
		variance += (value - mean) * (value - mean)
	}
	return math.Sqrt(variance / float64(len(values)))
}

// RefineGrid returns the best point and its neighbours at half the prior
// step. It is deliberately small and deterministic; callers randomise the
// final run order separately.
func RefineGrid(best, step, minValue, maxValue int) []int {
	if step < 2 {
		step = 2
	}
	step /= 2
	if step < 1 {
		step = 1
	}
	values := []int{best - step, best, best + step}
	seen := map[int]bool{}
	out := make([]int, 0, len(values))
	for _, value := range values {
		if value < minValue || value > maxValue || seen[value] {
			continue
		}
		seen[value] = true
		out = append(out, value)
	}
	return out
}

// ProfileTokS is the effective throughput for a workload shape: tokens
// processed divided by the time to read the prompt and write the reply.
// An agent profile (long prompt, short reply) is therefore driven mostly
// by prompt speed and a chat profile by generation speed. For Serve
// profiles the run's speeds are already summed over slots.
func ProfileTokS(score Score, profile WorkloadProfile) float64 {
	prompt, generated := float64(profile.Prompt), float64(profile.Generated)
	if score.PromptTokS <= 0 || score.GenerationTokS <= 0 || prompt+generated <= 0 {
		return 0
	}
	return (prompt + generated) / (prompt/score.PromptTokS + generated/score.GenerationTokS)
}

type HistorySample struct {
	Model      string
	Prompt     int
	Generated  int
	FinishedAt time.Time
	DurationMS float64
}

type WorkloadStats struct {
	MedianPrompt    int `json:"medianPrompt"`
	P90Prompt       int `json:"p90Prompt"`
	MedianGenerated int `json:"medianGenerated"`
	P90Generated    int `json:"p90Generated"`
	PeakConcurrency int `json:"peakConcurrency"`
	Samples         int `json:"samples"`
}

type WorkloadProfile struct {
	Name      string        `json:"name"`
	Prompt    int           `json:"prompt"`
	Generated int           `json:"generated"`
	Slots     int           `json:"slots"`
	Stats     WorkloadStats `json:"stats"`
}

// BuildProfiles uses model-specific history when available and otherwise the
// whole history. The Agent fallback keeps the requested roughly 20:1 shape
// when a new model has too little history to describe it.
func BuildProfiles(records []HistorySample, model string) []WorkloadProfile {
	selected := make([]HistorySample, 0, len(records))
	for _, record := range records {
		if record.Prompt > 0 && record.Generated > 0 && (model == "" || record.Model == model) {
			selected = append(selected, record)
		}
	}
	if len(selected) == 0 && model != "" {
		for _, record := range records {
			if record.Prompt > 0 && record.Generated > 0 {
				selected = append(selected, record)
			}
		}
	}
	stats := profileStats(selected)
	if stats.Samples == 0 {
		stats = WorkloadStats{MedianPrompt: 512, P90Prompt: 512, MedianGenerated: 128, P90Generated: 128, PeakConcurrency: 1}
	}
	agentPrompt, agentGenerated := stats.MedianPrompt, stats.MedianGenerated
	if stats.Samples == 0 {
		agentPrompt, agentGenerated = 2000, 100
	} else if stats.Samples < 5 {
		agentGenerated = maxInt(agentGenerated, 100)
		agentPrompt = maxInt(agentPrompt, agentGenerated*20)
	}
	slots := maxInt(1, minInt(stats.PeakConcurrency, 4))
	return []WorkloadProfile{
		{Name: "Agent", Prompt: agentPrompt, Generated: agentGenerated, Slots: 1, Stats: stats},
		{Name: "Chat", Prompt: stats.MedianPrompt, Generated: stats.MedianGenerated, Slots: 1, Stats: stats},
		{Name: fmt.Sprintf("Serve %d", slots), Prompt: stats.P90Prompt, Generated: stats.P90Generated, Slots: slots, Stats: stats},
	}
}

func profileStats(records []HistorySample) WorkloadStats {
	if len(records) == 0 {
		return WorkloadStats{}
	}
	prompts := make([]int, 0, len(records))
	generated := make([]int, 0, len(records))
	for _, record := range records {
		prompts = append(prompts, record.Prompt)
		generated = append(generated, record.Generated)
	}
	sort.Ints(prompts)
	sort.Ints(generated)
	peak := 1
	for i, current := range records {
		count := 0
		for j, other := range records {
			if i == j || current.FinishedAt.IsZero() || other.FinishedAt.IsZero() || other.DurationMS <= 0 {
				continue
			}
			start := other.FinishedAt.Add(-time.Duration(other.DurationMS * float64(time.Millisecond)))
			if !current.FinishedAt.Before(start) && !current.FinishedAt.After(other.FinishedAt) {
				count++
			}
		}
		if count+1 > peak {
			peak = count + 1
		}
	}
	return WorkloadStats{MedianPrompt: percentileInt(prompts, 0.5), P90Prompt: percentileInt(prompts, 0.9), MedianGenerated: percentileInt(generated, 0.5), P90Generated: percentileInt(generated, 0.9), PeakConcurrency: peak, Samples: len(records)}
}

func percentileInt(values []int, fraction float64) int {
	if len(values) == 0 {
		return 0
	}
	index := int(math.Ceil(fraction*float64(len(values)))) - 1
	index = maxInt(0, minInt(index, len(values)-1))
	return values[index]
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// BuildLongPrompt creates a repeatable plain-text prompt of at most about
// tokens tokens. The repeated sentence is 15-18 tokens with common
// tokenizers, so 20 per repeat keeps the prompt under the target. The
// question at the end makes a load-only success insufficient.
func BuildLongPrompt(tokens int) string {
	unit := "Packstring context probe. This plain text is repeated to fill the context window. "
	return strings.Repeat(unit, maxInt(1, tokens/20)) + "What is the final word in this probe? Answer: context."
}

type ContextLoader func(context.Context, int, string) error

// FindMaxContext searches the largest context that both loads and answers.
// upper is normally the calibrated fit estimate and trained is the GGUF
// context limit; neither is exceeded.
func FindMaxContext(ctx context.Context, upper, trained int, load ContextLoader) (int, error) {
	if load == nil {
		return 0, errors.New("context loader is unavailable")
	}
	if trained > 0 && (upper <= 0 || trained < upper) {
		upper = trained
	}
	if upper < 512 {
		return 0, errors.New("context upper bound is too small")
	}
	low, high := 512, upper
	best := 0
	for low <= high {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		mid := low + (high-low)/2
		if err := load(ctx, mid, BuildLongPrompt(mid)); err == nil {
			best = mid
			low = mid + 1
		} else {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return 0, ctxErr
			}
			high = mid - 1
		}
	}
	if best == 0 {
		return 0, errors.New("no tested context answered successfully")
	}
	return best, nil
}

type RouterSetting struct {
	Key   string
	Value string
}

type RouterModel struct {
	Name     string
	Model    string
	Settings []RouterSetting
}

// WriteRouterINI emits llama-server's --models-preset format. Settings use
// the long option name without leading dashes, one model section at a time.
func WriteRouterINI(models []RouterModel) (string, error) {
	var b strings.Builder
	b.WriteString("# Generated by Packstring.\n")
	for _, model := range models {
		if strings.TrimSpace(model.Name) == "" || strings.ContainsAny(model.Name, "[]\r\n") {
			return "", errors.New("router model name is invalid")
		}
		if strings.ContainsAny(model.Model, "\r\n") {
			return "", errors.New("router model path is invalid")
		}
		b.WriteString("\n[")
		b.WriteString(model.Name)
		b.WriteString("]\nmodel = ")
		b.WriteString(model.Model)
		b.WriteByte('\n')
		for _, setting := range model.Settings {
			key := strings.TrimSpace(strings.TrimLeft(setting.Key, "-"))
			if key == "" || strings.ContainsAny(key, "=\r\n") || strings.ContainsAny(setting.Value, "\r\n") {
				return "", fmt.Errorf("invalid router setting %q", setting.Key)
			}
			b.WriteString(key)
			b.WriteString(" = ")
			b.WriteString(setting.Value)
			b.WriteByte('\n')
		}
	}
	return b.String(), nil
}
