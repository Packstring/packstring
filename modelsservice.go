package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"

	"github.com/packstring/packstring/internal/bench"
	"github.com/packstring/packstring/internal/builds"
	"github.com/packstring/packstring/internal/calibration"
	"github.com/packstring/packstring/internal/capacity"
	"github.com/packstring/packstring/internal/configstore"
	"github.com/packstring/packstring/internal/devices"
	"github.com/packstring/packstring/internal/estimator"
	fitcheck "github.com/packstring/packstring/internal/fit"
	flagcatalogue "github.com/packstring/packstring/internal/flags"
	"github.com/packstring/packstring/internal/gpu"
	"github.com/packstring/packstring/internal/lanes"
	"github.com/packstring/packstring/internal/library"
	"github.com/packstring/packstring/internal/logstore"
	"github.com/packstring/packstring/internal/placement"
	"github.com/packstring/packstring/internal/supervisor"
	"github.com/packstring/packstring/internal/toolcall"
	"github.com/packstring/packstring/internal/tune"
)

// headroomMiB is kept free on every GPU when sizing its capacity pool, for
// the desktop, the driver and estimate error.
const headroomMiB = capacity.HeadroomMiB

// defaultCtx is the context the library's fit badges assume (like LM
// Studio's list, which judges fit at a default context).
const defaultCtx = 8192

// Fit statuses, best first.
const (
	FitLoaded   = "loaded"      // already running there in llama-swap
	FitNow      = fitcheck.Fits // fits inside the configured reserve
	FitTight    = fitcheck.Tight
	FitWhenFree = "fits-when-free" // fits once other models on the card unload
	FitOthers   = "other-apps"     // fits the card, but not beside other apps' VRAM
	FitSplit    = "split"          // too big for any one GPU, fits across them
	FitTooBig   = fitcheck.WontFit // doesn't fit even split
)

// ModelsService is the model library: find models and builds on disk, judge
// what fits where, and add a placement to config.yaml.
type ModelsService struct {
	st      *settingsStore
	sup     *SupervisorService
	cfg     *ConfigService
	lanes   *LanesService
	presets *PresetsService

	mu             sync.Mutex
	info           map[string]infoEntry // path -> cached GGUF info + default estimate
	builds         map[string]*BackendView
	deviceSource   string // "gui" or "service"; mapped build results are source-specific
	benchStore     *bench.Store
	checked        bool   // background --list-devices run started
	gpuFingerprint string // includes the current adapter indexes
	latest         *builds.Release
	latestAt       time.Time
	downloads      map[string]*Download
	tuneMu         sync.Mutex
	tuneRun        *quickTuneRun
	deepRun        *deepTuneRun
	tuneHistory    *tune.History
	history        *HistoryService
}

func (m *ModelsService) setHistoryService(history *HistoryService) { m.history = history }

type infoEntry struct {
	mod  time.Time
	info estimator.Result
	need int // single GPU MiB at defaultCtx, 0 if unknown
	err  error
}

func NewModelsService(st *settingsStore, sup *SupervisorService, cfg *ConfigService, l *LanesService, ps *PresetsService) *ModelsService {
	if l != nil && l.settings == nil {
		l.settings = st
	}
	return &ModelsService{st: st, sup: sup, cfg: cfg, lanes: l, presets: ps, info: map[string]infoEntry{},
		builds: map[string]*BackendView{}, downloads: map[string]*Download{}}
}

func (m *ModelsService) setBenchStore(store *bench.Store) { m.benchStore = store }

func (m *ModelsService) benchmarkRecords(modelPath string) []bench.Record {
	if m.benchStore == nil {
		return nil
	}
	all := m.benchStore.Records()
	out := make([]bench.Record, 0, len(all))
	for _, r := range all {
		if buildSelectSamePath(r.ModelPath, modelPath) {
			out = append(out, r)
		}
	}
	return out
}

func (m *ModelsService) useBenchmarkSelection() bool {
	return m.st == nil || m.st.get().UseBenchmarkSelection
}

// ---- Library ---------------------------------------------------------------

// ModelDir is one folder the library scans.
type ModelDir struct {
	Path   string `json:"path"`
	Source string `json:"source"` // "LM Studio" | "yours"
	Exists bool   `json:"exists"`
}

// GPUFit is how a model fits on one GPU at the default context.
type GPUFit struct {
	GPU          int    `json:"gpu"`
	NeedMiB      int    `json:"needMiB"`
	AvailableMiB int    `json:"availableMiB"`
	HeadroomMiB  int    `json:"headroomMiB"`
	MarginMiB    int    `json:"marginMiB"`
	Source       string `json:"source"`
	Status       string `json:"status"`
}

// LibraryModel is one compatible model.
type LibraryModel struct {
	library.Entry
	Arch             string   `json:"arch"`
	Params           string   `json:"params"`
	Quant            string   `json:"quant"`
	MaxCtx           int      `json:"maxCtx"`
	NeedMiB          int      `json:"needMiB"` // one GPU, defaultCtx, f16 KV, flash attention
	Fits             []GPUFit `json:"fits"`
	RecommendedSplit []int    `json:"recommendedSplit,omitempty"`
	SplitFits        []GPUFit `json:"splitFits,omitempty"`
	Overall          string   `json:"overall"`
	InConfig         []string `json:"inConfig"` // llama-swap model IDs already using this file
	Layers           int      `json:"layers"`
	Experts          int      `json:"experts"` // MoE expert count; 0 for dense models
}

