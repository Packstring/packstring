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
	// CPUMoE keeps the experts of this many layers on the CPU (-ncmoe), so a
	// MoE model slightly too big for the GPU can still run there.
	CPUMoE int `json:"cpuMoe,omitempty"`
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
