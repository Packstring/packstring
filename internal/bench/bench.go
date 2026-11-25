// Package bench builds llama-bench commands and decodes their JSON output.
package bench

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

const (
	PresetQuick = "quick"
	PresetLong  = "long context"
)

// Settings are the llama-bench settings used by a benchmark preset.
type Settings struct {
	Prompt      int    `json:"prompt"`
	Generation  int    `json:"generation"`
	Repetitions int    `json:"repetitions"`
	Depth       int    `json:"depth,omitempty"`
	FlashAttn   string `json:"flashAttn,omitempty"`
	CacheTypeK  string `json:"cacheTypeK,omitempty"`
	CacheTypeV  string `json:"cacheTypeV,omitempty"`
	GPULayers   int    `json:"gpuLayers,omitempty"`
	Batch       int    `json:"batch,omitempty"`
	UBatch      int    `json:"ubatch,omitempty"`
	Threads     int    `json:"threads,omitempty"`
	// CPUMoE keeps the experts of this many layers on the CPU (-ncmoe), so a
	// MoE model slightly too big for the GPU can still run there.
	CPUMoE int `json:"cpuMoe,omitempty"`
}

// SweepSettings describes the values llama-bench should cross-product. A
// one-value slice is still useful: it makes the command and its persisted
// results explicit without inventing a second benchmark format.
type SweepSettings struct {
	Prompt      int      `json:"prompt"`
	Generation  int      `json:"generation"`
	Repetitions int      `json:"repetitions"`
	Depth       int      `json:"depth,omitempty"`
	FlashAttn   []string `json:"flashAttn,omitempty"`
	CacheTypeK  []string `json:"cacheTypeK,omitempty"`
	CacheTypeV  []string `json:"cacheTypeV,omitempty"`
	Batch       []int    `json:"batch,omitempty"`
	UBatch      []int    `json:"ubatch,omitempty"`
	CPUMoE      []int    `json:"cpuMoe,omitempty"`
	Threads     []int    `json:"threads,omitempty"`
}

// Count is the number of llama-bench tests in the sweep (prompt and
// generation are both emitted for every setting combination).
func (s SweepSettings) Count() int {
	n := 1
	for _, values := range [][]int{{len(s.Batch)}, {len(s.UBatch)}, {len(s.CPUMoE)}, {len(s.Threads)}} {
		if values[0] > 0 {
			n *= values[0]
		}
	}
	for _, values := range [][]string{s.FlashAttn, s.CacheTypeK, s.CacheTypeV} {
		if len(values) > 0 {
			n *= len(values)
		}
	}
	return n
}

func (s SweepSettings) normalized() (SweepSettings, error) {
	if s.Prompt <= 0 || s.Generation <= 0 || s.Repetitions <= 0 {
		return SweepSettings{}, errors.New("prompt, generation and repetitions must be positive")
	}
	checkInts := func(name string, values []int) error {
		for _, value := range values {
			if value <= 0 {
				return fmt.Errorf("%s values must be positive", name)
			}
		}
		return nil
	}
	for name, values := range map[string][]int{"batch": s.Batch, "ubatch": s.UBatch, "CPU expert layers": s.CPUMoE, "threads": s.Threads} {
		if name == "CPU expert layers" {
			for _, value := range values {
				if value < 0 {
					return SweepSettings{}, fmt.Errorf("%s values can't be negative", name)
				}
			}
			continue
		}
		if err := checkInts(name, values); err != nil {
			return SweepSettings{}, err
		}
	}
	checkStrings := func(name string, values []string) error {
		for _, value := range values {
			if strings.TrimSpace(value) == "" {
				return fmt.Errorf("%s values can't be empty", name)
			}
		}
		return nil
	}
	for name, values := range map[string][]string{"flash attention": s.FlashAttn, "KV key cache": s.CacheTypeK, "KV value cache": s.CacheTypeV} {
		if err := checkStrings(name, values); err != nil {
			return SweepSettings{}, err
		}
	}
	return s, nil
}

