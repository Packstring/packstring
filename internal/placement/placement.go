// Package placement turns a high-level GPU placement description for one model
// into the llama-swap model fields it implies: the llama-server command line
// and any environment variables. See docs/MVP-SPEC.md §6.3.
//
// Devices are llama.cpp backend device names as printed by
// `llama-server --list-devices` (for example "Vulkan0", "CUDA0", "ROCm0").
// That makes mixed-vendor machines (NVIDIA + AMD via the Vulkan backend) work
// the same way as single-vendor ones, without CUDA_VISIBLE_DEVICES tricks.
package placement

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// SplitMode mirrors llama.cpp's -sm values.
type SplitMode string

const (
	SplitNone   SplitMode = "none"
	SplitLayer  SplitMode = "layer"
	SplitRow    SplitMode = "row"
	SplitTensor SplitMode = "tensor"
)

// Placement is the GUI-owned description of where and how a model runs.
type Placement struct {
	Binary      string         `yaml:"binary" json:"binary"`
	Model       string         `yaml:"model" json:"model"`
	Devices     []string       `yaml:"devices" json:"devices"`         // llama.cpp device names, ordered
	SplitMode   SplitMode      `yaml:"splitMode" json:"splitMode"`     // ignored for a single device
	TensorSplit []int          `yaml:"tensorSplit" json:"tensorSplit"` // one weight per device
	MainDevice  string         `yaml:"mainDevice" json:"mainDevice"`   // must be in Devices
	HeadroomMiB map[string]int `yaml:"headroomMiB" json:"headroomMiB"` // per device; used by the estimator
	GPULayers   int            `yaml:"gpuLayers" json:"gpuLayers"`     // <0 means all
	Ctx         int            `yaml:"ctx" json:"ctx"`
	KVCacheK    string         `yaml:"kvCacheK" json:"kvCacheK"`
	KVCacheV    string         `yaml:"kvCacheV" json:"kvCacheV"`
	FlashAttn   string         `yaml:"flashAttn" json:"flashAttn"` // on | off | auto | ""
	ExtraArgs   string         `yaml:"extraArgs" json:"extraArgs"`
	Env         []string       `yaml:"env" json:"env"` // extra KEY=VALUE pairs, passed through
}

// Generated holds the llama-swap model fields derived from a Placement.
type Generated struct {
	Cmd string   `json:"cmd"`
	Env []string `json:"env"`
}

// Issue is a validation finding.
type Issue struct {
	Level   string `json:"level"` // "error" | "warning" | "info"
	Message string `json:"message"`
}

// Validate checks the rules from docs/MVP-SPEC.md §6.3 that need no VRAM data.
func (p Placement) Validate() []Issue {
	var out []Issue
	add := func(level, msg string) { out = append(out, Issue{level, msg}) }

	if p.Binary == "" {
		add("error", "llama-server binary path is required")
	}
	if p.Model == "" {
		add("error", "model path is required")
	}
	if len(p.Devices) == 0 {
		add("error", "select at least one GPU")
	}
	seen := map[string]bool{}
	backends := map[string]bool{}
	for _, d := range p.Devices {
		if seen[d] {
			add("error", fmt.Sprintf("device %s is selected twice", d))
		}
		seen[d] = true
		backends[Backend(d)] = true
	}
	if len(backends) > 1 {
		add("warning", "devices use different llama.cpp backends; this needs a llama-server build that includes all of them")
	}
	if len(p.Devices) > 1 {
		if len(p.TensorSplit) != 0 && len(p.TensorSplit) != len(p.Devices) {
			add("error", "tensor split needs one value per selected device")
		}
		if p.MainDevice != "" && !seen[p.MainDevice] {
			add("error", "main device must be one of the selected devices")
		}
		if p.SplitMode == SplitTensor && (isQuantKV(p.KVCacheK) || isQuantKV(p.KVCacheV)) {
			add("error", "split mode 'tensor' cannot be used with a quantized KV cache")
		}
	}
	return out
}

// Backend returns the backend prefix of a llama.cpp device name ("Vulkan1" -> "Vulkan").
func Backend(device string) string {
	return strings.TrimRight(device, "0123456789")
}

func isQuantKV(t string) bool {
	switch strings.ToLower(t) {
	case "", "f16", "f32", "bf16":
		return false
	}
	return true
}

// Generate builds the cmd and env. It returns an error if Validate reports errors.
func (p Placement) Generate() (Generated, error) {
	for _, is := range p.Validate() {
		if is.Level == "error" {
			return Generated{}, errors.New(is.Message)
		}
	}

	args := []string{quote(p.Binary), "--port", "${PORT}", "-m", quote(p.Model)}
	args = append(args, "--device", strings.Join(p.Devices, ","))

	ngl := p.GPULayers
	if ngl < 0 {
		ngl = 999
	}
	args = append(args, "-ngl", strconv.Itoa(ngl))

	if len(p.Devices) > 1 {
		mode := p.SplitMode
		if mode == "" {
			mode = SplitLayer
		}
		args = append(args, "-sm", string(mode))
		if len(p.TensorSplit) == len(p.Devices) {
			parts := make([]string, len(p.TensorSplit))
			for i, v := range p.TensorSplit {
				parts[i] = strconv.Itoa(v)
			}
			args = append(args, "-ts", strings.Join(parts, ","))
		}
		// -mg is an index into the --device list.
		// TODO(verify): confirm against current llama.cpp that -mg is relative to --device.
		if p.MainDevice != "" {
			args = append(args, "-mg", strconv.Itoa(indexOf(p.Devices, p.MainDevice)))
		}
	}

	if p.Ctx > 0 {
		args = append(args, "-c", strconv.Itoa(p.Ctx))
	}
	if p.KVCacheK != "" {
		args = append(args, "-ctk", p.KVCacheK)
	}
	if p.KVCacheV != "" {
		args = append(args, "-ctv", p.KVCacheV)
	}
	if p.FlashAttn != "" {
		args = append(args, "-fa", p.FlashAttn)
	}
	if s := strings.TrimSpace(p.ExtraArgs); s != "" {
		args = append(args, s)
	}

	return Generated{Cmd: strings.Join(args, " "), Env: append([]string(nil), p.Env...)}, nil
}

func indexOf(xs []string, v string) int {
	for i, x := range xs {
		if x == v {
			return i
		}
	}
	return 0
}

func quote(s string) string {
	if strings.ContainsAny(s, " \t") {
		return `"` + s + `"`
	}
	return s
}
