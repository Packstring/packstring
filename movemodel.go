package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/packstring/packstring/internal/calibration"
	"github.com/packstring/packstring/internal/capacity"
	"github.com/packstring/packstring/internal/configstore"
	"github.com/packstring/packstring/internal/devices"
	"github.com/packstring/packstring/internal/estimator"
	fitcheck "github.com/packstring/packstring/internal/fit"
	"github.com/packstring/packstring/internal/gpu"
	"github.com/packstring/packstring/internal/lanes"
	"github.com/packstring/packstring/internal/library"
	"github.com/packstring/packstring/internal/logstore"
)

// MoveResult reports a drag of a model onto another GPU lane.
type MoveResult struct {
	Moved bool     `json:"moved"`
	Error string   `json:"error"`
	Notes []string `json:"notes"` // what changed, e.g. the build
}

// BuildSwitchResult reports a reviewed build change for one configured model.
type BuildSwitchResult struct {
	Switched bool     `json:"switched"`
	Error    string   `json:"error"`
	Notes    []string `json:"notes"`
}

// switchModel loads the configured model and maps its one selected device to
// a physical GPU. Switching a split or unpinned command needs a different
// retargeting policy, so the UI leaves those commands in the Config editor.
func (m *ModelsService) switchModel(id string) (configstore.Doc, configstore.ModelSummary, lanes.Cmd, []gpu.GPU, int, string, []BackendView, error) {
	d, err := m.loadConfig()
	if err != nil {
		return configstore.Doc{}, configstore.ModelSummary{}, lanes.Cmd{}, nil, -1, "", nil, err
	}
	models, err := configstore.Models(d.Text)
	if err != nil {
		return configstore.Doc{}, configstore.ModelSummary{}, lanes.Cmd{}, nil, -1, "", nil, err
	}
	i := slices.IndexFunc(models, func(s configstore.ModelSummary) bool { return s.ID == id })
	if i < 0 {
		return configstore.Doc{}, configstore.ModelSummary{}, lanes.Cmd{}, nil, -1, "", nil, fmt.Errorf("%s isn't in config.yaml", id)
	}
	s := models[i]
	c := lanes.Parse(lanes.Expand(s.Cmd, s.ID, s.Macros, configstore.GlobalMacros(d.Text)))
	if !c.LlamaServer || len(c.Devices) != 1 {
		return configstore.Doc{}, configstore.ModelSummary{}, lanes.Cmd{}, nil, -1, "", nil, fmt.Errorf("switching builds is available for models with one explicit --device")
	}
	all := m.lanes.gpuInfo()
	// --list-devices can hang on a driver problem; don't let it block the UI.
	listCtx, cancelList := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancelList()
	ds, err := m.lanes.listDevices(listCtx, c.Binary, library.ExpandEnv(s.Env))
	if err != nil {
		return configstore.Doc{}, configstore.ModelSummary{}, lanes.Cmd{}, nil, -1, "", nil, fmt.Errorf("couldn't map %s's device: %v", id, err)
	}
	var gpuIndex = -1
	for _, d := range devices.Match(all, ds) {
		if d.Name == c.Devices[0] {
			gpuIndex = d.GPU
			break
		}
	}
	if gpuIndex < 0 {
		return configstore.Doc{}, configstore.ModelSummary{}, lanes.Cmd{}, nil, -1, "", nil, fmt.Errorf("couldn't map %s's device to a GPU", id)
	}
	framework := strings.TrimRight(c.Devices[0], "0123456789")
	views := m.readyBackends()
	var options []BackendView
	for _, b := range views {
		if strings.EqualFold(filepath.Clean(b.Path), filepath.Clean(c.Binary)) || !b.Checked || b.Error != "" || !slices.Contains(b.GPUs, gpuIndex) {
			continue
		}
		if framework != "" && !strings.EqualFold(b.Framework, framework) {
			continue
		}
		options = append(options, b)
	}
	return d, s, c, all, gpuIndex, framework, options, nil
}

