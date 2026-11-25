// Package bench builds llama-bench commands and decodes their JSON output.
package bench

import (
	"encoding/json"
	"errors"
	"fmt"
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
