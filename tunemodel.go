package main

import (
	"context"
	"fmt"
	"math"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/packstring/packstring/internal/capacity"
	"github.com/packstring/packstring/internal/configstore"
	"github.com/packstring/packstring/internal/devices"
	"github.com/packstring/packstring/internal/estimator"
	"github.com/packstring/packstring/internal/gpu"
	"github.com/packstring/packstring/internal/lanes"
	"github.com/packstring/packstring/internal/library"
	"github.com/packstring/packstring/internal/logstore"
	"github.com/packstring/packstring/internal/presets"
)

// TuneView is the current command and the presets applicable to its model
// file. It is read before the user changes anything.
type TuneView struct {
	ID        string           `json:"id"`
	Name      string           `json:"name"`
	ModelPath string           `json:"modelPath"`
	Cmd       lanes.Cmd        `json:"cmd"`
	Settings  lanes.Tuning     `json:"settings"`
	GPUs      []int            `json:"gpus"`
	Presets   []presets.Preset `json:"presets"`
}

type TuneResult struct {
	Tuned    bool     `json:"tuned"`
	Error    string   `json:"error"`
	Warnings []string `json:"warnings"`
}

func (m *ModelsService) tunedModel(id string) (configstore.Doc, configstore.ModelSummary, lanes.Cmd, error) {
	d, err := m.loadConfig()
	if err != nil {
		return configstore.Doc{}, configstore.ModelSummary{}, lanes.Cmd{}, err
	}
	models, err := configstore.Models(d.Text)
	if err != nil {
		return configstore.Doc{}, configstore.ModelSummary{}, lanes.Cmd{}, err
	}
	for _, s := range models {
		if s.ID != id {
			continue
		}
		c := lanes.Parse(lanes.Expand(s.Cmd, s.ID, s.Macros, configstore.GlobalMacros(d.Text)))
		if !c.LlamaServer {
			return configstore.Doc{}, configstore.ModelSummary{}, lanes.Cmd{}, fmt.Errorf("%s isn't a llama-server model", id)
		}
		return d, s, c, nil
	}
	return configstore.Doc{}, configstore.ModelSummary{}, lanes.Cmd{}, fmt.Errorf("%s isn't in config.yaml", id)
}

// Tune returns the parsed settings for one configured llama-server model.
func (m *ModelsService) Tune(id string) (TuneView, error) {
	_, s, c, err := m.tunedModel(id)
	if err != nil {
		return TuneView{}, err
	}
	var ps []presets.Preset
	if m.presets != nil {
		ps = m.presets.listForModel(c.Model)
	}
	return TuneView{ID: id, Name: s.Name, ModelPath: c.Model, Cmd: c, Settings: lanes.TuningFromCmd(c), GPUs: m.tuneGPUs(c, s.Env), Presets: ps}, nil
}

// PreviewTune rewrites only llama-server tuning arguments and performs the
// same calibrated fit check used by the model placement flow. Fit warnings
// are advisory: llama-swap is still allowed to try the requested settings.
func (m *ModelsService) PreviewTune(id string, settings lanes.Tuning) (ConfigPreview, error) {
	d, s, c, err := m.tunedModel(id)
	if err != nil {
		return ConfigPreview{}, err
	}
	if err := validateTuning(settings); err != nil {
		return ConfigPreview{}, err
	}
	cmd, err := lanes.Rewrite(s.Cmd, settings)
	if err != nil {
		return ConfigPreview{}, fmt.Errorf("couldn't rewrite cmd: %w", err)
	}
	text, err := configstore.SetValue(d.Text, []string{"models", id, "cmd"}, cmd)
	if err != nil {
		return ConfigPreview{}, fmt.Errorf("couldn't update cmd: %w", err)
	}
	warnings := m.tuneWarnings(c, settings, s.Env)
	return ConfigPreview{Current: d.Text, Text: normalizeConfigText(text), BaseHash: d.Hash, ID: id,
		Notes: tuneNotes(c.Model, settings), Warnings: warnings}, nil
}

func tuneNotes(model string, settings lanes.Tuning) []string {
	notes := []string{"updates llama-server tuning for " + filepath.Base(model)}
	switch {
	case settings.ChatTemplateFile != "":
		notes = append(notes, "uses --chat-template-file and adds --jinja for the selected template file")
	case settings.ChatTemplate != "":
		notes = append(notes, "uses the built-in llama.cpp chat template "+settings.ChatTemplate)
	default:
		notes = append(notes, "uses the model's chat-template default")
	}
	return notes
}