// CompatibleBuilds lists installed builds of the current model's backend
// flavor that can use the same physical GPU.
func (m *ModelsService) CompatibleBuilds(id string) ([]BackendView, error) {
	_, _, _, _, _, _, options, err := m.switchModel(id)
	return options, err
}

// PreviewSwitchBuild builds a config preview; it never writes config.yaml.
func (m *ModelsService) PreviewSwitchBuild(id, buildPath string) (ConfigPreview, error) {
	d, s, c, all, gpuIndex, framework, options, err := m.switchModel(id)
	if err != nil {
		return ConfigPreview{}, err
	}
	i := slices.IndexFunc(options, func(b BackendView) bool { return strings.EqualFold(filepath.Clean(b.Path), filepath.Clean(buildPath)) })
	if i < 0 {
		if target, ok := m.backend(buildPath); ok && target.Error != "" {
			return ConfigPreview{}, fmt.Errorf("%s", target.Error)
		}
		return ConfigPreview{}, fmt.Errorf("that build is not compatible with %s", id)
	}
	target := options[i]
	dev := deviceOn(target.Devices, gpuIndex, framework)
	if dev == "" {
		return ConfigPreview{}, fmt.Errorf("%s has no device for the selected GPU", target.Label)
	}
	newCmd, err := lanes.Retarget(s.Cmd, dev, target.Path)
	if err != nil {
		return ConfigPreview{}, err
	}
	text, err := configstore.SetValue(d.Text, []string{"models", id, "cmd"}, newCmd)
	if err != nil {
		return ConfigPreview{}, fmt.Errorf("couldn't rewrite cmd: %v", err)
	}
	var env []string
	for _, e := range s.Env {
		if !isLMStudioVendorPath(e) {
			env = append(env, e)
		}
	}
	env = append(env, target.Env...)
	if len(env) == 0 {
		text, err = configstore.DeleteEntry(text, []string{"models", id, "env"})
	} else {
		text, err = configstore.ReplaceEntry(text, []string{"models", id, "env"}, env)
	}
	if err != nil {
		return ConfigPreview{}, fmt.Errorf("couldn't update env: %v", err)
	}
	_ = all // the physical GPU mapping is part of switchModel's validation
	return ConfigPreview{Current: d.Text, Text: normalizeConfigText(text), BaseHash: d.Hash, ID: id,
		Notes: []string{fmt.Sprintf("switches %s to %s on %s", filepath.Base(c.Binary), target.Label, dev)}}, nil
}

// SaveSwitchBuild writes a previously reviewed build switch.
func (m *ModelsService) SaveSwitchBuild(id string, p ConfigPreview) BuildSwitchResult {
	prev := m.lanes.RunningIDs()
	res, err := m.cfg.save(p.Text, p.BaseHash, false)
	if err != nil {
		return BuildSwitchResult{Error: err.Error()}
	}
	if res.Conflict {
		return BuildSwitchResult{Error: "config.yaml changed on disk meanwhile; try again"}
	}
	if !res.Saved {
		msg := "llama-swap rejected the change"
		if len(res.Problems) > 0 {
			msg += ": " + res.Problems[0].Message
		}
		return BuildSwitchResult{Error: msg}
	}
	logEvent(id, logstore.Info, "Switched %s's llama-server build: %s", id, strings.Join(p.Notes, "; "))
	m.rememberModelFromConfig(id, p.Text)
	m.lanes.restoreAfterReload(prev, "")
	return BuildSwitchResult{Switched: true, Notes: p.Notes}
}

