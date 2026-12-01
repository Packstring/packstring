package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/packstring/packstring/internal/calibration"
	"github.com/packstring/packstring/internal/configstore"
	"github.com/packstring/packstring/internal/devices"
	"github.com/packstring/packstring/internal/diagnose"
	fitcheck "github.com/packstring/packstring/internal/fit"
	flagcatalogue "github.com/packstring/packstring/internal/flags"
	"github.com/packstring/packstring/internal/gpu"
	"github.com/packstring/packstring/internal/lanes"
	"github.com/packstring/packstring/internal/library"
	"github.com/packstring/packstring/internal/loadstage"
	"github.com/packstring/packstring/internal/logstore"
	"github.com/packstring/packstring/internal/procs"
	"github.com/packstring/packstring/internal/supervisor"
)

// LanesService backs the GPU lanes view: which models sit on which GPU, and
// whether each is loaded.
type LanesService struct {
	sup      *SupervisorService
	gpus     *GPUService
	settings *settingsStore
	models   *ModelsService
	power    *PowerService
	devs     devices.Cache
	flags    flagcatalogue.Cache

	mu       sync.Mutex
	gpuList  []gpu.GPU
	loadErr  map[string]string             // model id -> why the last Load failed
	loading  map[string]bool               // Load requested, llama-swap may not show it yet
	diag     map[string]diagnose.Diagnosis // model id -> why it failed, in plain words
	ready    map[string]time.Time          // models seen ready, since when (to notice crashes)
	stopping map[string]time.Time          // models Packstring is stopping on purpose
	stages   map[string]*loadstage.Tracker // active model loads, by model ID
	cal      *calibration.Store

	watchCancel context.CancelFunc // stops the background crash watch
	watchDone   chan struct{}      // closed when it has stopped
	powerMu     sync.Mutex         // serializes automatic profile changes
}

func NewLanesService(sup *SupervisorService, gpus *GPUService) *LanesService {
	s := &LanesService{sup: sup, gpus: gpus, loadErr: map[string]string{}, loading: map[string]bool{},
		diag: map[string]diagnose.Diagnosis{}, ready: map[string]time.Time{}, stopping: map[string]time.Time{}, stages: map[string]*loadstage.Tracker{}}
	if dir, err := appDataDir(); err == nil {
		if store, err := calibration.Open(filepath.Join(dir, "calibration.json")); err == nil {
			s.cal = store
		} else {
			logEvent("", logstore.Warn, "VRAM calibration disabled: %v", err)
		}
	}
	return s
}

func (s *LanesService) setPowerService(powerService *PowerService) { s.power = powerService }

func (s *LanesService) listDevices(ctx context.Context, binary string, env []string) ([]devices.Device, error) {
	return s.listDevicesWith(ctx, binary, env, -1)
}

func (s *LanesService) listDevicesFresh(ctx context.Context, binary string, env []string, maxAge time.Duration) ([]devices.Device, error) {
	return s.listDevicesWith(ctx, binary, env, maxAge)
}

func (s *LanesService) refreshDevices(ctx context.Context, binary string, env []string) ([]devices.Device, error) {
	return s.listDevicesWith(ctx, binary, env, 0)
}

func (s *LanesService) serviceMode() bool {
	return s != nil && s.sup != nil && s.sup.deviceClient() != nil
}

func (s *LanesService) deviceSource() string {
	if s.serviceMode() {
		return "service"
	}
	return "gui"
}

func (s *LanesService) listDevicesWith(ctx context.Context, binary string, env []string, maxAge time.Duration) ([]devices.Device, error) {
	if s == nil {
		return devices.List(ctx, binary, env)
	}
	if s.sup != nil {
		if remote := s.sup.deviceClient(); remote != nil {
			return s.devs.ListWith(ctx, binary, env, "service", maxAge, func(ctx context.Context, binary string, env []string) ([]devices.Device, error) {
				raw, err := remote.ListDevices(ctx, binary, env)
				if err != nil {
					return nil, fmt.Errorf("device names couldn't be confirmed from the service: %w", err)
				}
				ds := devices.Parse(raw)
				if len(ds) == 0 {
					return nil, fmt.Errorf("device names couldn't be confirmed from the service: --list-devices returned no devices")
				}
				return ds, nil
			})
		}
	}
	return s.devs.ListWith(ctx, binary, env, "gui", maxAge, devices.List)
}