// SaveTune writes a reviewed tune preview and restores models that were
// running before llama-swap reloaded config.yaml.
func (m *ModelsService) SaveTune(id string, p ConfigPreview) TuneResult {
	prev := m.lanes.RunningIDs()
	res, err := m.cfg.save(p.Text, p.BaseHash, false)
	if err != nil {
		return TuneResult{Error: err.Error(), Warnings: p.Warnings}
	}
	if res.Conflict {
		return TuneResult{Error: "config.yaml changed on disk meanwhile; try again", Warnings: p.Warnings}
	}
	if !res.Saved {
		msg := "llama-swap rejected the change"
		if len(res.Problems) > 0 {
			msg += ": " + res.Problems[0].Message
		}
		return TuneResult{Error: msg, Warnings: p.Warnings}
	}
	logEvent(id, logstore.Info, "Tuned %s's llama-server settings", id)
	m.lanes.restoreAfterReload(prev, "")
	return TuneResult{Tuned: true, Warnings: p.Warnings}
}

func validateTuning(s lanes.Tuning) error {
	for name, value := range map[string]string{
		"context": s.Ctx, "batch": s.Batch, "ubatch": s.UBatch, "GPU layers": s.GPULayers,
		"CPU expert layers": s.CPUMoE, "threads": s.Threads, "parallel": s.Parallel,
	} {
		if value != "" {
			if _, err := strconv.Atoi(value); err != nil {
				return fmt.Errorf("%s must be a whole number", name)
			}
		}
	}
	for name, value := range map[string]string{"temperature": s.Temp, "top-p": s.TopP, "repeat penalty": s.RepeatPenalty} {
		if value != "" {
			f, err := strconv.ParseFloat(value, 64)
			if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
				return fmt.Errorf("%s must be a number", name)
			}
		}
	}
	return nil
}

func (m *ModelsService) tuneGPUs(c lanes.Cmd, env []string) []int {
	if len(c.Devices) == 0 || m.lanes == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	ds, err := m.lanes.listDevices(ctx, c.Binary, library.ExpandEnv(env))
	if err != nil {
		return nil
	}
	matched := devices.Match(m.lanes.gpuInfo(), ds)
	byName := map[string]devices.Mapped{}
	for _, d := range matched {
		byName[d.Name] = d
	}
	seen := map[int]bool{}
	var out []int
	for _, name := range c.Devices {
		if d, ok := byName[name]; ok && d.GPU >= 0 && !seen[d.GPU] {
			seen[d.GPU] = true
			out = append(out, d.GPU)
		}
	}
	return out
}

func (m *ModelsService) tuneWarnings(c lanes.Cmd, s lanes.Tuning, env []string) []string {
	gpus := m.tuneGPUs(c, env)
	if len(gpus) == 0 || c.Model == "" {
		return []string{"VRAM fit could not be checked because the model's physical GPU mapping is unavailable."}
	}
	ctx := defaultCtx
	if s.Ctx != "" {
		ctx, _ = strconv.Atoi(s.Ctx)
	}
	kvK, kvV := s.KV, s.KVV
	if kvK == "" {
		kvK = "f16"
	}
	if kvV == "" {
		kvV = "f16"
	}
	est, err := estimator.Estimate(estimator.Request{Model: c.Model, MMProj: c.MMProj, Ctx: ctx, KVTypeK: kvK, KVTypeV: kvV, FlashAttn: strings.ToLower(s.FlashAttn) != "off", Split: tuneSplit(c.TensorSplit)})
	if err != nil || len(est.PerGPUMiB) == 0 {
		return []string{fmt.Sprintf("VRAM fit could not be checked: %v", err)}
	}
	if s.CPUMoE != "" {
		cpu, _ := strconv.Atoi(s.CPUMoE)
		if cpu > 0 {
			_, perLayer, layerErr := estimator.ExpertLayers(c.Model)
			if layerErr == nil {
				for i := range est.PerGPUMiB {
					est.PerGPUMiB[i] -= cpu * perLayer
				}
			}
		}
	}
	all := m.lanes.gpuInfo()
	byIndex := map[int]gpu.GPU{}
	for _, g := range all {
		byIndex[g.Index] = g
	}
	other := m.lanes.otherMiB(all)
	var warnings []string
	for i, index := range gpus {
		g, ok := byIndex[index]
		if !ok {
			continue
		}
		need := est.PerGPUMiB[0]
		if i < len(est.PerGPUMiB) {
			need = est.PerGPUMiB[i]
		}
		need = m.correctedNeed(need, g)
		switch fitOn(need, g, m.freeMiB(), other) {
		case FitTooBig:
			warnings = append(warnings, fmt.Sprintf("%s may not fit: calibrated estimate is %.1f GiB, beyond its %.1f GiB model pool.", g.Name, gib(need), gib(g.TotalMiB-capacity.HeadroomMiB)))
		case FitOthers:
			warnings = append(warnings, othersInTheWay(g, need, other[index], g.TotalMiB-capacity.HeadroomMiB))
		}
	}
	return warnings
}

func tuneSplit(raw string) []int {
	var out []int
	for _, part := range strings.Split(raw, ",") {
		n, err := strconv.Atoi(strings.TrimSpace(part))
		if err != nil || n <= 0 {
			return nil
		}
		out = append(out, n)
	}
	return out
}