// ArgsForSweep builds one llama-bench invocation. Empty dimensions use the
// benchmark binary's defaults; supplied dimensions are comma-separated so the
// binary, rather than Packstring, owns the cross-product.
func ArgsForSweep(modelPath, device string, s SweepSettings) ([]string, error) {
	if modelPath == "" {
		return nil, errors.New("model path is empty")
	}
	if device == "" {
		return nil, errors.New("device is empty")
	}
	var err error
	if s, err = s.normalized(); err != nil {
		return nil, err
	}
	args := []string{"-m", modelPath, "-dev", device, "-p", fmt.Sprint(s.Prompt), "-n", fmt.Sprint(s.Generation), "-r", fmt.Sprint(s.Repetitions)}
	if s.Depth > 0 {
		args = append(args, "-d", fmt.Sprint(s.Depth))
	}
	joinInts := func(values []int) string {
		parts := make([]string, len(values))
		for i, value := range values {
			parts[i] = strconv.Itoa(value)
		}
		return strings.Join(parts, ",")
	}
	appendValues := func(flag string, values []string) {
		if len(values) > 0 {
			args = append(args, flag, strings.Join(values, ","))
		}
	}
	appendInts := func(flag string, values []int) {
		if len(values) > 0 {
			args = append(args, flag, joinInts(values))
		}
	}
	appendValues("-fa", s.FlashAttn)
	appendValues("-ctk", s.CacheTypeK)
	appendValues("-ctv", s.CacheTypeV)
	appendInts("-b", s.Batch)
	appendInts("-ub", s.UBatch)
	appendInts("-ncmoe", s.CPUMoE)
	appendInts("-t", s.Threads)
	return append(args, "-o", "jsonl"), nil // see ParseJSONL
}

// SettingsForPreset returns the fixed settings shared by every build.
func SettingsForPreset(preset string) (Settings, error) {
	s := Settings{Prompt: 512, Generation: 128, Repetitions: 3}
	switch preset {
	case PresetQuick:
		return s, nil
	case PresetLong, "long":
		s.Depth = 8192
		return s, nil
	default:
		return Settings{}, fmt.Errorf("unknown benchmark preset %q", preset)
	}
}

// Args returns the llama-bench arguments for one build.
func Args(modelPath, device, preset string) ([]string, error) {
	if modelPath == "" {
		return nil, errors.New("model path is empty")
	}
	if device == "" {
		return nil, errors.New("device is empty")
	}
	s, err := SettingsForPreset(preset)
	if err != nil {
		return nil, err
	}
	return ArgsFor(modelPath, device, s)
}

// ArgsFor returns arguments for explicit settings. It is separate from Args
// so callers can persist or test every setting that affects a run.
func ArgsFor(modelPath, device string, s Settings) ([]string, error) {
	if modelPath == "" {
		return nil, errors.New("model path is empty")
	}
	if device == "" {
		return nil, errors.New("device is empty")
	}
	if s.Prompt <= 0 || s.Generation <= 0 || s.Repetitions <= 0 {
		return nil, errors.New("prompt, generation and repetitions must be positive")
	}
	args := []string{"-m", modelPath, "-dev", device, "-p", fmt.Sprint(s.Prompt), "-n", fmt.Sprint(s.Generation), "-r", fmt.Sprint(s.Repetitions)}
	if s.Depth > 0 {
		args = append(args, "-d", fmt.Sprint(s.Depth))
	}
	if s.FlashAttn != "" {
		args = append(args, "-fa", s.FlashAttn)
	}
	if s.CacheTypeK != "" {
		args = append(args, "-ctk", s.CacheTypeK)
	}
	if s.CacheTypeV != "" {
		args = append(args, "-ctv", s.CacheTypeV)
	}
	if s.GPULayers != 0 {
		args = append(args, "-ngl", fmt.Sprint(s.GPULayers))
	}
	if s.Batch > 0 {
		args = append(args, "-b", fmt.Sprint(s.Batch))
	}
	if s.UBatch > 0 {
		args = append(args, "-ub", fmt.Sprint(s.UBatch))
	}
	if s.Threads > 0 {
		args = append(args, "-t", fmt.Sprint(s.Threads))
	}
	if s.CPUMoE > 0 {
		args = append(args, "-ncmoe", fmt.Sprint(s.CPUMoE))
	}
	args = append(args, "-o", "json")
	return args, nil
}