// Hidden is a .gguf the library won't offer, and why.
type Hidden struct {
	Path   string `json:"path"`
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

// LibraryView is the Models screen's list.
type LibraryView struct {
	Dirs       []ModelDir     `json:"dirs"`
	Models     []LibraryModel `json:"models"`
	Hidden     []Hidden       `json:"hidden"`
	GPUs       []gpu.GPU      `json:"gpus"` // discrete GPUs, lane order
	DefaultCtx int            `json:"defaultCtx"`
}

// Recommendations returns ranked placements for a model. It only reads live
// state; unloading happens only if the user later confirms Add and load.
func (m *ModelsService) Recommendations(modelPath string) []placement.Recommendation {
	ie := m.cachedInfo(modelPath)
	if ie.err != nil || ie.need <= 0 {
		return nil
	}
	all := m.discrete()
	free := m.freeMiB()
	states := make([]placement.GPUState, 0, len(all))
	for _, g := range all {
		states = append(states, placement.GPUState{Index: g.Index, Name: g.Name, TotalMiB: g.TotalMiB, FreeMiB: free[g.Index]})
	}
	expertLayers, expertMiB := 0, 0
	if ie.info.ExpertCount > 0 {
		expertLayers, expertMiB, _ = estimator.ExpertLayers(modelPath)
	}
	records := m.benchmarkRecords(modelPath)
	calibrated := m.calibratedGPUs(modelPath)
	needCache := map[string][]int{}
	need := func(ctx int, gpus, split []int) []int {
		key := fmt.Sprintf("%d/%v/%v", ctx, gpus, split)
		if cached, ok := needCache[key]; ok {
			return cached
		}
		req := estimator.Request{Model: modelPath, Ctx: ctx, FlashAttn: true}
		if len(split) > 1 {
			req.Split = split
		}
		est, err := estimator.Estimate(req)
		if err != nil || len(est.PerGPUMiB) != len(gpus) {
			needCache[key] = nil
			return nil
		}
		backend := recommendationBackend(all, gpus)
		correction := m.lanes.correction(backend)
		out := make([]int, len(est.PerGPUMiB))
		for i, n := range est.PerGPUMiB {
			out[i] = calibration.ApplyMiB(n, correction)
		}
		needCache[key] = out
		return out
	}
	out := placement.Recommend(placement.Input{GPUs: states, Loaded: m.loadedForPlacement(modelPath, all), Benchmarks: records,
		CalibratedGPUs: calibrated, BaseContext: min(defaultCtx, max(ie.info.MaxCtx, 512)), MaxContext: ie.info.MaxCtx,
		Need: need, ExpertLayers: expertLayers, ExpertMiB: expertMiB})
	views := m.Backends()
	for i := range out {
		var selected []gpu.GPU
		for _, index := range out[i].GPUs {
			for _, g := range all {
				if g.Index == index {
					selected = append(selected, g)
				}
			}
		}
		if b := preferBuildFor(views, selected); b != nil {
			out[i].BuildPath, out[i].BuildLabel = b.Path, b.Label
		}
	}
	return out
}

func (m *ModelsService) calibratedGPUs(modelPath string) map[int]bool {
	out := map[int]bool{}
	if m.lanes == nil || m.lanes.cal == nil {
		return out
	}
	views := m.Backends()
	all := m.lanes.gpuInfo()
	for _, r := range m.lanes.cal.Records() {
		if libraryPathKey(r.Model) != libraryPathKey(modelPath) {
			continue
		}
		for _, b := range views {
			if !strings.EqualFold(filepath.Clean(b.Path), filepath.Clean(r.Build)) {
				continue
			}
			for i, name := range r.Devices {
				for _, d := range b.Devices {
					if d.Name != name || d.GPU < 0 {
						continue
					}
					if len(r.DeviceIdentities) > i {
						if g, ok := gpuByIndex(all, d.GPU); ok && gpu.SameIdentity(gpu.IdentityOf(g), r.DeviceIdentities[i]) {
							out[d.GPU] = true
						}
					} else {
						// Legacy benchmark/calibration files remain readable by name.
						out[d.GPU] = true
					}
				}
			}
		}
	}
	return out
}

func (m *ModelsService) loadedForPlacement(modelPath string, all []gpu.GPU) []placement.LoadedModel {
	d, err := m.loadConfig()
	if err != nil {
		return nil
	}
	models, err := configstore.Models(d.Text)
	if err != nil {
		return nil
	}
	byID := map[string]configstore.ModelSummary{}
	for _, model := range models {
		byID[model.ID] = model
	}
	add := func(model lanes.Model) []placement.LoadedModel {
		if (model.State != "ready" && model.State != "starting") || model.Cmd.Model == "" ||
			libraryPathKey(model.Cmd.Model) == libraryPathKey(modelPath) {
			return nil
		}
		summary := byID[model.ID]
		var out []placement.LoadedModel
		for _, index := range model.GPUs {
			g, ok := gpuByIndex(all, index)
			if !ok {
				continue
			}
			size := summary.Capacities[lanes.PoolName(all, g)]
			if size <= 0 && model.MeasuredMiB > 0 {
				size = model.MeasuredMiB / max(len(model.GPUs), 1)
			}
			if size <= 0 && model.EstimatedMiB > 0 {
				size = model.EstimatedMiB / max(len(model.GPUs), 1)
			}
			if size > 0 {
				out = append(out, placement.LoadedModel{ID: model.ID, GPU: index, SizeMiB: size})
			}
		}
		return out
	}
	view := m.lanes.Get()
	var out []placement.LoadedModel
	for _, lane := range view.Lanes {
		for _, model := range lane.Models {
			out = append(out, add(model)...)
		}
	}
	for _, model := range view.Split {
		out = append(out, add(model)...)
	}
	return out
}

func recommendationBackend(all []gpu.GPU, indexes []int) string {
	if len(indexes) == 0 {
		return "Vulkan"
	}
	vendor := ""
	for _, index := range indexes {
		g, ok := gpuByIndex(all, index)
		if !ok {
			return "Vulkan"
		}
		if vendor == "" {
			vendor = g.Vendor
		} else if vendor != g.Vendor {
			return "Vulkan"
		}
	}
	return preferredFramework(gpu.GPU{Vendor: vendor})
}

func sum(values []int) int {
	total := 0
	for _, value := range values {
		total += value
	}
	return total
}

func (m *ModelsService) dirs() []ModelDir {
	set := m.st.get()
	var out []ModelDir
	seen := map[string]bool{}
	add := func(p, src string) {
		k := strings.ToLower(filepath.Clean(p))
		if p == "" || seen[k] {
			return
		}
		seen[k] = true
		out = append(out, ModelDir{Path: p, Source: src, Exists: isDir(p)})
	}
	for _, d := range set.ModelDirs {
		add(d, "yours")
	}
	if !set.SkipLMStudio {
		if d := library.LMStudioModelsDir(); d != "" && isDir(d) {
			add(d, "LM Studio")
		}
	}
	return out
}

func isDir(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

func (m *ModelsService) discrete() []gpu.GPU {
	var out []gpu.GPU
	for _, g := range m.lanes.gpuInfo() {
		if m.lanes.placementAllowed(g) {
			out = append(out, g)
		}
	}
	return out
}

func (m *ModelsService) cachedInfo(path string) infoEntry {
	st, err := os.Stat(path)
	if err != nil {
		return infoEntry{err: err}
	}
	m.mu.Lock()
	e, ok := m.info[path]
	m.mu.Unlock()
	if ok && e.mod.Equal(st.ModTime()) {
		return e
	}
	e = infoEntry{mod: st.ModTime()}
	e.info, e.err = estimator.Info(path)
	if e.err == nil && e.info.Type == "model" {
		if est, err := estimator.Estimate(estimator.Request{Model: path, Ctx: min(defaultCtx, max(e.info.MaxCtx, 512)), FlashAttn: true}); err == nil && len(est.PerGPUMiB) > 0 {
			e.need = est.PerGPUMiB[0]
		}
	}
	m.mu.Lock()
	m.info[path] = e
	m.mu.Unlock()
	return e
}

// fitOn judges need MiB against one GPU. other is VRAM held by apps
// llama-swap can't unload (LM Studio, games...).
func fitOn(need int, g gpu.GPU, free, other map[int]int) string {
	switch {
	case need <= 0:
		return ""
	case need <= free[g.Index]-256:
		return FitNow
	case need <= capacity.ForModels(g.TotalMiB, other[g.Index]):
		return FitWhenFree
	case need <= g.TotalMiB-headroomMiB:
		return FitOthers
	}
	return FitTooBig
}

func (m *ModelsService) freeMiB() map[int]int {
	out := map[int]int{}
	if s, err := m.lanes.gpus.Sample(); err == nil {
		for _, x := range s {
			out[x.Index] = x.FreeMiB
		}
	}
	return out
}

// fitFor is the one bridge from live app state to the pure fitter. FreeMiB is
// made independent of Packstring's own loaded models: llama-swap may unload
// those, but it cannot unload other applications represented by otherMiB.
func (m *ModelsService) fitFor(gpus []gpu.GPU, estimate []int, split []int, ctx int, vision, alreadyCalibrated bool, backend string) fitcheck.Result {
	if m == nil || m.lanes == nil {
		return fitcheck.Result{Overall: fitcheck.WontFit, Error: "GPU state is unavailable"}
	}
	all := m.lanes.gpuInfo()
	other := map[int]int{}
	if m.lanes.sup != nil {
		other = m.lanes.otherMiB(all)
	}
	known := map[int]bool{}
	if m.lanes.gpus != nil {
		if samples, err := m.lanes.gpus.Sample(); err == nil {
			for _, sample := range samples {
				known[sample.Index] = sample.MemoryAvailable
			}
		}
	}
	targets := make([]fitcheck.Target, 0, len(gpus))
	for _, g := range gpus {
		p := m.lanes.gpuPreference(g)
		targets = append(targets, fitcheck.Target{GPU: g.Index, Identity: gpu.IdentityOf(g), Name: g.Name,
			FreeMiB: max(g.TotalMiB-other[g.Index], 0), HeadroomMiB: p.HeadroomMiB,
			Integrated: g.Integrated, AllowIntegrated: p.AllowIntegrated, Known: known[g.Index]})
	}
	correction := calibration.Correction{}
	if !alreadyCalibrated {
		correction = m.lanes.correction(backend)
	}
	return fitcheck.Check(fitcheck.Input{EstimateMiB: estimate, Split: split, Context: ctx, Vision: vision, Correction: correction, Targets: targets})
}

// fitModel checks a configured model immediately before a load. It is kept
// separate from the Wails method so profile switches and lane loads use the
// same pure result without duplicating estimator or identity mapping code.
func (m *ModelsService) fitModel(id string) (fitcheck.Result, error) {
	d, err := m.loadConfig()
	if err != nil {
		return fitcheck.Result{}, err
	}
	models, err := configstore.Models(d.Text)
	if err != nil {
		return fitcheck.Result{}, err
	}
	var summary configstore.ModelSummary
	found := false
	for _, candidate := range models {
		if candidate.ID == id {
			summary, found = candidate, true
			break
		}
	}
	if !found {
		return fitcheck.Result{}, fmt.Errorf("%s isn't in config.yaml", id)
	}
	c := lanes.Parse(lanes.Expand(summary.Cmd, summary.ID, summary.Macros, configstore.GlobalMacros(d.Text)))
	if !c.LlamaServer || c.Model == "" {
		return fitcheck.Result{}, fmt.Errorf("%s has no sizeable llama-server model", id)
	}
	view := m.lanes.Get()
	var placed []int
	var find func([]lanes.Model)
	find = func(ms []lanes.Model) {
		for _, model := range ms {
			if model.ID == id {
				placed = append([]int(nil), model.GPUs...)
				return
			}
		}
	}
	for _, lane := range view.Lanes {
		find(lane.Models)
	}
	if len(placed) == 0 {
		find(view.Split)
		find(view.Unpinned)
	}
	if len(placed) == 0 {
		return fitcheck.Result{}, fmt.Errorf("%s's physical GPU placement is unavailable", id)
	}
	split, ok := profileSplit(c.TensorSplit)
	if !ok {
		return fitcheck.Result{}, fmt.Errorf("%s has an invalid tensor split", id)
	}
	ctx := c.Ctx
	if ctx <= 0 {
		ctx = defaultCtx
	}
	est, err := estimator.Estimate(estimator.Request{Model: c.Model, MMProj: c.MMProj, Ctx: ctx, KVTypeK: profileKV(c.KV), KVTypeV: profileKV(c.KVV), FlashAttn: c.FlashAttn != "off", Split: split})
	if err != nil {
		return fitcheck.Result{}, fmt.Errorf("estimate: %w", err)
	}
	all := m.lanes.gpuInfo()
	byIndex := map[int]gpu.GPU{}
	for _, g := range all {
		byIndex[g.Index] = g
	}
	selected := make([]gpu.GPU, 0, len(placed))
	for _, index := range placed {
		g, ok := byIndex[index]
		if !ok {
			return fitcheck.Result{}, fmt.Errorf("GPU %d is no longer present", index)
		}
		selected = append(selected, g)
	}
	return m.fitFor(selected, est.PerGPUMiB, split, ctx, c.MMProj != "", false, library.FrameworkOf(c.Binary)), nil
}

func fitFailureMessage(r fitcheck.Result) string {
	for _, g := range r.GPUs {
		if g.Verdict == fitcheck.WontFit {
			if g.Reason != "" {
				return fmt.Sprintf("%s won't fit: %s. Try a smaller context, a split, or another GPU", g.Name, g.Reason)
			}
			return fmt.Sprintf("%s won't fit by %.1f GiB (needed %.1f GiB, available %.1f GiB after %.1f GiB headroom). Try a smaller context, a split, or another GPU", g.Name, gib(max(-g.MarginMiB, 0)), gib(g.NeededMiB), gib(g.AvailableMiB), gib(g.HeadroomMiB))
		}
		if g.Verdict == fitcheck.Tight {
			return fmt.Sprintf("%s is tight: %.1f GiB needed, %.1f GiB margin after %.1f GiB headroom", g.Name, gib(g.NeededMiB), gib(g.MarginMiB), gib(g.HeadroomMiB))
		}
	}
	return r.Error
}

// othersInTheWay explains a load that only other apps' VRAM prevents. It's a
// warning, not an error: the user may close those apps first.
func othersInTheWay(g gpu.GPU, need, other, pool int) string {
	return fmt.Sprintf("%s: other apps are using %.1f GiB, so only %.1f GiB is really free for models, but this needs %.1f GiB (the pool allows %.1f GiB). Close them first, or it may fail or spill into system RAM",
		g.Name, gib(other), gib(capacity.ForModels(g.TotalMiB, other)), gib(need), gib(pool))
}

// Library scans the model folders. Files that aren't loadable models
// (projectors, adapters, unreadable files) go to Hidden with a reason.
func (m *ModelsService) Library() LibraryView {
	v := LibraryView{Dirs: m.dirs(), GPUs: m.discrete(), DefaultCtx: defaultCtx}
	var roots []string
	for _, d := range v.Dirs {
		if d.Exists {
			roots = append(roots, d.Path)
		}
	}
	used := m.modelsInConfig()
	loaded := m.loadedOn()
	for _, e := range library.Scan(roots) {
		ie := m.cachedInfo(e.Path)
		switch {
		case ie.err != nil:
			v.Hidden = append(v.Hidden, Hidden{e.Path, e.Name, "can't read it as GGUF: " + ie.err.Error()})
			continue
		case ie.info.Type != "model":
			v.Hidden = append(v.Hidden, Hidden{e.Path, e.Name, "a " + ie.info.Type + " file, not a model"})
			continue
		case ie.need == 0:
			v.Hidden = append(v.Hidden, Hidden{e.Path, e.Name, "llama.cpp architecture " + ie.info.Arch + " couldn't be sized"})
			continue
		}
		lm := LibraryModel{
			Entry: e, Arch: ie.info.Arch, Params: ie.info.Parameters, Quant: ie.info.Quant,
			MaxCtx: ie.info.MaxCtx, NeedMiB: ie.need, InConfig: used[strings.ToLower(e.Path)],
			Layers: ie.info.Layers, Experts: ie.info.ExpertCount,
		}
		best := FitTooBig
		rank := map[string]int{FitNow: 0, FitTight: 1, FitWhenFree: 2, FitOthers: 3, FitSplit: 4, FitTooBig: 5}
		for _, g := range v.GPUs {
			result := m.fitFor([]gpu.GPU{g}, []int{lm.NeedMiB}, nil, defaultCtx, e.MMProj != "", false, recommendationBackend(v.GPUs, []int{g.Index}))
			row := GPUFit{GPU: g.Index, NeedMiB: lm.NeedMiB, Status: FitTooBig}
			if len(result.GPUs) > 0 {
				f := result.GPUs[0]
				row.NeedMiB, row.AvailableMiB, row.HeadroomMiB, row.MarginMiB, row.Source, row.Status = f.NeededMiB, f.AvailableMiB, f.HeadroomMiB, f.MarginMiB, f.Source, f.Verdict
			}
			lm.Fits = append(lm.Fits, row)
			if rank[row.Status] < rank[best] {
				best = row.Status
			}
		}
		if best == FitTooBig && len(v.GPUs) > 1 {
			first, second := v.GPUs[0], v.GPUs[1]
			share := int(float64(first.TotalMiB) / float64(max(first.TotalMiB+second.TotalMiB, 1)) * 100)
			share = min(max((share/5)*5, 5), 95)
			split := []int{share, 100 - share}
			if splitEst, err := estimator.Estimate(estimator.Request{Model: e.Path, MMProj: e.MMProj, Ctx: min(defaultCtx, max(ie.info.MaxCtx, 512)), FlashAttn: true, Split: split}); err == nil && len(splitEst.PerGPUMiB) == 2 {
				splitResult := m.fitFor([]gpu.GPU{first, second}, splitEst.PerGPUMiB, split, defaultCtx, e.MMProj != "", false, recommendationBackend(v.GPUs, []int{first.Index, second.Index}))
				lm.RecommendedSplit = split
				for _, f := range splitResult.GPUs {
					lm.SplitFits = append(lm.SplitFits, GPUFit{GPU: f.GPU, NeedMiB: f.NeededMiB, AvailableMiB: f.AvailableMiB, HeadroomMiB: f.HeadroomMiB, MarginMiB: f.MarginMiB, Source: f.Source, Status: f.Verdict})
				}
				if splitResult.Overall != fitcheck.WontFit {
					best = FitSplit
				}
			}
		}
		// A running model's own VRAM would otherwise count against it
		// ("fits when free"); say where it's loaded instead.
		if on, ok := loaded[libraryPathKey(e.Path)]; ok {
			for i := range lm.Fits {
				if slices.Contains(on, lm.Fits[i].GPU) {
					lm.Fits[i].Status = FitLoaded
				}
			}
			best = FitLoaded
		}
		lm.Overall = best
		v.Models = append(v.Models, lm)
	}
	return v
}

func libraryPathKey(p string) string { return strings.ToLower(filepath.Clean(p)) }

// loadedOn maps each running (or loading) model file to the GPUs it's on:
// one lane's GPU, a split model's GPUs, or none when its GPU is unknown
// (it's still in the map, so it still shows as loaded).
func (m *ModelsService) loadedOn() map[string][]int {
	out := map[string][]int{}
	if m.lanes == nil {
		return out
	}
	add := func(lm lanes.Model, gpus ...int) {
		if lm.Cmd.Model == "" || (lm.State != "ready" && lm.State != "starting") {
			return
		}
		k := libraryPathKey(lm.Cmd.Model)
		if _, ok := out[k]; !ok {
			out[k] = []int{}
		}
		for _, g := range gpus {
			if !slices.Contains(out[k], g) {
				out[k] = append(out[k], g)
			}
		}
	}
	view := m.lanes.Get()
	for _, lane := range view.Lanes {
		for _, lm := range lane.Models {
			add(lm, lane.GPU.Index)
		}
	}
	for _, lm := range view.Split {
		add(lm, lm.GPUs...)
	}
	for _, lm := range view.Unpinned {
		add(lm)
	}
	return out
}

func preferredFramework(g gpu.GPU) string {
	switch g.Vendor {
	case "nvidia":
		return "CUDA"
	case "amd":
		return "ROCm"
	default:
		return "Vulkan"
	}
}

func (m *ModelsService) correctedNeed(need int, g gpu.GPU) int {
	c := m.lanes.correction(preferredFramework(g))
	if c.Count < 3 && preferredFramework(g) != "Vulkan" {
		// Vulkan is the usual fallback when a vendor-specific build is absent.
		c = m.lanes.correction("Vulkan")
	}
	return calibration.ApplyMiB(need, c)
}

// modelsInConfig maps a lower-cased .gguf path to the llama-swap IDs using it.
func (m *ModelsService) modelsInConfig() map[string][]string {
	out := map[string][]string{}
	d, err := m.loadConfig()
	if err != nil {
		return out
	}
	ms, _ := configstore.Models(d.Text)
	global := configstore.GlobalMacros(d.Text)
	for _, s := range ms {
		c := lanes.Parse(lanes.Expand(s.Cmd, s.ID, s.Macros, global))
		if c.Model != "" {
			k := strings.ToLower(filepath.Clean(c.Model))
			out[k] = append(out[k], s.ID)
		}
	}
	return out
}

func (m *ModelsService) loadConfig() (configstore.Doc, error) {
	p := m.sup.Info().Config
	if p == "" {
		return configstore.Doc{}, errors.New("no config file: check Settings")
	}
	return configstore.New(p).Load()
}

// AddFolder asks for a folder with the native picker and adds it.
func (m *ModelsService) AddFolder() (string, error) {
	p, err := application.Get().Dialog.OpenFile().
		SetTitle("Add a model folder").CanChooseDirectories(true).CanChooseFiles(false).
		PromptForSingleSelection()
	if err != nil || p == "" {
		return "", err
	}
	_, err = m.st.update(func(set *Settings) {
		if !slices.ContainsFunc(set.ModelDirs, func(d string) bool { return strings.EqualFold(filepath.Clean(d), filepath.Clean(p)) }) {
			set.ModelDirs = append(set.ModelDirs, p)
		}
	})
	return p, err
}

// RemoveFolder stops scanning a folder (LM Studio's: turns it off).
func (m *ModelsService) RemoveFolder(p string) error {
	_, err := m.st.update(func(set *Settings) {
		if strings.EqualFold(filepath.Clean(p), filepath.Clean(library.LMStudioModelsDir())) {
			set.SkipLMStudio = true
		}
		set.ModelDirs = slices.DeleteFunc(set.ModelDirs, func(d string) bool {
			return strings.EqualFold(filepath.Clean(d), filepath.Clean(p))
		})
	})
	return err
}

// BuildPinned reports whether update suggestions should leave this model on
// its current llama-server build.
func (m *ModelsService) BuildPinned(modelID string) bool {
	set := m.st.get()
	return slices.Contains(set.PinnedModels, modelID) || set.ModelBuildPins[modelID].BuildPath != ""
}

// SetBuildPin records the model-specific build update preference.
func (m *ModelsService) SetBuildPin(modelID string, pinned bool) error {
	modelID = strings.TrimSpace(modelID)
	if modelID == "" {
		return errors.New("model ID is required")
	}
	_, err := m.st.update(func(set *Settings) {
		set.PinnedModels = slices.DeleteFunc(set.PinnedModels, func(id string) bool { return id == modelID })
		if pinned {
			set.PinnedModels = append(set.PinnedModels, modelID)
			if set.ModelBuildPins == nil {
				set.ModelBuildPins = map[string]ModelBuildPin{}
			}
			if _, ok := set.ModelBuildPins[modelID]; !ok {
				if _, _, c, loadErr := m.tunedModel(modelID); loadErr == nil {
					set.ModelBuildPins[modelID] = modelBuildPinFor(c.Binary, "")
				}
			}
		} else if set.ModelBuildPins != nil {
			delete(set.ModelBuildPins, modelID)
		}
	})
	return err
}

// ModelBuildPin reports the exact build pin, if any. A legacy boolean pin is
// represented by an empty exact path until the model is edited again.
func (m *ModelsService) ModelBuildPin(modelID string) ModelBuildPin {
	set := m.st.get()
	return set.ModelBuildPins[strings.TrimSpace(modelID)]
}

// SetModelBuildPin stores an exact installed build. An empty path returns the
// model to following the lane build; config.yaml is unchanged.
func (m *ModelsService) SetModelBuildPin(modelID, buildPath string) error {
	modelID = strings.TrimSpace(modelID)
	buildPath = strings.TrimSpace(buildPath)
	if modelID == "" {
		return errors.New("model ID is required")
	}
	if buildPath != "" {
		b, ok := m.backend(buildPath)
		if !ok || b.Error != "" {
			return errors.New("that llama.cpp build is not installed")
		}
	}
	_, err := m.st.update(func(set *Settings) {
		if set.ModelBuildPins == nil {
			set.ModelBuildPins = map[string]ModelBuildPin{}
		}
		if buildPath == "" {
			delete(set.ModelBuildPins, modelID)
			return
		}
		set.ModelBuildPins[modelID] = modelBuildPinFor(buildPath, "")
	})
	return err
}

func modelBuildPinFor(path, lastGood string) ModelBuildPin {
	tag, flavor := buildIdentity(path, "")
	return ModelBuildPin{BuildPath: path, BuildNumber: tag, BuildFlavor: flavor, LastGoodPath: lastGood}
}

func (m *ModelsService) recordGoodBuild(modelID, buildPath string) {
	if m.st == nil || strings.TrimSpace(modelID) == "" || strings.TrimSpace(buildPath) == "" {
		return
	}
	_, _ = m.st.update(func(set *Settings) {
		pin, ok := set.ModelBuildPins[modelID]
		if !ok || !strings.EqualFold(filepath.Clean(pin.BuildPath), filepath.Clean(buildPath)) {
			return
		}
		pin.LastGoodPath = buildPath
		pin.LastGoodBuildNumber, pin.LastGoodBuildFlavor = buildIdentity(buildPath, "")
		set.ModelBuildPins[modelID] = pin
	})
}

// ---- Builds ----------------------------------------------------------------

// BackendView is a llama-server build and what it can see.
type BackendView struct {
	library.Backend
	SizeBytes    int64            `json:"sizeBytes"`
	BenchPath    string           `json:"benchPath"` // empty when llama-bench.exe is absent
	Checked      bool             `json:"checked"`   // --list-devices has run
	Devices      []devices.Mapped `json:"devices"`
	GPUs         []int            `json:"gpus"` // discrete GPUs it can use
	Error        string           `json:"error"`
	FlagsChecked bool             `json:"flagsChecked"` // --help has run
	FlagCount    int              `json:"flagCount"`    // flags its --help lists
	FlagsError   string           `json:"flagsError"`
	// Flags stays Go-side: the full catalogue (descriptions and all, a few
	// hundred flags) would otherwise go to the UI on every Backends() poll.
	Flags flagcatalogue.Catalogue `json:"-"`
}

// Backends lists llama-server builds. The first call starts checking each
// one with --list-devices in the background; call again to see results.
func (m *ModelsService) Backends() []BackendView {
	set := m.st.get()
	gpus := m.lanes.gpuInfo()
	fingerprint := gpuFingerprint(gpus)
	var inConfig []string
	if d, err := m.loadConfig(); err == nil {
		ms, _ := configstore.Models(d.Text)
		g := configstore.GlobalMacros(d.Text)
		for _, s := range ms {
			if c := lanes.Parse(lanes.Expand(s.Cmd, s.ID, s.Macros, g)); c.LlamaServer {
				inConfig = append(inConfig, c.Binary)
			}
		}
	}
	found := library.FindBackends(builds.Installed(buildsRoot()), set.Backends, inConfig, !set.SkipLMStudio)

	m.mu.Lock()
	gpuChanged := m.gpuFingerprint != "" && m.gpuFingerprint != fingerprint
	source := m.lanes.deviceSource()
	sourceChanged := m.deviceSource != "" && m.deviceSource != source
	if gpuChanged || sourceChanged {
		// A DXGI reorder invalidates every cached build-to-GPU index mapping.
		for _, bv := range m.builds {
			bv.Checked = false
			bv.Error = ""
			bv.Devices = nil
			bv.GPUs = nil
		}
	}
	m.deviceSource = source
	m.gpuFingerprint = fingerprint
	var todo []*BackendView
	out := make([]BackendView, 0, len(found))
	for _, b := range found {
		size, _ := folderSize(filepath.Dir(b.Path))
		bv, ok := m.builds[b.Path]
		if ok && bv.BenchPath == "" {
			bv.BenchPath = benchPath(b.Path)
		}
		// Check again when what the build needs changed, e.g. AMD's HIP SDK
		// was installed and its PATH is now added: the old "sees no GPUs"
		// result no longer applies.
		if ok && bv.Checked && strings.Join(bv.Env, "\x00") != strings.Join(b.Env, "\x00") {
			ok = false
		}
		if !ok || ((gpuChanged || sourceChanged) && !bv.Checked) {
			if !ok {
				bv = &BackendView{Backend: b, SizeBytes: size, BenchPath: benchPath(b.Path)}
				m.builds[b.Path] = bv
			}
			todo = append(todo, bv)
		}
		bv.SizeBytes = size
		out = append(out, *bv)
	}
	m.mu.Unlock()
	if len(todo) > 0 {
		go m.check(todo, source)
	}
	return out
}

func gpuFingerprint(gpus []gpu.GPU) string {
	copyOf := append([]gpu.GPU(nil), gpus...)
	sort.Slice(copyOf, func(i, j int) bool { return copyOf[i].Index < copyOf[j].Index })
	var b strings.Builder
	for _, g := range copyOf {
		fmt.Fprintf(&b, "%d/%s/%s/%s/%s;", g.Index, g.Name, g.LUID, g.UUID, g.PCI)
	}
	return b.String()
}

func (m *ModelsService) check(todo []*BackendView, source string) {
	gpus := m.lanes.gpuInfo()
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for _, bv := range todo {
		wg.Add(1)
		sem <- struct{}{}
		go func(bv *BackendView) {
			defer wg.Done()
			defer func() { <-sem }()
			env := library.ExpandEnv(bv.Env)
			ds, err := m.lanes.refreshDevices(context.Background(), bv.Path, env)
			cat, flagErr := m.lanes.flags.List(context.Background(), bv.Path, env)
			m.mu.Lock()
			defer m.mu.Unlock()
			if m.deviceSource != source {
				return
			}
			bv.FlagsChecked = true
			bv.Flags, bv.FlagCount = cat, len(cat)
			if flagErr != nil {
				bv.FlagsError = flagErr.Error()
			}
			bv.Checked = true
			if err != nil {
				bv.Error = err.Error()
				return
			}
			bv.Devices = devices.Match(gpus, ds)
			for _, d := range bv.Devices {
				if d.GPU >= 0 && !slices.Contains(bv.GPUs, d.GPU) {
					for _, g := range gpus {
						if g.Index == d.GPU && m.lanes.placementAllowed(g) {
							bv.GPUs = append(bv.GPUs, d.GPU)
						}
					}
				}
				if bv.Framework == "" || bv.Framework == "CPU" {
					bv.Framework = d.Backend
				}
			}
			if len(bv.Devices) == 0 && bv.Framework != "CPU" {
				// Usually a GPU backend DLL that couldn't load; say which
				// dependency is missing rather than just "no GPUs".
				var extra []string
				for _, e := range library.ExpandEnv(bv.Env) {
					if v, ok := strings.CutPrefix(e, "PATH="); ok {
						extra = append(extra, filepath.SplitList(v)...)
					}
				}
				if why := library.Explain(library.MissingDLLs(bv.Path, extra)); why != "" {
					bv.Error = "sees no GPUs: " + why
				} else if strings.EqualFold(bv.Framework, "SYCL") {
					bv.Error = "sees no GPUs: SYCL needs Intel's oneAPI Base Toolkit, an Intel GPU and a recent Intel graphics driver; a Vulkan build works without the oneAPI runtime"
				} else {
					bv.Error = "sees no GPUs"
				}
			}
		}(bv)
	}
	wg.Wait()
}

func (m *ModelsService) backend(path string) (BackendView, bool) {
	// An explicit backend in the placement form can be read before the Models
	// tab polls again. Refresh the source marker so service and GUI mappings
	// cannot cross that boundary.
	source := m.lanes.deviceSource()
	m.mu.Lock()
	stale := m.deviceSource != source
	m.mu.Unlock()
	if stale {
		m.Backends()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	bv, ok := m.builds[path]
	if !ok {
		return BackendView{}, false
	}
	return *bv, true
}

// AddBackend asks for a llama-server.exe with the native picker and adds it.
func (m *ModelsService) AddBackend() (string, error) {
	p, err := application.Get().Dialog.OpenFile().
		SetTitle("Add a llama-server build").CanChooseFiles(true).
		AddFilter("llama-server", "llama-server*.exe").PromptForSingleSelection()
	if err != nil || p == "" {
		return "", err
	}
	_, err = m.st.update(func(set *Settings) {
		if !slices.ContainsFunc(set.Backends, func(b string) bool { return strings.EqualFold(b, p) }) {
			set.Backends = append(set.Backends, p)
		}
	})
	return p, err
}

// PickChatTemplateFile uses the native picker so Windows paths are kept as
// paths, not browser file objects. The command rewrite quotes spaces later.
func (m *ModelsService) PickChatTemplateFile() (string, error) {
	p, err := application.Get().Dialog.OpenFile().
		SetTitle("Choose a chat template file").CanChooseFiles(true).
		AddFilter("Jinja template", "*.jinja;*.jinja2").PromptForSingleSelection()
	if err != nil || p == "" {
		return "", err
	}
	return p, nil
}

type ToolCallTestResult struct {
	Passed            bool   `json:"passed"`
	NeedsConfirmation bool   `json:"needsConfirmation"`
	Message           string `json:"message"`
	Reply             string `json:"reply"`
	Function          string `json:"function"`
	Arguments         string `json:"arguments"`
}

// TestToolCalling loads the model if needed, then sends a small deterministic
// tool request through llama-swap's OpenAI-compatible endpoint.
func (m *ModelsService) TestToolCalling(id string, unloadConfirmed bool) (ToolCallTestResult, error) {
	if m.lanes == nil || m.sup == nil {
		return ToolCallTestResult{}, errors.New("model loading is unavailable")
	}
	if m.sup.gamingActive() {
		return ToolCallTestResult{Message: "Packstring is in Gaming mode"}, nil
	}
	running := m.lanes.RunningIDs()
	if !slices.Contains(running, id) {
		conflicts := m.toolLoadConflicts(id, running)
		if len(conflicts) > 0 && !unloadConfirmed {
			return ToolCallTestResult{NeedsConfirmation: true, Message: fmt.Sprintf("Loading %s may unload %s. Continue?", id, strings.Join(conflicts, ", "))}, nil
		}
		if err := m.lanes.Load(id); err != nil {
			return ToolCallTestResult{}, err
		}
	}
	if err := m.waitForModel(id); err != nil {
		return ToolCallTestResult{}, err
	}
	info := m.sup.Info()
	if info.State != supervisor.Running || info.URL == "" {
		return ToolCallTestResult{}, errors.New("llama-swap isn't running")
	}
	payload := map[string]any{
		"model":    id,
		"messages": []map[string]string{{"role": "user", "content": "What is the weather in Paris? Use the get_weather tool."}},
		"tools": []map[string]any{{"type": "function", "function": map[string]any{
			"name": "get_weather", "description": "Get the weather for a city", "parameters": map[string]any{
				"type": "object", "properties": map[string]any{"city": map[string]string{"type": "string"}}, "required": []string{"city"},
			},
		}}},
		"tool_choice": "auto", "temperature": 0, "max_tokens": 512, "stream": false,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return ToolCallTestResult{}, err
	}
	// Reasoning models may think before calling the tool; allow for that.
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(info.URL, "/")+"/v1/chat/completions", bytes.NewReader(body))
	if err != nil {
		return ToolCallTestResult{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return ToolCallTestResult{}, fmt.Errorf("tool-call request failed: %w", err)
	}
	defer res.Body.Close()
	response, readErr := io.ReadAll(io.LimitReader(res.Body, 2<<20))
	if readErr != nil {
		return ToolCallTestResult{}, readErr
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return ToolCallTestResult{Reply: truncateToolReply(response), Message: fmt.Sprintf("llama-swap returned %s; likely fix: check the chat template and --jinja.", res.Status)}, nil
	}
	checked := toolcall.CheckReply(response, "get_weather")
	return ToolCallTestResult{Passed: checked.Passed, Message: checked.Message, Reply: checked.Reply, Function: checked.Function, Arguments: checked.Arguments}, nil
}

func (m *ModelsService) toolLoadConflicts(id string, running []string) []string {
	view := m.lanes.Get()
	var target []int
	var others []lanes.Model
	for _, lane := range view.Lanes {
		for _, model := range lane.Models {
			if model.ID == id {
				target = append(target, lane.GPU.Index)
			} else if slices.Contains(running, model.ID) {
				others = append(others, model)
			}
		}
	}
	for _, model := range append(append([]lanes.Model{}, view.Split...), view.Unpinned...) {
		if model.ID == id {
			target = append(target, model.GPUs...)
		} else if slices.Contains(running, model.ID) {
			others = append(others, model)
		}
	}
	var conflicts []string
	seen := map[string]bool{}
	for _, model := range others {
		if len(target) == 0 || slices.ContainsFunc(model.GPUs, func(g int) bool { return slices.Contains(target, g) }) {
			name := model.Name
			if name == "" {
				name = model.ID
			}
			if !seen[name] {
				seen[name] = true
				conflicts = append(conflicts, name)
			}
		}
	}
	return conflicts
}

func (m *ModelsService) waitForModel(id string) error {
	deadline := time.NewTimer(30 * time.Minute)
	defer deadline.Stop()
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	for {
		m.lanes.mu.Lock()
		errText := m.lanes.loadErr[id]
		m.lanes.mu.Unlock()
		if errText != "" {
			return errors.New(errText)
		}
		info := m.sup.Info()
		if info.State == supervisor.Running {
			if running, err := m.lanes.running(info.URL); err == nil && running[id] == "ready" {
				return nil
			}
		}
		select {
		case <-deadline.C:
			return errors.New("timed out waiting for the model to load")
		case <-tick.C:
		}
	}
}

func truncateToolReply(b []byte) string {
	const max = 1200
	s := strings.TrimSpace(string(b))
	if len(s) > max {
		return strings.ToValidUTF8(s[:max], "") + "…"
	}
	return s
}

// ---- Placing a model -------------------------------------------------------

// PlaceRequest is the load form.
type PlaceRequest struct {
	Model           string `json:"model"`
	MMProj          string `json:"mmproj"` // "" = no vision
	GPUs            []int  `json:"gpus"`   // gpu indexes, --device order
	Split           []int  `json:"split"`  // percent per GPU when 2+
	Backend         string `json:"backend"`
	Ctx             int    `json:"ctx"`
	CPUExpertLayers int    `json:"cpuExpertLayers"` // MoE expert layers kept in system RAM
	KV              string `json:"kv"`              // f16 | q8_0 | q4_0
	FlashAttn       string `json:"flashAttn"`       // on | off | auto
	ExtraArgs       string `json:"extraArgs"`
	Preset          string `json:"preset"` // named preset applied after placement flags
	ID              string `json:"id"`     // "" = derive from the file name
	Name            string `json:"name"`
}

// GPUNeed is the estimate for one GPU of a placement.
type GPUNeed struct {
	GPU          int    `json:"gpu"`
	Device       string `json:"device"`
	NeedMiB      int    `json:"needMiB"`
	FreeMiB      int    `json:"freeMiB"`
	AvailableMiB int    `json:"availableMiB"`
	HeadroomMiB  int    `json:"headroomMiB"`
	MarginMiB    int    `json:"marginMiB"`
	PoolMiB      int    `json:"poolMiB"`
	TotalMiB     int    `json:"totalMiB"`
	Source       string `json:"source"`
	Status       string `json:"status"`
}

// PlacePlan is what Add would write, shown live in the form.
type PlacePlan struct {
	ID          string            `json:"id"`
	Backend     string            `json:"backend"`
	BuildReason string            `json:"buildReason"`
	Cmd         string            `json:"cmd"`
	Env         []string          `json:"env"`
	Needs       []GPUNeed         `json:"needs"`
	Issues      []placement.Issue `json:"issues"`
	MaxCtx      int               `json:"maxCtx"`
	Correction  string            `json:"correction"`
	Routing     string            `json:"routing"` // current routing mode
	CanAdd      bool              `json:"canAdd"`
	newModel    configstore.NewModel
	pools       map[string]int
}

var idUnsafe = strings.NewReplacer(" ", "-", "_", "-", ".", "-", "/", "-", `\`, "-", ":", "-")

func suggestID(file string, taken map[string]bool) string {
	base := strings.ToLower(strings.TrimSuffix(filepath.Base(file), filepath.Ext(file)))
	base = idUnsafe.Replace(base)
	for strings.Contains(base, "--") {
		base = strings.ReplaceAll(base, "--", "-")
	}
	base = strings.Trim(base, "-")
	if base == "" {
		base = "model"
	}
	id := base
	for n := 2; taken[id]; n++ {
		id = fmt.Sprintf("%s-%d", base, n)
	}
	return id
}

// Plan works out the cmd, env, VRAM per GPU and problems for a placement.
func (m *ModelsService) Plan(r PlaceRequest) PlacePlan {
	var p PlacePlan
	issue := func(level, msg string) { p.Issues = append(p.Issues, placement.Issue{Level: level, Message: msg}) }

	d, err := m.loadConfig()
	if err != nil {
		issue("error", err.Error())
		return p
	}
	p.Routing, _ = configstore.RoutingMode(d.Text)
	existing, _ := configstore.Models(d.Text)
	taken := map[string]bool{}
	for _, e := range existing {
		taken[e.ID] = true
	}
	p.ID = r.ID
	if p.ID == "" {
		p.ID = suggestID(r.Model, taken)
	} else if taken[p.ID] {
		issue("error", fmt.Sprintf("a model called %q already exists", p.ID))
	}

	all := m.lanes.gpuInfo()
	byIdx := map[int]gpu.GPU{}
	for _, g := range all {
		byIdx[g.Index] = g
	}
	if len(r.GPUs) == 0 {
		issue("error", "choose a GPU")
		return p
	}
	if r.CPUExpertLayers < 0 {
		issue("error", "CPU expert layers can't be negative")
		return p
	}
	for _, gi := range r.GPUs {
		g, ok := byIdx[gi]
		if !ok {
			issue("error", fmt.Sprintf("unknown GPU %d", gi))
			return p
		}
		if !m.lanes.placementAllowed(g) {
			issue("error", fmt.Sprintf("%s is an integrated GPU; enable it in GPU settings before using it", g.Name))
			return p
		}
	}
	var bv BackendView
	var ok bool
	if r.Backend == "" {
		views := m.Backends()
		if slices.ContainsFunc(views, func(b BackendView) bool { return !b.Checked }) {
			issue("info", "still checking which GPUs the builds can see…")
			return p
		}
		// Compare benchmarks run with the same CPU expert layers: the form's
		// setting, else one given in the extra arguments.
		cpuMoE := r.CPUExpertLayers
		if cpuMoE == 0 {
			cpuMoE = cpuMoEFromArgs(lanes.Split(r.ExtraArgs))
		}
		var selected *BackendView
		selected, p.BuildReason = m.selectBuildForGPUs(views, r.Model, selectedGPUs(all, r.GPUs), benchPresetForSelection(), cpuMoE)
		if selected == nil && m.lanes.serviceMode() {
			for _, view := range views {
				if strings.Contains(view.Error, "device names couldn't be confirmed from the service") {
					issue("error", view.Error)
					return p
				}
			}
		}
		if selected != nil {
			bv, ok = *selected, true
			r.Backend = selected.Path
		}
	} else {
		bv, ok = m.backend(r.Backend)
	}
	switch {
	case r.Backend == "":
		issue("error", "no llama-server build can use the selected GPU(s)")
		return p
	case !ok:
		issue("error", "unknown build: "+r.Backend)
		return p
	case !bv.Checked:
		issue("info", "still checking which GPUs this build can see…")
		return p
	case bv.Error != "":
		issue("error", filepath.Base(filepath.Dir(bv.Path))+": "+bv.Error)
		return p
	}
	p.Backend = bv.Path
	var devs []string
	for _, gi := range r.GPUs {
		name := ""
		for _, dm := range bv.Devices {
			if dm.GPU == gi {
				name = dm.Name
				break
			}
		}
		if name == "" {
			issue("error", fmt.Sprintf("%s can't see %s; pick another build", bv.Label, byIdx[gi].Name))
			return p
		}
		devs = append(devs, name)
	}

	extra := strings.TrimSpace(r.ExtraArgs)
	if r.CPUExpertLayers > 0 {
		// llama-server's flag is -ncmoe / --n-cpu-moe; "--ncmoe" doesn't exist
		// and would stop the model from starting.
		extra = strings.TrimSpace(fmt.Sprintf("--n-cpu-moe %d %s", r.CPUExpertLayers, extra))
	}
	if r.MMProj != "" {
		extra = strings.TrimSpace("--mmproj " + quoteArg(r.MMProj) + " " + extra)
	}
	pl := placement.Placement{
		Binary: r.Backend, Model: r.Model, Devices: devs, SplitMode: placement.SplitLayer,
		GPULayers: -1, Ctx: r.Ctx, KVCacheK: r.KV, KVCacheV: r.KV, FlashAttn: r.FlashAttn, ExtraArgs: extra,
	}
	if len(devs) > 1 {
		pl.TensorSplit = r.Split
		pl.MainDevice = devs[0]
	}
	p.Issues = append(p.Issues, pl.Validate()...)
	g, err := pl.Generate()
	if err != nil {
		return p
	}
	p.Cmd, p.Env = g.Cmd, bv.Env
	if r.Preset != "" && m.presets != nil {
		p.Cmd, err = m.presets.applyBeneathForm(p.Cmd, r.Preset)
		if err != nil {
			issue("error", err.Error())
			return p
		}
	}
	// Presets may change the resource-affecting settings that the form also
	// exposes, so estimate from the final command rather than stale form fields.
	effective := lanes.Parse(p.Cmd)
	effectiveCtx, effectiveKVK, effectiveKVV, effectiveFlash := r.Ctx, r.KV, r.KV, r.FlashAttn
	if effective.Ctx > 0 {
		effectiveCtx = effective.Ctx
	}
	if effective.KV != "" {
		effectiveKVK = effective.KV
	}
	if effective.KVV != "" {
		effectiveKVV = effective.KVV
	}
	if effective.FlashAttn != "" {
		effectiveFlash = effective.FlashAttn
	}
	if bv.FlagsChecked && len(bv.Flags) > 0 {
		if unknown := flagcatalogue.Unknown(lanes.Split(p.Cmd), bv.Flags); len(unknown) > 0 {
			issue("warning", fmt.Sprintf("this build doesn't know %s; llama-server will refuse to start", strings.Join(unknown, ", ")))
		}
	}

	est, err := estimator.Estimate(estimator.Request{
		Model: r.Model, MMProj: r.MMProj, Ctx: effectiveCtx, KVTypeK: effectiveKVK, KVTypeV: effectiveKVV,
		FlashAttn: effectiveFlash != "off", Split: pl.TensorSplit,
	})
	if err != nil {
		issue("error", "estimate: "+err.Error())
		return p
	}
	if r.CPUExpertLayers > 0 {
		layers, perLayer, expertErr := estimator.ExpertLayers(r.Model)
		if expertErr != nil {
			issue("error", "CPU expert layers: "+expertErr.Error())
			return p
		}
		if perLayer == 0 || r.CPUExpertLayers > layers {
			issue("error", fmt.Sprintf("CPU expert layers must be between 0 and %d for this model", layers))
			return p
		}
		for i := range est.PerGPUMiB {
			removed := r.CPUExpertLayers * perLayer
			if len(pl.TensorSplit) > 1 && i < len(pl.TensorSplit) {
				removed = removed * pl.TensorSplit[i] / max(sum(pl.TensorSplit), 1)
			} else if len(est.PerGPUMiB) > 1 {
				removed /= len(est.PerGPUMiB) // no explicit split: share it across the GPUs
			}
			est.PerGPUMiB[i] = max(est.PerGPUMiB[i]-removed, 0)
		}
	}
	backend := bv.Framework
	if backend == "" {
		backend = library.FrameworkOf(bv.Path)
	}
	correction := m.lanes.correction(backend)
	p.Correction = calibration.Note(correction)
	selected := make([]gpu.GPU, 0, len(r.GPUs))
	for _, gi := range r.GPUs {
		selected = append(selected, byIdx[gi])
	}
	fitResult := m.fitFor(selected, est.PerGPUMiB, pl.TensorSplit, effectiveCtx, r.MMProj != "", false, backend)
	p.MaxCtx = est.MaxCtx
	if est.MaxCtx > 0 && effectiveCtx > est.MaxCtx {
		issue("warning", fmt.Sprintf("context %d is over the model's trained %d", effectiveCtx, est.MaxCtx))
	}

	free := m.freeMiB()
	pools := map[string]int{}
	for _, g := range all {
		if !g.Integrated || slices.Contains(r.GPUs, g.Index) {
			pools[lanes.PoolName(all, g)] = g.TotalMiB - m.lanes.headroom(g)
		}
	}
	for k, v := range configstore.CapacityPools(d.Text) {
		pools[k] = v // keep the user's sizes
	}
	caps := map[string]int{}
	for i, gi := range r.GPUs {
		g := byIdx[gi]
		need := 0
		if i < len(est.PerGPUMiB) {
			need = calibration.ApplyMiB(est.PerGPUMiB[i], correction)
		}
		pool := lanes.PoolName(all, g)
		caps[pool] = need
		n := GPUNeed{GPU: gi, Device: devs[i], NeedMiB: need, FreeMiB: free[gi], PoolMiB: pools[pool], TotalMiB: g.TotalMiB}
		n.Status = fitcheck.WontFit
		if i < len(fitResult.GPUs) {
			f := fitResult.GPUs[i]
			n.AvailableMiB, n.HeadroomMiB, n.MarginMiB, n.Source, n.Status = f.AvailableMiB, f.HeadroomMiB, f.MarginMiB, f.Source, f.Verdict
		}
		if need > pools[pool] {
			n.Status = fitcheck.WontFit
		}
		switch n.Status {
		case fitcheck.WontFit:
			margin := 0
			if i < len(fitResult.GPUs) {
				margin = fitResult.GPUs[i].MarginMiB
			}
			issue("error", fmt.Sprintf("needs %.1f GiB on %s, which is %.1f GiB beyond its safe headroom (margin %.1f GiB); lower the context, split it, or choose another GPU", gib(need), g.Name, gib(max(-margin, 0)), gib(margin)))
		case fitcheck.Tight:
			issue("warning", fmt.Sprintf("%s is tight: needs %.1f GiB with %.1f GiB headroom (margin %.1f GiB); loading is allowed but may fail in a long session", g.Name, gib(need), gib(fitResult.GPUs[i].HeadroomMiB), gib(fitResult.GPUs[i].MarginMiB)))
		}
		p.Needs = append(p.Needs, n)
	}

	switch p.Routing {
	case "", "capacity":
	default:
		issue("error", configstore.ErrOtherRouter.Error()+"; edit routing in the Config tab first")
	}
	if p.Routing == "" {
		noCaps := 0
		for _, e := range existing {
			if len(e.Capacities) == 0 {
				noCaps++
			}
		}
		if noCaps > 0 {
			issue("warning", fmt.Sprintf("this switches llama-swap to capacity routing; %d existing model(s) have no VRAM reservation, so llama-swap won't unload them to make room", noCaps))
		}
	}

	name := r.Name
	if name == "" {
		name = strings.TrimSuffix(filepath.Base(r.Model), filepath.Ext(r.Model))
	}
	p.newModel = configstore.NewModel{ID: p.ID, Name: name, Cmd: p.Cmd, Env: p.Env, Capacities: caps}
	p.pools = pools
	p.CanAdd = true
	for _, is := range p.Issues {
		if is.Level == "error" {
			p.CanAdd = false
		}
	}
	return p
}

func gib(mib int) float64 { return float64(mib) / 1024 }

func quoteArg(s string) string {
	if strings.ContainsAny(s, " \t") {
		return `"` + s + `"`
	}
	return s
}

// AddResult reports Add.
type AddResult struct {
	Saved    bool                  `json:"saved"`
	ID       string                `json:"id"`
	Problems []configstore.Problem `json:"problems"`
	Error    string                `json:"error"`
	Loading  bool                  `json:"loading"`
}

// PreviewAdd builds the config text without writing it.
func (m *ModelsService) PreviewAdd(r PlaceRequest) (ConfigPreview, error) {
	p := m.Plan(r)
	if !p.CanAdd {
		for _, is := range p.Issues {
			if is.Level == "error" {
				return ConfigPreview{}, errors.New(is.Message)
			}
		}
		return ConfigPreview{}, errors.New("can't add this placement")
	}
	d, err := m.loadConfig()
	if err != nil {
		return ConfigPreview{}, err
	}
	preview, err := previewAddText(d.Text, d.Hash, p.newModel, p.pools)
	if err != nil {
		return ConfigPreview{}, err
	}
	var warnings []string
	for _, issue := range p.Issues {
		if issue.Level != "error" {
			warnings = append(warnings, issue.Message)
		}
	}
	preview.Warnings = warnings
	if p.BuildReason != "" {
		preview.Notes = append(preview.Notes, p.BuildReason)
	}
	return preview, nil
}

// SaveAdd writes a previously reviewed placement and, with load, starts the
// model once llama-swap has picked it up.
func (m *ModelsService) SaveAdd(p ConfigPreview, load bool) AddResult {
	prev := m.lanes.RunningIDs()
	res, err := m.cfg.save(p.Text, p.BaseHash, false)
	switch {
	case err != nil:
		return AddResult{Error: err.Error()}
	case res.Conflict:
		return AddResult{Error: "config.yaml changed on disk meanwhile; try again"}
	case !res.Saved:
		return AddResult{Error: "llama-swap rejected the change", Problems: res.Problems}
	}
	out := AddResult{Saved: true, ID: p.ID, Problems: res.Problems}
	m.rememberModelFromConfig(p.ID, p.Text)
	logEvent(p.ID, logstore.Info, "Added %s to config.yaml", p.ID)
	// llama-swap reloads config.yaml and stops every model while doing so;
	// bring back what was running, plus the new model if asked.
	also := ""
	if load {
		out.Loading = true
		also = p.ID
	}
	m.lanes.restoreAfterReload(prev, also)
	return out
}
