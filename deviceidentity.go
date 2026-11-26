package main

import (
	"context"
	"fmt"
	"time"

	"github.com/packstring/packstring/internal/configstore"
	"github.com/packstring/packstring/internal/devices"
	"github.com/packstring/packstring/internal/gpu"
	"github.com/packstring/packstring/internal/lanes"
	"github.com/packstring/packstring/internal/library"
)

// PreviewFixDevice replaces reordered llama.cpp names with the names that now
// identify the same physical GPUs. It only returns a config preview.
func (m *ModelsService) PreviewFixDevice(id string) (ConfigPreview, error) {
	if m.lanes == nil {
		return ConfigPreview{}, fmt.Errorf("GPU lanes are unavailable")
	}
	d, err := m.loadConfig()
	if err != nil {
		return ConfigPreview{}, err
	}
	models, err := configstore.Models(d.Text)
	if err != nil {
		return ConfigPreview{}, err
	}
	i := -1
	for n := range models {
		if models[n].ID == id {
			i = n
			break
		}
	}
	if i < 0 {
		return ConfigPreview{}, fmt.Errorf("%s isn't in config.yaml", id)
	}
	s := models[i]
	global := configstore.GlobalMacros(d.Text)
	c := lanes.Parse(lanes.Expand(s.Cmd, s.ID, s.Macros, global))
	if !c.LlamaServer || len(c.Devices) == 0 {
		return ConfigPreview{}, fmt.Errorf("%s has no explicit llama-server --device", id)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	ds, err := m.lanes.refreshDevices(ctx, c.Binary, library.ExpandEnv(s.Env))
	if err != nil {
		return ConfigPreview{}, fmt.Errorf("couldn't map %s's devices: %v", id, err)
	}
	gpus := m.lanes.gpuInfo()
	mapped := devices.Match(gpus, ds)
	remembered := m.st.get().DeviceIdentities[id]
	mismatches := devices.Compare(gpus, mapped, remembered)
	if len(mismatches) == 0 {
		return ConfigPreview{}, fmt.Errorf("%s's device mapping has not changed", id)
	}
	byName := map[string]gpu.Identity{}
	for _, mismatch := range mismatches {
		byName[mismatch.Device] = mismatch.Expected
	}
	wanted := append([]string(nil), c.Devices...)
	for n, name := range wanted {
		if expected, ok := byName[name]; ok {
			current, found := devices.DeviceForIdentity(gpus, mapped, expected)
			if !found {
				return ConfigPreview{}, fmt.Errorf("couldn't find the remembered GPU for %s", name)
			}
			wanted[n] = current
		}
	}
	cmd, err := lanes.RewriteDevices(s.Cmd, wanted)
	if err != nil {
		return ConfigPreview{}, fmt.Errorf("couldn't rewrite --device: %w", err)
	}
	text, err := configstore.SetValue(d.Text, []string{"models", id, "cmd"}, cmd)
	if err != nil {
		return ConfigPreview{}, fmt.Errorf("couldn't update cmd: %w", err)
	}
	notes := make([]string, 0, len(mismatches))
	for _, mismatch := range mismatches {
		for n, old := range c.Devices {
			if old == mismatch.Device {
				notes = append(notes, fmt.Sprintf("%s → %s (%s)", old, wanted[n], mismatch.Expected.Name))
				break
			}
		}
	}
	return ConfigPreview{Current: d.Text, Text: normalizeConfigText(text), BaseHash: d.Hash, ID: id, Notes: notes}, nil
}

// SaveFixDevice commits a reviewed reorder fix through ConfigService.
func (m *ModelsService) SaveFixDevice(id string, p ConfigPreview) MoveResult {
	if m.lanes == nil {
		return MoveResult{Error: "GPU lanes are unavailable"}
	}
	prev := m.lanes.RunningIDs()
	res, err := m.cfg.save(p.Text, p.BaseHash, false)
	if err != nil {
		return MoveResult{Error: err.Error()}
	}
	if res.Conflict {
		return MoveResult{Error: "config.yaml changed on disk meanwhile; try again"}
	}
	if !res.Saved {
		msg := "llama-swap rejected the change"
		if len(res.Problems) > 0 {
			msg += ": " + res.Problems[0].Message
		}
		return MoveResult{Error: msg}
	}
	m.rememberModelFromConfig(id, p.Text)
	m.lanes.RestoreAfterReload(prev, "")
	return MoveResult{Moved: true, Notes: p.Notes}
}

// rememberModelFromConfig updates identity keys after a successful placement
// or any reviewed operation that changes --device.
func (m *ModelsService) rememberModelFromConfig(id, text string) {
	models, err := configstore.Models(text)
	if err != nil {
		return
	}
	global := configstore.GlobalMacros(text)
	for _, model := range models {
		if model.ID == id {
			m.lanes.rememberModelDevices(model.ID, model.Cmd, model.Macros, global, model.Env)
			return
		}
	}
}