// ArgsForSplit returns one llama-bench invocation for several tensor splits.
// llama-bench uses '/' between devices and ',' between candidate splits.
func ArgsForSplit(modelPath string, devices, ratios []string, s Settings) ([]string, error) {
	if modelPath == "" {
		return nil, errors.New("model path is empty")
	}
	if len(devices) < 2 {
		return nil, errors.New("at least two devices are required")
	}
	for i, device := range devices {
		if strings.TrimSpace(device) == "" {
			return nil, fmt.Errorf("device %d is empty", i)
		}
	}
	if len(ratios) == 0 {
		return nil, errors.New("at least one tensor split is required")
	}
	for _, ratio := range ratios {
		if _, _, err := splitValues(ratio); err != nil {
			return nil, err
		}
	}
	if s.Prompt <= 0 || s.Generation <= 0 || s.Repetitions <= 0 {
		return nil, errors.New("prompt, generation and repetitions must be positive")
	}
	args := []string{"-m", modelPath, "-dev", strings.Join(devices, "/"), "-sm", "layer", "-ts", strings.Join(ratios, ","), "-p", fmt.Sprint(s.Prompt), "-n", fmt.Sprint(s.Generation), "-r", fmt.Sprint(s.Repetitions)}
	if s.Depth > 0 {
		args = append(args, "-d", fmt.Sprint(s.Depth))
	}
	if s.FlashAttn != "" {
		args = append(args, "-fa", s.FlashAttn)
	}
	if s.CacheTypeK != "" {
		args = append(args, "-ctk", s.CacheTypeK)
	}
	if s.CacheTypeV != "" {
		args = append(args, "-ctv", s.CacheTypeV)
	}
	if s.GPULayers != 0 {
		args = append(args, "-ngl", fmt.Sprint(s.GPULayers))
	}
	if s.Batch > 0 {
		args = append(args, "-b", fmt.Sprint(s.Batch))
	}
	if s.UBatch > 0 {
		args = append(args, "-ub", fmt.Sprint(s.UBatch))
	}
	if s.CPUMoE > 0 {
		args = append(args, "-ncmoe", fmt.Sprint(s.CPUMoE))
	}
	if s.Threads > 0 {
		args = append(args, "-t", fmt.Sprint(s.Threads))
	}
	return append(args, "-o", "json"), nil
}

// SplitArgs uses the preset settings for a multi-device run.
func SplitArgs(modelPath string, devices, ratios []string, preset string) ([]string, error) {
	s, err := SettingsForPreset(preset)
	if err != nil {
		return nil, err
	}
	return ArgsForSplit(modelPath, devices, ratios, s)
}

func splitValues(raw string) (float64, float64, error) {
	parts := strings.Split(raw, "/")
	if len(parts) != 2 {
		return 0, 0, fmt.Errorf("invalid tensor split %q; use A/B", raw)
	}
	a, errA := strconv.ParseFloat(strings.TrimSpace(parts[0]), 64)
	b, errB := strconv.ParseFloat(strings.TrimSpace(parts[1]), 64)
	if errA != nil || errB != nil || a <= 0 || b <= 0 {
		return 0, 0, fmt.Errorf("invalid tensor split %q; use positive A/B values", raw)
	}
	return a, b, nil
}

// Sample is one prompt or generation test from llama-bench.
type Sample struct {
	BuildCommit   string    `json:"build_commit"`
	BuildNumber   int       `json:"build_number"`
	GPUInfo       string    `json:"gpu_info"`
	Backends      string    `json:"backends"`
	ModelFilename string    `json:"model_filename"`
	ModelType     string    `json:"model_type"`
	ModelSize     int64     `json:"model_size"`
	NBatch        int       `json:"n_batch"`
	NUBatch       int       `json:"n_ubatch"`
	NThreads      int       `json:"n_threads"`
	NCPUMoE       int       `json:"n_cpu_moe"`
	FlashAttn     string    `json:"flash_attn"`
	TypeK         string    `json:"type_k"`
	TypeV         string    `json:"type_v"`
	NGPULayers    int       `json:"n_gpu_layers"`
	Devices       string    `json:"devices"`
	TensorSplit   string    `json:"tensor_split"`
	NPrompt       int       `json:"n_prompt"`
	NGen          int       `json:"n_gen"`
	NDepth        int       `json:"n_depth"`
	TestTime      string    `json:"test_time"`
	AvgNS         int64     `json:"avg_ns"`
	StddevNS      int64     `json:"stddev_ns"`
	AvgTS         float64   `json:"avg_ts"`
	StddevTS      float64   `json:"stddev_ts"`
	SamplesNS     []int64   `json:"samples_ns"`
	SamplesTS     []float64 `json:"samples_ts"`
}

