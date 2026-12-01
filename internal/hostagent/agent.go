// Package hostagent adapts Packstring's existing headless-capable packages to
// the hostapi contract. It intentionally does not import Wails or package main.
package hostagent

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/packstring/packstring/internal/configstore"
	"github.com/packstring/packstring/internal/devices"
	"github.com/packstring/packstring/internal/gpu"
	"github.com/packstring/packstring/internal/hostapi"
	"github.com/packstring/packstring/internal/lanes"
	"github.com/packstring/packstring/internal/library"
	"github.com/packstring/packstring/internal/logstore"
	"github.com/packstring/packstring/internal/power"
	"github.com/packstring/packstring/internal/supervisor"
)

// Options supplies existing local owners. The callback fields let the Wails
// application contribute its already-built lanes without making this package
// depend on GUI service structs.
type Options struct {
	HostIDPath       string
	DisplayName      string
	OS               string
	AgentVersion     string
	APIMin           int
	APIMax           int
	Capabilities     []string
	ConfigPath       string
	InferenceBaseURL string
	// Inference, when set, overrides InferenceBaseURL on every Models call
	// and returns the URL or, when it is empty, a note saying why.
	Inference func() (url, note string)

	Supervisor StatusSource
	GPU        gpu.Provider
	Logs       *logstore.Store
	LogEntries func() ([]hostapi.LogEntry, error)
	Lanes      func() (lanes.View, error)
	Running    func() map[string]string
	LoadErrors func() map[string]string
	Gateway    func() (hostapi.HealthState, string)
	Now        func() time.Time
	LogLimit   int
	Power      *power.Manager
}

// StatusSource is the small part of a child supervisor or service client the
// read-only contract needs. Keeping this narrow lets both owners be adapted.
type StatusSource interface {
	Status() supervisor.Status
}

// HTTPStatusSource observes an already-running llama-swap. It deliberately
// treats an unreachable proxy as stopped so a headless agent can still serve
// its own status and GPU snapshots during first-run setup.
type HTTPStatusSource struct {
	Base   string
	Client *http.Client
}

