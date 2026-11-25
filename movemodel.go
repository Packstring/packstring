package main

import (
	"context"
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

// preferBuild picks a build for one GPU: CUDA on NVIDIA, ROCm on AMD when
// installed, otherwise Vulkan; builds are already listed best first.
func preferBuild(views []BackendView, g gpu.GPU) *BackendView {
	var usable []BackendView
	for _, b := range views {
		if b.Checked && b.Error == "" && slices.Contains(b.GPUs, g.Index) {
			usable = append(usable, b)
		}
	}
	want := map[string]string{"nvidia": "CUDA", "amd": "ROCm"}[g.Vendor]
	for _, fw := range []string{want, "Vulkan"} {
		for i := range usable {
			if fw != "" && usable[i].Framework == fw {
				return &usable[i]
			}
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

	// Can the model's own build use the target GPU?
	var notes []string
	curBackend := ""
	if len(c.Devices) > 0 {
		curBackend = strings.TrimRight(c.Devices[0], "0123456789")
	}
	dev, newBin := "", ""
	var newEnv []string
	if ds, err := m.lanes.devs.List(context.Background(), c.Binary, library.ExpandEnv(s.Env)); err == nil {
		dev = deviceOn(devices.Match(all, ds), target.Index, curBackend)
	}
	// Switch build when the current one can't use the target GPU, or when a
	// build of the target's preferred kind is installed (CUDA for NVIDIA,
	// ROCm or Vulkan for AMD) and the current one is another kind. So a
	// model dragged from the 7900 XTX (Vulkan) to the 4070 runs on CUDA.
	views := m.readyBackends()
	var pick *BackendView
	if requestedBuild != "" {
		want := filepath.Clean(requestedBuild)
		for i := range views {
			if strings.EqualFold(filepath.Clean(views[i].Path), want) {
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
		pick = preferBuild(views, target)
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
		pools := map[string]int{pool: target.TotalMiB - headroomMiB}
		if size, ok := configstore.CapacityPools(text)[pool]; ok {
			pools[pool] = size
		}
		backend := library.FrameworkOf(c.Binary)
		if newBin != "" {
			backend = library.FrameworkOf(newBin)
		}
		correction := m.lanes.correction(backend)
		need := calibration.ApplyMiB(est.PerGPUMiB[0], correction)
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
	m.lanes.RestoreAfterReload(prev, "")
	return MoveResult{Moved: true, Notes: p.Notes}
}