// UnmarshalJSON accepts the string, boolean, and numeric spellings emitted by
// different llama.cpp releases for flash attention.
func (s *Sample) UnmarshalJSON(data []byte) error {
	type plain Sample
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	flash := fields["flash_attn"]
	delete(fields, "flash_attn")
	rest, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	var value plain
	if err := json.Unmarshal(rest, &value); err != nil {
		return err
	}
	if len(flash) > 0 && string(flash) != "null" {
		var text string
		switch {
		case json.Unmarshal(flash, &text) == nil:
			value.FlashAttn = text
		case json.Unmarshal(flash, new(bool)) == nil:
			var on bool
			_ = json.Unmarshal(flash, &on)
			if on {
				value.FlashAttn = "on"
			} else {
				value.FlashAttn = "off"
			}
		default:
			var number int
			if json.Unmarshal(flash, &number) == nil {
				if number != 0 {
					value.FlashAttn = "on"
				} else {
					value.FlashAttn = "off"
				}
			}
		}
	}
	*s = Sample(value)
	return nil
}

// SweepResult pairs prompt and generation tests for one setting combination.
type SweepResult struct {
	Settings   Settings
	Prompt     Sample
	Generation Sample
}

func settingsForSample(s Sample) Settings {
	return Settings{Prompt: s.NPrompt, Generation: s.NGen, Depth: s.NDepth, FlashAttn: s.FlashAttn, CacheTypeK: s.TypeK, CacheTypeV: s.TypeV,
		Batch: s.NBatch, UBatch: s.NUBatch, CPUMoE: s.NCPUMoE, Threads: s.NThreads}
}

func sampleKey(s Sample) string {
	return fmt.Sprintf("%d/%d/%s/%s/%s/%d/%d", s.NBatch, s.NUBatch, strings.ToLower(strings.TrimSpace(s.FlashAttn)), s.TypeK, s.TypeV, s.NCPUMoE, s.NThreads)
}

// ParseJSONL decodes llama-bench's -o jsonl output, one object per line. The
// sweep uses jsonl because one combination llama.cpp rejects (e.g.
// "quantized V cache requires flash_attn") ends the whole run: with -o json
// that leaves a truncated array, with jsonl the finished tests survive. A
// final line cut off mid-write is ignored.
func ParseJSONL(data []byte) ([]Sample, error) {
	var out []Sample
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var s Sample
		if err := json.Unmarshal([]byte(line), &s); err != nil {
			continue
		}
		out = append(out, s)
	}
	if len(out) == 0 {
		return nil, errors.New("llama-bench returned no tests")
	}
	return out, nil
}