// LanesView is lanes.View plus llama-swap's state.
type LanesView struct {
	lanes.View
	Running     bool                          `json:"running"` // llama-swap is up (model states are live)
	LoadErrors  map[string]string             `json:"loadErrors"`
	Diagnoses   map[string]diagnose.Diagnosis `json:"diagnoses"` // why a model failed, when Packstring could tell
	Error       string                        `json:"error"`     // config couldn't be read or parsed
	GPUSettings []GPUPlacementSetting         `json:"gpuSettings"`
}

// GPUPlacementSetting is saved by stable adapter identity, never by index.
type GPUPlacementSetting struct {
	GPU             gpu.GPU      `json:"gpu"`
	Identity        gpu.Identity `json:"identity"`
	HeadroomMiB     int          `json:"headroomMiB"`
	AllowIntegrated bool         `json:"allowIntegrated"`
}

func (s *LanesService) gpuInfo() []gpu.GPU {
	if s == nil || s.gpus == nil { // ModelsService without lanes (tests, a failed start)
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// DXGI adapter indexes can change while the app is open. Keep the last
	// good list if a driver query fails, but don't pin a successful list forever.
	if l, err := s.gpus.List(); err == nil {
		s.gpuList = l
	}
	return s.gpuList
}

// Get builds the lanes from the saved config.yaml.
func (s *LanesService) Get() LanesView {
	out := LanesView{LoadErrors: map[string]string{}, Diagnoses: map[string]diagnose.Diagnosis{}}
	info := s.sup.Info()
	if info.Config == "" {
		out.Error = "no config file: check Settings"
		return out
	}
	d, err := configstore.New(info.Config).Load()
	if err != nil {
		out.Error = err.Error()
		return out
	}
	models, err := configstore.Models(d.Text)
	if err != nil {
		out.Error = "config.yaml doesn't parse: " + err.Error()
		return out
	}
	global := configstore.GlobalMacros(d.Text)
	gpus := s.gpuInfo()
	out.GPUSettings = s.gpuPlacementSettings(gpus)
	headroom := map[int]int{}
	allowIntegrated := map[int]bool{}
	for _, g := range gpus {
		p := s.gpuPreference(g)
		headroom[g.Index] = p.HeadroomMiB
		allowIntegrated[g.Index] = p.AllowIntegrated
	}

	in := lanes.Input{
		Models: models, GlobalMacros: global, GPUs: gpus,
		Devices: map[string][]devices.Mapped{}, DeviceErrors: map[string]string{},
		FileMiB: lanes.FileMiB,
		Pools:   configstore.CapacityPools(d.Text), Headroom: headroom, AllowIntegrated: allowIntegrated,
	}
	if s.settings != nil {
		in.Remembered = s.settings.get().DeviceIdentities
	}
	unknownFlags := map[string][]string{}
	for _, m := range models {
		c := lanes.Parse(lanes.Expand(m.Cmd, m.ID, m.Macros, global))
		if !c.LlamaServer {
			continue
		}
		if cat, err := s.flags.List(context.Background(), c.Binary, library.ExpandEnv(m.Env)); err == nil && len(cat) > 0 {
			unknownFlags[m.ID] = flagcatalogue.Unknown(c.Args, cat)
		}
		if len(c.Devices) == 0 {
			continue
		}
		if _, done := in.Devices[c.Binary]; done || in.DeviceErrors[c.Binary] != "" {
			continue
		}
		if ds, err := s.listDevicesFresh(context.Background(), c.Binary, library.ExpandEnv(m.Env), time.Minute); err != nil {
			in.DeviceErrors[c.Binary] = err.Error()
		} else {
			in.Devices[c.Binary] = devices.Match(gpus, ds)
		}
	}

	in.Others = s.others(gpus, info.PID)

	if info.State == supervisor.Running {
		if r, err := s.running(info.URL); err == nil {
			in.Running = r
			out.Running = true
		}
	}

	s.mu.Lock()
	s.watchExits(in.Running)
	for id, e := range s.loadErr {
		out.LoadErrors[id] = e
	}
	for id, d := range s.diag {
		out.Diagnoses[id] = d
	}
	if in.Running != nil {
		for id := range s.loading {
			if in.Running[id] == "" {
				in.Running[id] = "starting" // requested; llama-swap hasn't listed it yet
			}
		}
	}
	loadInfo := s.loadInfo(in.Running)
	s.mu.Unlock()

	out.View = lanes.Build(in)
	s.rememberSeen(models, global, in.Devices, gpus)
	s.addCalibration(&out.View, models, global)
	addLoadInfo(&out.View, loadInfo)
	for i := range out.View.Lanes {
		for j := range out.View.Lanes[i].Models {
			addUnknownFlagNote(&out.View.Lanes[i].Models[j], unknownFlags)
		}
	}
	for i := range out.View.Split {
		addUnknownFlagNote(&out.View.Split[i], unknownFlags)
	}
	for i := range out.View.Unpinned {
		addUnknownFlagNote(&out.View.Unpinned[i], unknownFlags)
	}
	return out
}

func (s *LanesService) gpuPreference(g gpu.GPU) GPUPreference {
	if s == nil || s.settings == nil {
		return defaultGPUPreference(g)
	}
	return s.settings.gpuPreference(g)
}

func (s *LanesService) gpuPlacementSettings(gpus []gpu.GPU) []GPUPlacementSetting {
	out := make([]GPUPlacementSetting, 0, len(gpus))
	for _, g := range gpus {
		p := s.gpuPreference(g)
		out = append(out, GPUPlacementSetting{GPU: g, Identity: gpu.IdentityOf(g), HeadroomMiB: p.HeadroomMiB, AllowIntegrated: p.AllowIntegrated})
	}
	return out
}

// SaveGPUPreference persists a reserve and, for an integrated adapter, the
// explicit opt-in needed before it can become a lane or split target.
func (s *LanesService) SaveGPUPreference(identity gpu.Identity, headroomMiB int, allowIntegrated bool) error {
	if strings.TrimSpace(identity.Name) == "" {
		return fmt.Errorf("GPU identity is required")
	}
	if headroomMiB < 256 || headroomMiB > 64*1024 {
		return fmt.Errorf("headroom must be between 256 and 65536 MiB")
	}
	if s.settings == nil {
		return fmt.Errorf("settings are unavailable")
	}
	_, err := s.settings.update(func(set *Settings) {
		if set.GPUPreferences == nil {
			set.GPUPreferences = map[string]GPUPreference{}
		}
		set.GPUPreferences[gpu.IdentityKey(identity)] = GPUPreference{HeadroomMiB: headroomMiB, AllowIntegrated: allowIntegrated}
	})
	return err
}

func (s *LanesService) placementAllowed(g gpu.GPU) bool {
	return !g.Integrated || s.gpuPreference(g).AllowIntegrated
}

func (s *LanesService) headroom(g gpu.GPU) int { return s.gpuPreference(g).HeadroomMiB }

// rememberSeen fills identities for models from before this feature. Existing
// entries are never replaced here: a changed mapping must remain a warning.
func (s *LanesService) rememberSeen(models []configstore.ModelSummary, global map[string]string, all map[string][]devices.Mapped, gpus []gpu.GPU) {
	if s.settings == nil {
		return
	}
	old := s.settings.get().DeviceIdentities
	byIndex := map[int]gpu.GPU{}
	for _, g := range gpus {
		byIndex[g.Index] = g
	}
	// Work out the additions first and write settings only if there are any:
	// this runs on every 2 s lanes refresh, and a device that can't be mapped
	// right now (build error) must not cause a settings write each time.
	add := map[string]map[string]gpu.Identity{}
	for _, model := range models {
		c := lanes.Parse(lanes.Expand(model.Cmd, model.ID, model.Macros, global))
		mapped := all[c.Binary]
		if len(mapped) == 0 || len(c.Devices) == 0 {
			continue
		}
		byName := map[string]devices.Mapped{}
		for _, d := range mapped {
			byName[d.Name] = d
		}
		for _, name := range c.Devices {
			if _, ok := old[model.ID][name]; ok {
				continue
			}
			d, ok := byName[name]
			g, okGPU := byIndex[d.GPU]
			if !ok || d.GPU < 0 || !okGPU {
				continue
			}
			if add[model.ID] == nil {
				add[model.ID] = map[string]gpu.Identity{}
			}
			add[model.ID][name] = gpu.IdentityOf(g)
		}
	}
	if len(add) == 0 {
		return
	}
	_, _ = s.settings.update(func(set *Settings) {
		if set.DeviceIdentities == nil {
			set.DeviceIdentities = map[string]map[string]gpu.Identity{}
		}
		for id, names := range add {
			seen := set.DeviceIdentities[id]
			if seen == nil {
				seen = map[string]gpu.Identity{}
			}
			for name, identity := range names {
				if _, ok := seen[name]; !ok { // never replace: a change must warn
					seen[name] = identity
				}
			}
			set.DeviceIdentities[id] = seen
		}
	})
}

// rememberModelDevices records a successful config placement using the
// current adapter identities. It does not change config.yaml.
func (s *LanesService) rememberModelDevices(modelID, rawCmd string, macros, env map[string]string, environ []string) {
	if s.settings == nil || modelID == "" {
		return
	}
	c := lanes.Parse(lanes.Expand(rawCmd, modelID, macros, env))
	if !c.LlamaServer || len(c.Devices) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	ds, err := s.refreshDevices(ctx, c.Binary, library.ExpandEnv(environ))
	if err != nil {
		logEvent(modelID, logstore.Warn, "could not remember GPU identities: %v", err)
		return
	}
	gpus := s.gpuInfo()
	mapped := devices.Match(gpus, ds)
	byName := map[string]devices.Mapped{}
	byIndex := map[int]gpu.GPU{}
	for _, g := range gpus {
		byIndex[g.Index] = g
	}
	for _, d := range mapped {
		byName[d.Name] = d
	}
	ids := map[string]gpu.Identity{}
	for _, name := range c.Devices {
		d, ok := byName[name]
		g, okGPU := byIndex[d.GPU]
		if !ok || d.GPU < 0 || !okGPU {
			return
		}
		ids[name] = gpu.IdentityOf(g)
	}
	_, _ = s.settings.update(func(set *Settings) {
		if set.DeviceIdentities == nil {
			set.DeviceIdentities = map[string]map[string]gpu.Identity{}
		}
		set.DeviceIdentities[modelID] = ids
	})
}

type loadInfo struct {
	stage          string
	stageStartedAt time.Time
	loadStartedAt  time.Time
}

// loadInfo returns only active, non-failed attempts; ready and stopped cards
// should not retain an old progress line.
func (s *LanesService) loadInfo(state map[string]string) map[string]loadInfo {
	// Drop trackers for loads that are over. The Load goroutine leaves its
	// tracker in place: /running can still say "starting" for a poll after
	// /health returns, and the bar shouldn't jump back to the first step.
	for id := range s.stages {
		if state[id] != "starting" && !s.loading[id] {
			delete(s.stages, id)
		}
	}
	out := map[string]loadInfo{}
	for id, st := range state {
		if st != "starting" || s.loadErr[id] != "" {
			continue
		}
		tr := s.stages[id]
		if tr == nil {
			if s.stages == nil {
				s.stages = map[string]*loadstage.Tracker{}
			}
			tr = loadstage.New(time.Now())
			s.stages[id] = tr
		}
		x := tr.Snapshot()
		out[id] = loadInfo{stage: string(x.Stage), stageStartedAt: x.StageStartedAt, loadStartedAt: x.LoadStartedAt}
	}
	return out
}

func addLoadInfo(v *lanes.View, info map[string]loadInfo) {
	add := func(m *lanes.Model) {
		x, ok := info[m.ID]
		if !ok {
			return
		}
		m.LoadStage = x.stage
		m.LoadStageStartedAt = x.stageStartedAt
		m.LoadStartedAt = x.loadStartedAt
	}
	for i := range v.Lanes {
		for j := range v.Lanes[i].Models {
			add(&v.Lanes[i].Models[j])
		}
	}
	for i := range v.Split {
		add(&v.Split[i])
	}
	for i := range v.Unpinned {
		add(&v.Unpinned[i])
	}
}

// acceptLogLine consumes the model stream already used by LogService.
func (s *LanesService) acceptLogLine(id, line string, at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tr := s.stages[id]
	if tr == nil {
		// The log stream can see the new process before the next /running poll.
		// A process marker lets us start tracking without treating old history
		// as a new load.
		if loadstage.Detect(line) != loadstage.Starting {
			return
		}
		if s.stages == nil {
			s.stages = map[string]*loadstage.Tracker{}
		}
		tr = loadstage.New(at)
		s.stages[id] = tr
	}
	tr.Observe(line, at)
}

func addUnknownFlagNote(m *lanes.Model, unknown map[string][]string) {
	if names := unknown[m.ID]; len(names) > 0 {
		m.Notes = append(m.Notes, "this build doesn't know "+strings.Join(names, ", ")+"; llama-server will refuse to start")
	}
}

// others reports, per GPU, the VRAM used by processes llama-swap didn't
// start: another app's model (e.g. LM Studio) or the desktop. Without it a
// lane can show a full VRAM bar and "no models".
func (s *LanesService) others(gpus []gpu.GPU, llamaSwapPID int) map[int][]lanes.Other {
	usage, err := gpu.Windows{}.Processes()
	if err != nil {
		return nil
	}
	all, err := procs.Snapshot()
	if err != nil {
		return nil
	}
	byLUID := map[string][]gpu.ProcessUsage{}
	for _, u := range usage {
		byLUID[u.LUID] = append(byLUID[u.LUID], u)
	}
	out := map[int][]lanes.Other{}
	for _, g := range gpus {
		if o := lanes.Others(byLUID[g.LUID], all, llamaSwapPID, procs.CommandLine); len(o) > 0 {
			out[g.Index] = o
		}
	}
	return out
}

// otherMiB returns the VRAM held by processes Packstring didn't start.
func (s *LanesService) otherMiB(gpus []gpu.GPU) map[int]int {
	info := s.sup.Info()
	out := map[int]int{}
	for index, rows := range s.others(gpus, info.PID) {
		for _, row := range rows {
			out[index] += row.UsedMiB
		}
	}
	return out
}

func (s *LanesService) running(base string) (map[string]string, error) {
	return s.runningCtx(context.Background(), base)
}

// runningCtx is running with a parent context (the crash watch's, so
// shutdown cancels it); the 3 s timeout still applies.
func (s *LanesService) runningCtx(parent context.Context, base string) (map[string]string, error) {
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/running", nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var body struct {
		Running []struct {
			Model string `json:"model"`
			State string `json:"state"`
		} `json:"running"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, r := range body.Running {
		out[r.Model] = r.State
	}
	return out, nil
}

// RunningIDs lists the models llama-swap has loaded (ready or starting).
func (s *LanesService) RunningIDs() []string {
	info := s.sup.Info()
	if info.State != supervisor.Running {
		return nil
	}
	r, err := s.running(info.URL)
	if err != nil {
		return nil
	}
	var ids []string
	for id, st := range r {
		if st == "ready" || st == "starting" {
			ids = append(ids, id)
		}
	}
	return ids
}

// BusyModel is a loaded model that is serving requests right now.
type BusyModel struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Requests int    `json:"requests"`
	Unknown  bool   `json:"unknown"`
}

// Busy lists loaded models with requests in progress. Saving config.yaml
// makes llama-swap reload, which stops every model and cuts these requests
// off, so the UI asks before saving. Each model's own llama-server is asked
// (its /slots), not llama-swap: v274 doesn't report in-flight requests, and
// /upstream/{id} would start a stopped model. A model that can't be asked
// (other backend, --no-slots) isn't counted.
//
// Profile switching uses busyState instead, which also reports the models it
// couldn't ask: unloading one of those needs the user's say-so.
func (s *LanesService) Busy() []BusyModel {
	out, _, err := s.busyState()
	if err != nil {
		return nil // can't tell: the save guard doesn't block saving
	}
	return out
}

// busyState also reports models whose /slots endpoint could not be checked.
// Profiles must not treat an unavailable busy check as proof that unloading is safe.
func (s *LanesService) busyState() ([]BusyModel, []string, error) {
	info := s.sup.Info()
	if info.State != supervisor.Running {
		return nil, nil, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, info.URL+"/running", nil)
	if err != nil {
		return nil, nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, nil, err
	}
	var body struct {
		Running []struct {
			Model string `json:"model"`
			Name  string `json:"name"`
			State string `json:"state"`
			Proxy string `json:"proxy"`
		} `json:"running"`
	}
	if err := jsonDecode(resp, &body); err != nil {
		return nil, nil, err
	}
	var out []BusyModel
	var unknown []string
	var mu sync.Mutex
	var wg sync.WaitGroup
	// Ask every model at once, so one slow server doesn't add its wait to
	// the others' (they share the 3 s timeout).
	for _, r := range body.Running {
		if r.State != "ready" {
			continue
		}
		if r.Proxy == "" {
			unknown = append(unknown, r.Model)
			continue
		}
		wg.Add(1)
		go func(id, name, proxy string) {
			defer wg.Done()
			n, _, known := slotsInfo(ctx, proxy)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case !known:
				unknown = append(unknown, id)
			case n > 0:
				out = append(out, BusyModel{ID: id, Name: name, Requests: n})
			}
		}(r.Model, r.Name, r.Proxy)
	}
	wg.Wait()
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	slices.Sort(unknown)
	return out, unknown, nil
}

// slotsBusy counts the slots a llama-server at base is processing; 0 if it
// can't be asked.
func slotsBusy(ctx context.Context, base string) int {
	busy, _, _ := slotsInfo(ctx, base)
	return busy
}

// slotsInfo returns busy and total slots. The third result distinguishes a
// server that does not expose /slots from a server with zero busy slots.
func slotsInfo(ctx context.Context, base string) (int, int, bool) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(base, "/")+"/slots", nil)
	if err != nil {
		return 0, 0, false
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, 0, false
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return 0, 0, false
	}
	var slots []struct {
		IsProcessing bool `json:"is_processing"`
	}
	if jsonDecode(resp, &slots) != nil {
		return 0, 0, false
	}
	busy := 0
	for _, sl := range slots {
		if sl.IsProcessing {
			busy++
		}
	}
	return busy, len(slots), true
}

// listed reports whether llama-swap's /v1/models has id.
func (s *LanesService) listed(base, id string) bool {
	// Bounded: restoreAfterReload calls this in a loop, and a hung
	// llama-swap mustn't pile up goroutines waiting on it.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v1/models", nil)
	if err != nil {
		return false
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return false
	}
	var body struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if jsonDecode(resp, &body) != nil {
		return false
	}
	for _, x := range body.Data {
		if x.ID == id {
			return true
		}
	}
	return false
}

// restoreAfterReload works around llama-swap stopping every model when it
// reloads config.yaml (v274 swaps in a new server on each change). Call it
// right after saving, with the models that were running before: it waits
// for the reload, then loads them again, plus also (a newly added model the
// user asked to load) once llama-swap lists it.
func (s *LanesService) restoreAfterReload(prev []string, also string) {
	s.expectStop(prev...) // the reload stops them; that isn't a crash
	go func() {
		info := s.sup.Info()
		if info.State != supervisor.Running {
			return
		}
		base := info.URL
		// The watcher polls every 2 s; give the reload up to ~20 s.
		reloaded := false
		for range 40 {
			time.Sleep(500 * time.Millisecond)
			if also != "" && !s.listed(base, also) {
				continue
			}
			if len(prev) == 0 {
				reloaded = true
				break
			}
			r, err := s.running(base)
			if err != nil {
				continue
			}
			gone := true
			for _, id := range prev {
				if st := r[id]; st == "ready" || st == "starting" {
					gone = false
				}
			}
			if gone {
				reloaded = true
				break
			}
		}
		if !reloaded && also == "" {
			return // no reload happened (or it kept the models): nothing to do
		}
		want := append([]string(nil), prev...)
		if also != "" && !slices.Contains(want, also) {
			want = append(want, also)
		}
		if len(prev) > 0 {
			logEvent("", logstore.Info, "llama-swap reloaded config.yaml, which stopped %s; loading again", strings.Join(prev, ", "))
		}
		for _, id := range want {
			if s.listed(base, id) { // skip models the save removed
				_ = s.Load(id)
			}
		}
	}()
}

func jsonDecode(resp *http.Response, v any) error {
	defer resp.Body.Close()
	return json.NewDecoder(resp.Body).Decode(v)
}

func (s *LanesService) baseURL() (string, error) {
	info := s.sup.Info()
	if info.State != supervisor.Running {
		return "", fmt.Errorf("llama-swap isn't running")
	}
	return info.URL, nil
}

// Load asks llama-swap to start a model. It returns at once; the model shows
// as starting, then ready (or a load error) on the next Get.
//
// llama-swap has no load endpoint, so this requests the model's own /health
// through /upstream/{model}/, which starts it (and whatever llama-swap
// unloads to make room, per its groups/capacity rules).
func (s *LanesService) Load(id string) error {
	return s.load(id, false)
}

// loadForGamingRestore keeps the normal UI load gate in place while allowing
// Gaming mode's own restore operation to bring its remembered models back.
func (s *LanesService) loadForGamingRestore(id string) error {
	return s.load(id, true)
}

func (s *LanesService) load(id string, bypassGaming bool) error {
	if !bypassGaming && s.sup != nil && s.sup.gamingActive() {
		return errors.New("Packstring is in Gaming mode")
	}
	if s.models != nil {
		result, err := s.models.fitModel(id)
		if err != nil {
			return err
		}
		if result.Overall == fitcheck.WontFit {
			return fmt.Errorf("%s", fitFailureMessage(result))
		}
		if result.Overall == fitcheck.Tight {
			logEvent(id, logstore.Warn, "Fit is tight: %s", fitFailureMessage(result))
		}
	}
	s.applyAutomaticPower(id)
	base, err := s.baseURL()
	if err != nil {
		return err
	}
	started := time.Now()
	pin := ModelBuildPin{}
	if s.models != nil {
		pin = s.models.ModelBuildPin(id)
	}
	s.mu.Lock()
	if s.loading[id] {
		s.mu.Unlock()
		return nil
	}
	s.loading[id] = true
	if s.stages == nil {
		s.stages = map[string]*loadstage.Tracker{}
	}
	s.stages[id] = loadstage.New(started)
	delete(s.loadErr, id)
	delete(s.diag, id)
	delete(s.stopping, id)
	s.mu.Unlock()

	logEvent(id, logstore.Info, "Loading %s", id)
	go func(start time.Time) {
		err := s.request(http.MethodGet, base+"/upstream/"+url.PathEscape(id)+"/health", 30*time.Minute)
		s.mu.Lock()
		delete(s.loading, id)
		if err != nil {
			s.loadErr[id] = err.Error()
		}
		s.mu.Unlock()
		if err != nil {
			logEvent(id, logstore.Error, "Loading %s failed after %s: %v", id, time.Since(start).Round(time.Second), err)
			s.diagnoseFailure(id, start, err.Error(), false)
		} else {
			if pin.BuildPath != "" && s.models != nil {
				qualityCtx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
				qualityErr := s.models.qualityCheckModel(qualityCtx, id)
				cancel()
				if qualityErr != nil {
					message := "quality check failed: " + qualityErr.Error()
					if pin.LastGoodPath != "" {
						message += "; last good build is " + filepath.Base(filepath.Dir(pin.LastGoodPath))
					}
					s.mu.Lock()
					s.loadErr[id] = message
					s.mu.Unlock()
					logEvent(id, logstore.Error, "%s", message)
					return
				}
				s.models.recordGoodBuild(id, pin.BuildPath)
			}
			logEvent(id, logstore.Info, "%s is ready (took %s)", id, time.Since(start).Round(100*time.Millisecond))
		}
	}(started)
	return nil
}

// Unload stops one model.
func (s *LanesService) Unload(id string) error {
	base, err := s.baseURL()
	if err != nil {
		return err
	}
	s.mu.Lock()
	delete(s.loadErr, id)
	delete(s.diag, id)
	delete(s.stages, id)
	s.mu.Unlock()
	s.expectStop(id)
	logEvent(id, logstore.Info, "Unloading %s", id)
	if err := s.request(http.MethodPost, base+"/api/models/unload/"+url.PathEscape(id), 2*time.Minute); err != nil {
		logEvent(id, logstore.Error, "Unloading %s failed: %v", id, err)
		return err
	}
	if s.sup != nil {
		s.sup.syncServiceModels()
	}
	s.restoreUnusedAutomaticPower()
	return nil
}

func (s *LanesService) request(method, u string, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, u, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return fmt.Errorf("llama-swap: %s: %s", resp.Status, string(b))
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	return nil
}