func (p HTTPStatusSource) Status() supervisor.Status {
	base := strings.TrimRight(p.Base, "/")
	if base == "" {
		return supervisor.Status{State: supervisor.Stopped, Error: "llama-swap URL is empty"}
	}
	client := p.Client
	if client == nil {
		client = &http.Client{Timeout: 2 * time.Second}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/health", nil)
	if err != nil {
		return supervisor.Status{State: supervisor.Stopped, URL: base, Error: err.Error()}
	}
	resp, err := client.Do(req)
	if err != nil {
		return supervisor.Status{State: supervisor.Stopped, URL: base, Error: "llama-swap unavailable: " + err.Error()}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return supervisor.Status{State: supervisor.Starting, URL: base, Error: "llama-swap /health: " + resp.Status}
	}
	return supervisor.Status{State: supervisor.Running, URL: base}
}

// ProbeRunning reads llama-swap's loaded models; nil means it is unavailable.
func ProbeRunning(base string) map[string]string {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(base, "/")+"/running", nil)
	if err != nil {
		return nil
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	var body struct {
		Running []struct {
			Model string `json:"model"`
			State string `json:"state"`
		} `json:"running"`
	}
	if json.NewDecoder(resp.Body).Decode(&body) != nil {
		return nil
	}
	out := map[string]string{}
	for _, item := range body.Running {
		out[item.Model] = item.State
	}
	return out
}

type Agent struct {
	hostID       string
	displayName  string
	os           string
	agentVersion string
	apiMin       int
	apiMax       int
	capabilities []string
	configPath   string
	inferenceURL string
	inference    func() (string, string)
	supervisor   StatusSource
	gpu          gpu.Provider
	logs         *logstore.Store
	logEntries   func() ([]hostapi.LogEntry, error)
	lanes        func() (lanes.View, error)
	running      func() map[string]string
	loadErrors   func() map[string]string
	gateway      func() (hostapi.HealthState, string)
	now          func() time.Time
	logLimit     int
	power        *power.Manager
	mu           sync.Mutex
	generation   uint64
}

var _ hostapi.Agent = (*Agent)(nil)

func New(opts Options) (*Agent, error) {
	id, err := hostapi.LoadOrCreateHostID(opts.HostIDPath)
	if err != nil {
		return nil, err
	}
	if opts.DisplayName == "" {
		opts.DisplayName, _ = os.Hostname()
		if opts.DisplayName == "" {
			opts.DisplayName = "Packstring host"
		}
	}
	if opts.OS == "" {
		opts.OS = runtime.GOOS
	}
	if opts.AgentVersion == "" {
		opts.AgentVersion = "dev"
	}
	if opts.APIMin == 0 {
		opts.APIMin = hostapi.APIMin
	}
	if opts.APIMax == 0 {
		opts.APIMax = hostapi.APIMax
	}
	if opts.ConfigPath != "" {
		opts.ConfigPath = filepath.Clean(opts.ConfigPath)
	}
	if opts.Supervisor == nil {
		opts.Supervisor = supervisor.New(supervisor.Options{Config: opts.ConfigPath})
	}
	if opts.GPU == nil {
		opts.GPU = gpu.Default()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.LogLimit <= 0 {
		opts.LogLimit = 200
	}
	if opts.Capabilities == nil {
		opts.Capabilities = []string{"info", "health", "gpus", "lanes", "models", "logs"}
	}
	if opts.Power != nil {
		opts.Capabilities = append(opts.Capabilities, hostapi.CapabilityPower)
	}
	return &Agent{
		hostID: id, displayName: opts.DisplayName, os: opts.OS, agentVersion: opts.AgentVersion,
		apiMin: opts.APIMin, apiMax: opts.APIMax, capabilities: append([]string(nil), opts.Capabilities...),
		configPath: opts.ConfigPath, inferenceURL: opts.InferenceBaseURL, inference: opts.Inference, supervisor: opts.Supervisor,
		gpu: opts.GPU, logs: opts.Logs, logEntries: opts.LogEntries, lanes: opts.Lanes, running: opts.Running,
		loadErrors: opts.LoadErrors, gateway: opts.Gateway, now: opts.Now, logLimit: opts.LogLimit,
		power: opts.Power,
	}, nil
}

func (a *Agent) PowerSnapshot() (power.Snapshot, error) {
	if a == nil || a.power == nil {
		return power.Snapshot{}, errors.New("power control is unavailable")
	}
	return a.power.Snapshot()
}

func (a *Agent) SetPower(req power.SetRequest) (power.Device, error) {
	if a == nil || a.power == nil {
		return power.Device{}, errors.New("power control is unavailable")
	}
	return a.power.Apply(req)
}

func (a *Agent) RestorePower(id gpu.Identity) error {
	if a == nil || a.power == nil {
		return errors.New("power control is unavailable")
	}
	return a.power.Restore(id)
}

func (a *Agent) RestoreAllPower() error {
	if a == nil || a.power == nil {
		return nil
	}
	return a.power.RestoreAll()
}

func (a *Agent) WatchdogPower() error {
	if a == nil || a.power == nil {
		return nil
	}
	return a.power.Watchdog()
}

func (a *Agent) meta() hostapi.SnapshotMeta {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.generation++
	return hostapi.SnapshotMeta{HostID: a.hostID, AgentVersion: a.agentVersion, ObservedAt: a.now(), SnapshotGeneration: a.generation}
}

func (a *Agent) Info() (hostapi.Info, error) {
	return hostapi.Info{SnapshotMeta: a.meta(), DisplayName: a.displayName, OS: a.os,
		APIMin: a.apiMin, APIMax: a.apiMax, Capabilities: append([]string(nil), a.capabilities...)}, nil
}

func (a *Agent) Health() (hostapi.Health, error) {
	h := hostapi.Health{SnapshotMeta: a.meta(), Agent: hostapi.StateHealthy, Gateway: hostapi.StateUnknown}
	if a.gateway != nil {
		h.Gateway, h.LastError = a.gateway()
	}
	if a.supervisor == nil {
		h.LlamaSwap = hostapi.StateUnknown
		h.LastError = firstError(h.LastError, "llama-swap supervisor is unavailable")
		return h, errors.New(h.LastError)
	}
	status := a.supervisor.Status()
	switch status.State {
	case supervisor.Running:
		h.LlamaSwap = hostapi.StateHealthy
	case supervisor.Starting, supervisor.Stopping:
		h.LlamaSwap = hostapi.StateStarting
	case supervisor.Crashed:
		h.LlamaSwap = hostapi.StateFailed
	default:
		h.LlamaSwap = hostapi.StateStopped
	}
	h.LastError = firstError(h.LastError, status.Error)
	return h, nil
}

func (a *Agent) GPUs() (hostapi.GPUs, error) {
	out := hostapi.GPUs{SnapshotMeta: a.meta(), GPUs: []hostapi.GPU{}}
	if a.gpu == nil {
		return out, errors.New("GPU provider is unavailable")
	}
	list, listErr := a.gpu.List()
	samples, sampleErr := a.gpu.Sample()
	// A partial error still carries the vendor values; keep those.
	var partial *gpu.PartialSampleError
	if sampleErr != nil && !errors.As(sampleErr, &partial) {
		samples = nil
	}
	used := map[int]bool{}
	for _, item := range list {
		sample, ok := matchSample(item, samples, used)
		out.GPUs = append(out.GPUs, hostapi.GPU{ID: adapterID(item), Name: item.Name, Vendor: item.Vendor,
			TotalMiB: item.TotalMiB, Integrated: item.Integrated, Available: ok,
			Sample: sampleContract(sample, a.now())})
	}
	if listErr != nil {
		return out, joinErrors(listErr, sampleErr)
	}
	if sampleErr != nil {
		out.SampleError = sampleErr.Error()
	}
	return out, nil
}

func (a *Agent) Lanes() (hostapi.Lanes, error) {
	out := hostapi.Lanes{SnapshotMeta: a.meta(), Lanes: []hostapi.Lane{}, Split: []hostapi.LaneModel{}, Unpinned: []hostapi.LaneModel{}}
	if a.lanes != nil {
		view, err := a.lanes()
		if err != nil {
			return out, err
		}
		return a.convertLanes(out, view, nil), nil
	}
	doc, err := a.readConfig()
	if err != nil {
		return out, err
	}
	if strings.TrimSpace(doc.Text) == "" {
		return out, nil
	}
	models, err := configstore.Models(doc.Text)
	if err != nil {
		return out, err
	}
	var physical []gpu.GPU
	var gpuErr error
	if a.gpu != nil {
		physical, gpuErr = a.gpu.List()
	}
	if gpuErr != nil {
		return out, gpuErr
	}
	input := lanes.Input{Models: models, GlobalMacros: configstore.GlobalMacros(doc.Text), GPUs: physical,
		Devices: map[string][]devices.Mapped{}, DeviceErrors: map[string]string{}, Running: a.runningState(), FileMiB: lanes.FileMiB}
	for _, model := range models {
		command := lanes.Parse(lanes.Expand(model.Cmd, model.ID, model.Macros, input.GlobalMacros))
		if !command.LlamaServer || len(command.Devices) == 0 || command.Binary == "" {
			continue
		}
		if _, cached := input.Devices[command.Binary]; cached {
			continue
		}
		listed, listErr := devices.List(context.Background(), command.Binary, library.ExpandEnv(model.Env))
		if listErr != nil {
			input.DeviceErrors[command.Binary] = listErr.Error()
			continue
		}
		input.Devices[command.Binary] = devices.Match(physical, listed)
	}
	return a.convertLanes(out, lanes.Build(input), physical), nil
}

// convertLanes maps the internal view to the contract. physical may be nil, in
// which case the adapters are listed once here rather than once per model.
func (a *Agent) convertLanes(out hostapi.Lanes, view lanes.View, physical []gpu.GPU) hostapi.Lanes {
	if physical == nil && a.gpu != nil {
		physical, _ = a.gpu.List()
	}
	// Lane models carry physical indexes internally. The public contract only
	// emits stable adapter identities, never those volatile indexes.
	byIndex := map[int]string{}
	for _, item := range physical {
		byIndex[item.Index] = adapterID(item)
	}
	convert := func(model lanes.Model) hostapi.LaneModel { return laneModel(model, byIndex) }
	for _, lane := range view.Lanes {
		converted := hostapi.Lane{GPU: hostapi.GPURef{ID: adapterID(lane.GPU), Name: lane.GPU.Name}, Models: []hostapi.LaneModel{},
			PoolMiB: lane.PoolMiB, PlannedMiB: lane.PlannedMiB, RealFreeMiB: lane.RealFreeMiB}
		for _, model := range lane.Models {
			converted.Models = append(converted.Models, convert(model))
		}
		out.Lanes = append(out.Lanes, converted)
	}
	for _, model := range view.Split {
		out.Split = append(out.Split, convert(model))
	}
	for _, model := range view.Unpinned {
		out.Unpinned = append(out.Unpinned, convert(model))
	}
	return out
}

func (a *Agent) Models() (hostapi.Models, error) {
	out := hostapi.Models{SnapshotMeta: a.meta(), Models: []hostapi.Model{}}
	models, err := a.readModels()
	if err != nil {
		return out, err
	}
	inferenceURL, inferenceNote := a.inferenceURL, ""
	if a.inference != nil {
		inferenceURL, inferenceNote = a.inference()
	}
	running, loadErrors := a.runningState(), map[string]string{}
	if a.loadErrors != nil {
		loadErrors = a.loadErrors()
	}
	for _, model := range models {
		state := running[model.ID]
		status := hostapi.ModelStopped
		if loadErrors[model.ID] != "" {
			status = hostapi.ModelFailed
		} else {
			switch state {
			case "ready":
				status = hostapi.ModelReady
			case "starting", "loading":
				status = hostapi.ModelLoading
			case "", "stopped":
				status = hostapi.ModelStopped
			default:
				status = hostapi.ModelUnknown
			}
		}
		out.Models = append(out.Models, hostapi.Model{ID: model.ID, Name: model.Name, Aliases: append([]string(nil), model.Aliases...),
			Status: status, Ready: status == hostapi.ModelReady, InferenceBaseURL: inferenceURL, InferenceURLNote: inferenceNote})
	}
	return out, nil
}

func (a *Agent) Logs() (hostapi.Logs, error) {
	out := hostapi.Logs{SnapshotMeta: a.meta(), Entries: []hostapi.LogEntry{}}
	if a.logEntries != nil {
		entries, err := a.logEntries()
		if err != nil {
			return out, err
		}
		if len(entries) > a.logLimit {
			out.Truncated = true
			entries = entries[len(entries)-a.logLimit:]
		}
		out.Entries = append(out.Entries, entries...)
		return out, nil
	}
	if a.logs == nil {
		return out, nil
	}
	entries, err := a.logs.Query(logstore.Filter{Limit: a.logLimit + 1})
	if err != nil {
		return out, err
	}
	if len(entries) > a.logLimit {
		out.Truncated = true
		entries = entries[len(entries)-a.logLimit:]
	}
	for _, entry := range entries {
		out.Entries = append(out.Entries, hostapi.LogEntry{Time: entry.Time, Source: entry.Source, Model: entry.Model,
			Level: entry.Level, Text: logstore.RedactCommandLine(entry.Text)})
	}
	return out, nil
}

func (a *Agent) readConfig() (configstore.Doc, error) {
	if a.configPath == "" {
		return configstore.Doc{}, nil
	}
	d, err := configstore.New(a.configPath).Load()
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return configstore.Doc{}, nil
		}
		return configstore.Doc{}, err
	}
	return d, nil
}