// ParseSweep pairs objects by the settings carried by each object. Output
// order is the order in which llama-bench first reports each combination.
// It accepts a JSON array or jsonl. A combination missing its prompt or
// generation test (the run stopped part-way) is left out.
func ParseSweep(data []byte) ([]SweepResult, error) {
	parse := ParseJSONL
	if strings.HasPrefix(strings.TrimSpace(string(data)), "[") {
		parse = Parse
	}
	samples, err := parse(data)
	if err != nil {
		return nil, err
	}
	byKey := map[string]*SweepResult{}
	var order []string
	for _, sample := range samples {
		key := sampleKey(sample)
		result, ok := byKey[key]
		if !ok {
			result = &SweepResult{Settings: settingsForSample(sample)}
			byKey[key] = result
			order = append(order, key)
		}
		switch {
		case sample.NPrompt > 0:
			if result.Prompt.NPrompt > 0 {
				return nil, fmt.Errorf("llama-bench returned duplicate prompt tests for %s", key)
			}
			result.Prompt = sample
		case sample.NGen > 0:
			if result.Generation.NGen > 0 {
				return nil, fmt.Errorf("llama-bench returned duplicate generation tests for %s", key)
			}
			result.Generation = sample
		}
	}
	out := make([]SweepResult, 0, len(order))
	for _, key := range order {
		result := byKey[key]
		if result.Prompt.NPrompt == 0 || result.Generation.NGen == 0 {
			continue
		}
		// Most releases repeat settings on both objects, but merging keeps the
		// result useful when an older release omits them from one test type.
		settings := settingsForSample(result.Prompt)
		generation := settingsForSample(result.Generation)
		if generation.Generation > 0 {
			settings.Generation = generation.Generation
		}
		if generation.Depth > 0 {
			settings.Depth = generation.Depth
		}
		if generation.FlashAttn != "" {
			settings.FlashAttn = generation.FlashAttn
		}
		if generation.CacheTypeK != "" {
			settings.CacheTypeK = generation.CacheTypeK
		}
		if generation.CacheTypeV != "" {
			settings.CacheTypeV = generation.CacheTypeV
		}
		if generation.Batch > 0 {
			settings.Batch = generation.Batch
		}
		if generation.UBatch > 0 {
			settings.UBatch = generation.UBatch
		}
		if generation.CPUMoE > 0 {
			settings.CPUMoE = generation.CPUMoE
		}
		if generation.Threads > 0 {
			settings.Threads = generation.Threads
		}
		result.Settings = settings
		out = append(out, *result)
	}
	if len(out) == 0 {
		return nil, errors.New("llama-bench finished no prompt and generation pair")
	}
	return out, nil
}

// QuantizedVNeedsFlash reports a combination llama.cpp refuses to create a
// context for ("quantized V cache requires flash_attn to be enabled", seen
// with b12721). With -fa off and -ctv q8_0 in one sweep it would end the run.
func QuantizedVNeedsFlash(s Settings) bool {
	v := strings.ToLower(strings.TrimSpace(s.CacheTypeV))
	return strings.EqualFold(strings.TrimSpace(s.FlashAttn), "off") && v != "" && v != "f16" && v != "f32" && v != "bf16"
}

// SplitResult pairs the prompt and generation tests for one tensor split.
type SplitResult struct {
	TensorSplit string
	Prompt      Sample
	Generation  Sample
}

// Parse decodes llama-bench's JSON-only stdout.
func Parse(data []byte) ([]Sample, error) {
	var out []Sample
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, errors.New("llama-bench returned no tests")
	}
	return out, nil
}

// ParseSplit decodes llama-bench's multi-ratio JSON and pairs tests by their
// tensor_split value, rather than relying on output order.
func ParseSplit(data []byte) ([]SplitResult, error) {
	samples, err := Parse(data)
	if err != nil {
		return nil, err
	}
	byRatio := map[string]*SplitResult{}
	var order []string
	for _, sample := range samples {
		ratio := strings.TrimSpace(sample.TensorSplit)
		if ratio == "" {
			return nil, errors.New("llama-bench split result has no tensor_split")
		}
		result, ok := byRatio[ratio]
		if !ok {
			result = &SplitResult{TensorSplit: ratio}
			byRatio[ratio] = result
			order = append(order, ratio)
		}
		switch {
		case sample.NPrompt > 0:
			if result.Prompt.NPrompt > 0 {
				return nil, fmt.Errorf("llama-bench returned duplicate prompt tests for %s", ratio)
			}
			result.Prompt = sample
		case sample.NGen > 0:
			if result.Generation.NGen > 0 {
				return nil, fmt.Errorf("llama-bench returned duplicate generation tests for %s", ratio)
			}
			result.Generation = sample
		}
	}
	out := make([]SplitResult, 0, len(order))
	for _, ratio := range order {
		result := byRatio[ratio]
		if result.Prompt.NPrompt == 0 || result.Generation.NGen == 0 {
			return nil, fmt.Errorf("llama-bench returned no prompt and generation pair for %s", ratio)
		}
		out = append(out, *result)
	}
	return out, nil
}

// FitsFreeVRAM applies the same safety margin to every GPU in a split.
func FitsFreeVRAM(needs, free []int, marginMiB int) bool {
	if len(needs) == 0 || len(needs) != len(free) || marginMiB < 0 {
		return false
	}
	for i, need := range needs {
		if need <= 0 || need > free[i]-marginMiB {
			return false
		}
	}
	return true
}