// PreviewUseBackend changes a model to a measured build while preserving its
// current one- or two-GPU placement. It never writes config.yaml.
func (m *ModelsService) PreviewUseBackend(id, buildPath string) (ConfigPreview, error) {
	d, err := m.loadConfig()
	if err != nil {
		return ConfigPreview{}, err
	}
	models, err := configstore.Models(d.Text)
	if err != nil {
		return ConfigPreview{}, err
	}
	var summary *configstore.ModelSummary
	for i := range models {
		if models[i].ID == id {
			summary = &models[i]
			break
		}
	}
	if summary == nil {
		return ConfigPreview{}, fmt.Errorf("%s isn't in config.yaml", id)
	}
	c := lanes.Parse(lanes.Expand(summary.Cmd, summary.ID, summary.Macros, configstore.GlobalMacros(d.Text)))
	if !c.LlamaServer || len(c.Devices) == 0 {
		return ConfigPreview{}, errors.New("backend selection needs an explicit llama-server device")
	}
	target, ok := m.backend(buildPath)
	if !ok || !target.Checked || target.Error != "" {
		return ConfigPreview{}, errors.New("that llama.cpp build is unavailable")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	currentDevices, err := m.lanes.refreshDevices(ctx, c.Binary, library.ExpandEnv(summary.Env))
	if err != nil {
		return ConfigPreview{}, fmt.Errorf("couldn't map the current backend: %v", err)
	}
	all := m.lanes.gpuInfo()
	current := devices.Match(all, currentDevices)
	byName := map[string]devices.Mapped{}
	for _, device := range current {
		byName[device.Name] = device
	}
	targetByGPU := map[int]string{}
	for _, device := range target.Devices {
		if device.GPU >= 0 {
			targetByGPU[device.GPU] = device.Name
		}
	}
	wanted := make([]string, len(c.Devices))
	seen := map[int]bool{}
	for i, name := range c.Devices {
		mapped, found := byName[name]
		if !found || mapped.GPU < 0 {
			return ConfigPreview{}, fmt.Errorf("couldn't map %s to a physical GPU", name)
		}
		if seen[mapped.GPU] {
			continue
		}
		seen[mapped.GPU] = true
		wanted[i] = targetByGPU[mapped.GPU]
		if wanted[i] == "" {
			return ConfigPreview{}, fmt.Errorf("%s cannot use every GPU in this lane", target.Label)
		}
	}
	newCmd, err := lanes.RetargetDevices(summary.Cmd, wanted, target.Path)
	if err != nil {
		return ConfigPreview{}, fmt.Errorf("couldn't rewrite cmd: %w", err)
	}
	text, err := configstore.SetValue(d.Text, []string{"models", id, "cmd"}, newCmd)
	if err != nil {
		return ConfigPreview{}, err
	}
	var env []string
	for _, entry := range summary.Env {
		if !isLMStudioVendorPath(entry) {
			env = append(env, entry)
		}
	}
	env = append(env, target.Env...)
	if len(env) == 0 {
		text, err = configstore.DeleteEntry(text, []string{"models", id, "env"})
	} else {
		text, err = configstore.ReplaceEntry(text, []string{"models", id, "env"}, env)
	}
	if err != nil {
		return ConfigPreview{}, err
	}
	return ConfigPreview{Current: d.Text, Text: normalizeConfigText(text), BaseHash: d.Hash, ID: id,
		Notes: []string{"switches to " + target.Label + " on the same GPU lane"}}, nil
}

// readyBackends returns the builds once --list-devices has run on all of
// them (up to a minute on first use).
func (m *ModelsService) readyBackends() []BackendView {
	deadline := time.Now().Add(time.Minute)
	for {
		views := m.Backends()
		if time.Now().After(deadline) || !slices.ContainsFunc(views, func(b BackendView) bool { return !b.Checked }) {
			return views
		}
		time.Sleep(300 * time.Millisecond)
	}
}

// preferBuild keeps the fixed rule available to callers and older tests. The
// model-aware paths use selectBuild so saved measurements can override it.
func preferBuild(views []BackendView, g gpu.GPU) *BackendView {
	b, _ := selectBuild(views, nil, "", g, "", 0, false)
	return b
}

// preferBuildFor applies the same vendor preference to a single GPU or a
// split placement. Mixed-vendor placements can only use a build seeing all of
// the selected GPUs, which is normally Vulkan.
func preferBuildFor(views []BackendView, gpus []gpu.GPU) *BackendView {
	if len(gpus) == 1 {
		return preferBuild(views, gpus[0])
	}
	if len(gpus) == 0 {
		return nil
	}
	var usable []BackendView
	for _, b := range views {
		if !b.Checked || b.Error != "" {
			continue
		}
		allVisible := true
		for _, g := range gpus {
			if !slices.Contains(b.GPUs, g.Index) {
				allVisible = false
				break
			}
		}
		if !allVisible {
			continue
		}
		usable = append(usable, b)
	}
	want := ""
	allSame := true
	for _, g := range gpus {
		if want == "" {
			want = g.Vendor
		} else if want != g.Vendor {
			allSame = false
		}
	}
	framework := map[string]string{"nvidia": "CUDA", "amd": "ROCm"}[want]
	if framework == "" || !allSame {
		framework = "Vulkan" // mixed vendors, or one without its own backend here (e.g. Intel)
	}
	for _, b := range usable {
		if b.Framework == framework {
			copy := b
			return &copy
		}
	}
	if len(usable) > 0 {
		return &usable[0]
	}
	return nil
}

func deviceOn(ms []devices.Mapped, gpuIndex int, preferBackend string) string {
	name := ""
	for _, d := range ms {
		if d.GPU == gpuIndex {
			if d.Backend == preferBackend {
				return d.Name
			}
			if name == "" {
				name = d.Name
			}
		}
	}
	return name
}

func deviceNamesFor(ms []devices.Mapped, gpuIndexes []int, backend string) []string {
	out := make([]string, 0, len(gpuIndexes))
	for _, index := range gpuIndexes {
		if name := deviceOn(ms, index, backend); name != "" {
			out = append(out, name)
		}
	}
	return out
}

// isLMStudioVendorPath matches the PATH entry Packstring adds for LM
// Studio's CUDA builds, which must go when the model changes build.
func isLMStudioVendorPath(e string) bool {
	low := strings.ToLower(e)
	return strings.HasPrefix(low, "path=") && strings.Contains(low, `\extensions\backends\vendor\`)
}

// PreviewMove builds a moved model config without writing it.
func (m *ModelsService) PreviewMove(id string, gpuIndex int) (ConfigPreview, error) {
	return m.previewMove(id, gpuIndex, "")
}

// PreviewMoveToBuild builds a moved model config using a specific build. The
// caller still has to show the returned config preview before saving it.
func (m *ModelsService) PreviewMoveToBuild(id string, gpuIndex int, buildPath string) (ConfigPreview, error) {
	if strings.TrimSpace(buildPath) == "" {
		return ConfigPreview{}, fmt.Errorf("build path is empty")
	}
	return m.previewMove(id, gpuIndex, buildPath)
}

// PreviewSplit builds a reviewed config change for a measured two-GPU split.
// It follows the same move/save path as a single-GPU move and never writes.
func (m *ModelsService) PreviewSplit(id string, gpuIndexes, split []int, buildPath string) (ConfigPreview, error) {
	if len(gpuIndexes) != 2 || len(split) != 2 || split[0] <= 0 || split[1] <= 0 || split[0]+split[1] != 100 {
		return ConfigPreview{}, fmt.Errorf("split needs two GPUs and percentages adding up to 100")
	}
	if gpuIndexes[0] == gpuIndexes[1] {
		return ConfigPreview{}, fmt.Errorf("split needs two different GPUs")
	}
	if strings.TrimSpace(buildPath) == "" {
		return ConfigPreview{}, fmt.Errorf("build path is empty")
	}
	d, err := m.loadConfig()
	if err != nil {
		return ConfigPreview{}, err
	}
	models, err := configstore.Models(d.Text)
	if err != nil {
		return ConfigPreview{}, err
	}
	i := slices.IndexFunc(models, func(s configstore.ModelSummary) bool { return s.ID == id })
	if i < 0 {
		return ConfigPreview{}, fmt.Errorf("%s isn't in config.yaml", id)
	}
	s := models[i]
	global := configstore.GlobalMacros(d.Text)
	c := lanes.Parse(lanes.Expand(s.Cmd, s.ID, s.Macros, global))
	if !c.LlamaServer {
		return ConfigPreview{}, fmt.Errorf("only llama-server models can be split")
	}

	all := m.lanes.gpuInfo()
	byIndex := map[int]gpu.GPU{}
	for _, g := range all {
		byIndex[g.Index] = g
	}
	var selected []gpu.GPU
	for _, index := range gpuIndexes {
		g, ok := byIndex[index]
		if !ok {
			return ConfigPreview{}, fmt.Errorf("unknown GPU %d", index)
		}
		if !m.lanes.placementAllowed(g) {
			return ConfigPreview{}, fmt.Errorf("%s is an integrated GPU; enable it in GPU settings before splitting a model there", g.Name)
		}
		selected = append(selected, g)
	}

	var build *BackendView
	for _, candidate := range m.readyBackends() {
		if strings.EqualFold(filepath.Clean(candidate.Path), filepath.Clean(buildPath)) {
			copy := candidate
			build = &copy
			break
		}
	}
	if build != nil && build.Error != "" {
		return ConfigPreview{}, fmt.Errorf("%s", build.Error)
	}
	if build == nil || !build.Checked {
		return ConfigPreview{}, fmt.Errorf("the selected build is unavailable")
	}
	if !strings.EqualFold(build.Framework, "Vulkan") {
		return ConfigPreview{}, fmt.Errorf("split models need a Vulkan build")
	}
	indexes := make([]int, len(selected))
	for i, g := range selected {
		indexes[i] = g.Index
	}
	deviceNames := deviceNamesFor(build.Devices, indexes, "Vulkan")
	if len(deviceNames) != len(selected) {
		for _, g := range selected {
			if deviceOn(build.Devices, g.Index, "Vulkan") == "" {
				return ConfigPreview{}, fmt.Errorf("%s cannot use %s", build.Label, g.Name)
			}
		}
	}

	newCmd, err := lanes.Retarget(s.Cmd, strings.Join(deviceNames, ","), build.Path)
	if err != nil {
		return ConfigPreview{}, err
	}
	newCmd += fmt.Sprintf(" -sm layer -ts %d,%d -mg 0", split[0], split[1])
	text := d.Text
	text, err = configstore.SetValue(text, []string{"models", id, "cmd"}, newCmd)
	if err != nil {
		return ConfigPreview{}, fmt.Errorf("couldn't update cmd: %w", err)
	}
	if !strings.EqualFold(filepath.Clean(c.Binary), filepath.Clean(build.Path)) {
		var env []string
		for _, e := range s.Env {
			if !isLMStudioVendorPath(e) {
				env = append(env, e)
			}
		}
		env = append(env, build.Env...)
		if len(env) == 0 {
			text, err = configstore.DeleteEntry(text, []string{"models", id, "env"})
		} else {
			text, err = configstore.ReplaceEntry(text, []string{"models", id, "env"}, env)
		}
		if err != nil {
			return ConfigPreview{}, fmt.Errorf("couldn't update env: %w", err)
		}
	}

	ctx := c.Ctx
	if ctx <= 0 {
		ctx = defaultCtx
	}
	est, err := estimator.Estimate(estimator.Request{Model: c.Model, MMProj: c.MMProj, Ctx: ctx, KVTypeK: c.KV, KVTypeV: c.KVV, FlashAttn: c.FlashAttn != "off", Split: split})
	if err != nil {
		return ConfigPreview{}, fmt.Errorf("couldn't size %s for the split: %w", id, err)
	}
	if len(est.PerGPUMiB) != len(selected) {
		return ConfigPreview{}, fmt.Errorf("couldn't size %s for the split: expected %d GPU estimates, got %d", id, len(selected), len(est.PerGPUMiB))
	}
	correction := m.lanes.correction("Vulkan")
	pools := map[string]int{}
	for _, g := range all {
		pools[lanes.PoolName(all, g)] = g.TotalMiB - m.lanes.headroom(g)
	}
	for k, v := range configstore.CapacityPools(text) {
		pools[k] = v
	}
	caps := map[string]int{}
	var notes []string
	fitResult := m.fitFor(selected, est.PerGPUMiB, split, ctx, c.MMProj != "", false, "Vulkan")
	if fitResult.Overall == fitcheck.WontFit {
		return ConfigPreview{}, fmt.Errorf("%s", fitFailureMessage(fitResult))
	}
	if fitResult.Overall == fitcheck.Tight {
		notes = append(notes, "warning: split fit is tight; loading is allowed but may fail in a long session")
	}
	for j, g := range selected {
		need := fitResult.GPUs[j].NeededMiB
		pool := lanes.PoolName(all, g)
		if need > pools[pool] {
			return ConfigPreview{}, fmt.Errorf("%s needs ~%.1f GiB, more than %s's %.1f GiB pool", id, gib(need), g.Name, gib(pools[pool]))
		}
		caps[pool] = need
	}
	if text, err = configstore.EnsurePools(text, pools); err != nil {
		return ConfigPreview{}, err
	}
	if text, err = configstore.ReplaceEntry(text, []string{"models", id, "capacities"}, caps); err != nil {
		return ConfigPreview{}, fmt.Errorf("couldn't update capacities: %w", err)
	}
	notes = append(notes, fmt.Sprintf("split across %s as %d/%d", strings.Join(deviceNames, "/"), split[0], split[1]))
	if !strings.EqualFold(filepath.Clean(c.Binary), filepath.Clean(build.Path)) {
		notes = append(notes, "switched to "+build.Label)
	}
	if note := calibration.Note(correction); note != "" {
		notes = append(notes, "calibration "+note)
	}
	return ConfigPreview{Current: d.Text, Text: normalizeConfigText(text), BaseHash: d.Hash, Notes: notes, ID: id}, nil
}

// SaveSplit commits a previously reviewed split preview and restores a model
// that was running before the config reload.
func (m *ModelsService) SaveSplit(id string, p ConfigPreview) MoveResult {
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
	m.lanes.restoreAfterReload(prev, "")
	m.rememberModelFromConfig(id, p.Text)
	return MoveResult{Moved: true, Notes: p.Notes}
}

func (m *ModelsService) previewMove(id string, gpuIndex int, requestedBuild string) (ConfigPreview, error) {
	fail := func(f string, a ...any) (ConfigPreview, error) {
		msg := fmt.Sprintf(f, a...)
		logEvent(id, logstore.Warn, "Couldn't move %s to GPU %d: %s", id, gpuIndex, msg)
		return ConfigPreview{}, fmt.Errorf("%s", msg)
	}

	d, err := m.loadConfig()
	if err != nil {
		return fail("%v", err)
	}
	models, err := configstore.Models(d.Text)
	if err != nil {
		return fail("config.yaml doesn't parse: %v", err)
	}
	i := slices.IndexFunc(models, func(s configstore.ModelSummary) bool { return s.ID == id })
	if i < 0 {
		return fail("%s isn't in config.yaml", id)
	}
	s := models[i]
	global := configstore.GlobalMacros(d.Text)
	c := lanes.Parse(lanes.Expand(s.Cmd, s.ID, s.Macros, global))
	if !c.LlamaServer {
		return fail("only llama-server models can be moved; edit %s in the Config tab", id)
	}
	all := m.lanes.gpuInfo()
	gi := slices.IndexFunc(all, func(g gpu.GPU) bool { return g.Index == gpuIndex })
	if gi < 0 {
		return fail("unknown GPU %d", gpuIndex)
	}
	target := all[gi]
	if !m.lanes.placementAllowed(target) {
		return fail("%s is an integrated GPU; enable it in GPU settings before moving a model there", target.Name)
	}
	// An exact model pin follows the model when it moves. The normal lane
	// selector is used only when the model has no pin.
	if requestedBuild == "" {
		requestedBuild = m.ModelBuildPin(id).BuildPath
	}

	// Can the model's own build use the target GPU?
	var notes []string
	curBackend := ""
	if len(c.Devices) > 0 {
		curBackend = strings.TrimRight(c.Devices[0], "0123456789")
	}
	dev, newBin := "", ""
	var newEnv []string
	if ds, err := m.lanes.listDevices(context.Background(), c.Binary, library.ExpandEnv(s.Env)); err == nil {
		dev = deviceOn(devices.Match(all, ds), target.Index, curBackend)
	} else if m.lanes.serviceMode() {
		return fail("%v", err)
	}
	// Switch build when the current one can't use the target GPU, or when a
	// build of the target's preferred kind is installed (CUDA for NVIDIA,
	// ROCm or Vulkan for AMD) and the current one is another kind. So a
	// model dragged from the 7900 XTX (Vulkan) to the 4070 runs on CUDA.
	views := m.readyBackends()
	var pick *BackendView
	buildReason := ""
	if requestedBuild != "" {
		want := filepath.Clean(requestedBuild)
		for i := range views {
			if strings.EqualFold(filepath.Clean(views[i].Path), want) {
				if views[i].Error != "" {
					return fail("%v", views[i].Error)
				}
				if views[i].Checked && views[i].Error == "" && slices.Contains(views[i].GPUs, target.Index) {
					pick = &views[i]
				}
				break
			}
		}
		if pick == nil {
			return fail("the selected build cannot use %s", target.Name)
		}
	} else {
		pick, buildReason = m.selectBuildForGPUs(views, c.Model, []gpu.GPU{target}, benchPresetForSelection(), cpuMoEFromArgs(c.Args))
		if pick == nil && m.lanes.serviceMode() {
			for _, view := range views {
				if strings.Contains(view.Error, "device names couldn't be confirmed from the service") {
					return fail("%v", view.Error)
				}
			}
		}
	}
	switchBuild := requestedBuild != "" || dev == ""
	if pick != nil && dev != "" && pick.Framework != strings.TrimRight(dev, "0123456789") &&
		!strings.EqualFold(filepath.Clean(pick.Path), filepath.Clean(c.Binary)) {
		switchBuild = true
	}
	if requestedBuild != "" && strings.EqualFold(filepath.Clean(pick.Path), filepath.Clean(c.Binary)) && dev != "" {
		switchBuild = false
	}
	if switchBuild {
		if pick == nil {
			return fail("no llama-server build can use %s; download one in the Models tab", target.Name)
		}
		dev = deviceOn(pick.Devices, target.Index, pick.Framework)
		newBin = pick.Path
		for _, e := range s.Env {
			if !isLMStudioVendorPath(e) {
				newEnv = append(newEnv, e)
			}
		}
		newEnv = append(newEnv, pick.Env...)
		if buildReason != "" {
			notes = append(notes, buildReason)
		}
		notes = append(notes, fmt.Sprintf("switched to %s, which can use %s", pick.Label, target.Name))
	}
	if newBin == "" && len(c.Devices) == 1 && c.Devices[0] == dev {
		return ConfigPreview{Current: d.Text, Text: d.Text, BaseHash: d.Hash, Notes: []string{"already on " + target.Name}}, nil
	}

	newCmd, err := lanes.Retarget(s.Cmd, dev, newBin)
	if err != nil {
		return fail("%v", err)
	}
	text, err := configstore.SetValue(d.Text, []string{"models", id, "cmd"}, newCmd)
	if err != nil {
		return fail("couldn't rewrite cmd (%v); edit %s in the Config tab", err, id)
	}
	if newBin != "" {
		if len(newEnv) == 0 {
			text, err = configstore.DeleteEntry(text, []string{"models", id, "env"})
		} else {
			text, err = configstore.ReplaceEntry(text, []string{"models", id, "env"}, newEnv)
		}
		if err != nil {
			return fail("couldn't update env (%v); edit %s in the Config tab", err, id)
		}
	}
	notes = append(notes, fmt.Sprintf("--device %s", dev))

	// Move the VRAM reservation to the new card's pool.
	switch mode, _ := configstore.RoutingMode(text); mode {
	case "", "capacity":
		ctx := c.Ctx
		if ctx <= 0 {
			ctx = 4096
		}
		est, err := estimator.Estimate(estimator.Request{
			Model: c.Model, MMProj: c.MMProj, Ctx: ctx, KVType: c.KV, FlashAttn: c.FlashAttn != "off",
		})
		if err != nil || len(est.PerGPUMiB) == 0 {
			return fail("couldn't size %s for %s: %v", filepath.Base(c.Model), target.Name, err)
		}
		pool := lanes.PoolName(all, target)
		pools := map[string]int{pool: target.TotalMiB - m.lanes.headroom(target)}
		if size, ok := configstore.CapacityPools(text)[pool]; ok {
			pools[pool] = size
		}
		backend := library.FrameworkOf(c.Binary)
		if newBin != "" {
			backend = library.FrameworkOf(newBin)
		}
		correction := m.lanes.correction(backend)
		fitResult := m.fitFor([]gpu.GPU{target}, est.PerGPUMiB, nil, ctx, c.MMProj != "", false, backend)
		if fitResult.Overall == fitcheck.WontFit {
			return fail("%s", fitFailureMessage(fitResult))
		}
		if fitResult.Overall == fitcheck.Tight {
			notes = append(notes, "warning: "+fitFailureMessage(fitResult))
		}
		need := fitResult.GPUs[0].NeededMiB
		if need > pools[pool] {
			return fail("%s needs ~%.1f GiB, more than %s's %.1f GiB; lower its context or use a smaller quant", id, gib(need), target.Name, gib(pools[pool]))
		}
		if other := m.lanes.otherMiB(all)[target.Index]; capacity.BlockedByOthers(need, target.TotalMiB, other) {
			notes = append(notes, othersInTheWay(target, need, other, pools[pool]))
		}
		if text, err = configstore.EnsurePools(text, pools); err != nil {
			return fail("%v", err)
		}
		if text, err = configstore.ReplaceEntry(text, []string{"models", id, "capacities"}, map[string]int{pool: need}); err != nil {
			return fail("couldn't update capacities (%v)", err)
		}
		notes = append(notes, fmt.Sprintf("reserves ~%.1f GiB on %s", gib(need), target.Name))
		if note := calibration.Note(correction); note != "" {
			notes = append(notes, "calibration "+note)
		}
	default:
		notes = append(notes, "your config uses "+mode+" routing; check its groups still make sense")
	}

	return ConfigPreview{Current: d.Text, Text: normalizeConfigText(text), BaseHash: d.Hash, Notes: notes, ID: id}, nil
}

// SaveMove writes a previously reviewed move. The model is loaded again on
// its new GPU when it was running before the config reload.
func (m *ModelsService) SaveMove(id string, gpuIndex int, p ConfigPreview) MoveResult {
	fail := func(msg string) MoveResult {
		logEvent(id, logstore.Warn, "Couldn't move %s to GPU %d: %s", id, gpuIndex, msg)
		return MoveResult{Error: msg}
	}
	prev := m.lanes.RunningIDs()
	res, err := m.cfg.save(p.Text, p.BaseHash, false)
	switch {
	case err != nil:
		return fail(err.Error())
	case res.Conflict:
		return fail("config.yaml changed on disk meanwhile; try again")
	case !res.Saved:
		msg := "llama-swap rejected the change"
		if len(res.Problems) > 0 {
			msg += ": " + res.Problems[0].Message
		}
		return fail(msg)
	}
	logEvent(id, logstore.Info, "Moved %s to GPU %d: %s", id, gpuIndex, strings.Join(p.Notes, "; "))
	m.rememberModelFromConfig(id, p.Text)
	m.lanes.restoreAfterReload(prev, "")
	return MoveResult{Moved: true, Notes: p.Notes}
}