func (a *Agent) readModels() ([]configstore.ModelSummary, error) {
	d, err := a.readConfig()
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(d.Text) == "" {
		return []configstore.ModelSummary{}, nil
	}
	return configstore.Models(d.Text)
}

func (a *Agent) runningState() map[string]string {
	if a.running == nil {
		return nil
	}
	return a.running()
}

func laneModel(model lanes.Model, byIndex map[int]string) hostapi.LaneModel {
	ids := make([]string, 0, len(model.GPUs))
	for _, index := range model.GPUs {
		if id := byIndex[index]; id != "" {
			ids = append(ids, id)
		}
	}
	return hostapi.LaneModel{ID: model.ID, Name: model.Name, GPUIDs: ids, Backend: model.Backend, State: model.State,
		Notes: append([]string(nil), model.Notes...), LoadStage: model.LoadStage, EstimatedMiB: model.EstimatedMiB, MeasuredMiB: model.MeasuredMiB}
}

func adapterID(item gpu.GPU) string {
	if item.UUID != "" {
		return "uuid:" + strings.ToLower(item.UUID)
	}
	if item.PCI != "" {
		return "pci:" + strings.ToLower(item.PCI)
	}
	return "name:" + strings.ToLower(strings.TrimSpace(item.Name))
}

// matchSample finds an adapter's live sample. The LUID is what joins DXGI and
// the performance counters on Windows; the PCI bus and name are fallbacks.
// used marks samples already taken, so two identical cards matched by name
// get one sample each rather than sharing the first.
func matchSample(item gpu.GPU, samples []gpu.Sample, used map[int]bool) (gpu.Sample, bool) {
	take := func(match func(gpu.Sample) bool) (gpu.Sample, bool) {
		for i, sample := range samples {
			if !used[i] && match(sample) {
				used[i] = true
				return sample, true
			}
		}
		return gpu.Sample{}, false
	}
	if item.LUID != "" {
		if sample, ok := take(func(s gpu.Sample) bool { return strings.EqualFold(s.LUID, item.LUID) }); ok {
			return sample, true
		}
	}
	if item.PCIBus != 0 {
		if sample, ok := take(func(s gpu.Sample) bool { return s.PCIBus == item.PCIBus }); ok {
			return sample, true
		}
	}
	return take(func(s gpu.Sample) bool {
		return strings.EqualFold(strings.TrimSpace(s.Name), strings.TrimSpace(item.Name))
	})
}

func sampleContract(sample gpu.Sample, at time.Time) hostapi.GPUSample {
	if at.IsZero() {
		at = time.Now()
	}
	return hostapi.GPUSample{ObservedAt: at, UsedMiB: sample.UsedMiB, FreeMiB: sample.FreeMiB, MemoryAvailable: sample.MemoryAvailable, UtilPct: sample.UtilPct,
		UtilAvailable: sample.UtilAvailable, TempC: sample.TempC, TempAvailable: sample.TempAvailable,
		PowerW: sample.PowerW, PowerAvailable: sample.PowerAvailable}
}

func firstError(current, next string) string {
	if current != "" {
		return current
	}
	return next
}

func joinErrors(a, b error) error {
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}
	return errors.Join(a, b)
}
