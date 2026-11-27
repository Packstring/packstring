package main

import (
	"context"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/packstring/packstring/internal/calibration"
	"github.com/packstring/packstring/internal/configstore"
	"github.com/packstring/packstring/internal/devices"
	"github.com/packstring/packstring/internal/estimator"
	"github.com/packstring/packstring/internal/gpu"
	"github.com/packstring/packstring/internal/lanes"
	"github.com/packstring/packstring/internal/library"
	"github.com/packstring/packstring/internal/logstore"
	"github.com/packstring/packstring/internal/procs"
	"github.com/packstring/packstring/internal/supervisor"
)

const calibrationSettle = 3 * time.Second

func calibrationKey(m configstore.ModelSummary, global map[string]string) (calibration.Key, bool) {
	c := lanes.Parse(lanes.Expand(m.Cmd, m.ID, m.Macros, global))
	if !c.LlamaServer || c.Model == "" || len(c.Devices) == 0 {
		return calibration.Key{}, false
	}
	split, ok := calibrationSplit(c.TensorSplit)
	if !ok {
		return calibration.Key{}, false
	}
	backend := library.FrameworkOf(c.Binary)
	if backend == "" {
		backend = deviceBackend(c.Devices[0])
	}
	kvk, kvv := effectiveKV(c.KV, c.KVV)
	return calibration.Key{Model: c.Model, Build: c.Binary, Backend: backend, Devices: c.Devices,
		Split: split, Ctx: c.Ctx, KVK: kvk, KVV: kvv, FlashAttn: c.FlashAttn != "off", CPUMoE: c.CPUMoE}, true
}

func (s *LanesService) stableCalibrationKey(m configstore.ModelSummary, global map[string]string) (calibration.Key, bool) {
	key, ok := calibrationKey(m, global)
	if !ok {
		return key, false
	}
	gpus := s.gpuInfo()
	ds, err := s.listDevices(context.Background(), key.Build, library.ExpandEnv(m.Env))
	if err != nil {
		return key, true
	}
	byIndex := map[int]gpu.GPU{}
	for _, g := range gpus {
		byIndex[g.Index] = g
	}
	ids := make([]gpu.Identity, len(key.Devices))
	matched := devices.Match(gpus, ds)
	for i, name := range key.Devices {
		for _, d := range matched {
			if d.Name == name {
				if g, found := byIndex[d.GPU]; found {
					ids[i] = gpu.IdentityOf(g)
				}
			}
		}
		if ids[i].Name == "" {
			return key, true
		}
	}
	key.DeviceIdentities = ids
	return key, true
}

func effectiveKV(k, v string) (string, string) {
	if k == "" {
		k = "f16"
	}
	if v == "" {
		v = k
	}
	return k, v
}

func calibrationSplit(raw string) ([]int, bool) {
	if strings.TrimSpace(raw) == "" {
		return nil, true
	}
	var out []int
	for _, part := range strings.Split(raw, ",") {
		n, err := strconv.Atoi(strings.TrimSpace(part))
		if err != nil || n <= 0 {
			return nil, false
		}
		out = append(out, n)
	}
	return out, true
}

func deviceBackend(name string) string {
	return strings.TrimRightFunc(name, unicode.IsDigit)
}

func (s *LanesService) addCalibration(v *lanes.View, models []configstore.ModelSummary, global map[string]string) {
	if s.cal == nil {
		return
	}
	records := s.cal.Records()
	byID := map[string]calibration.Key{}
	for _, m := range models {
		if key, ok := s.stableCalibrationKey(m, global); ok {
			byID[m.ID] = key
		}
	}
	add := func(m *lanes.Model) {
		key, ok := byID[m.ID]
		if !ok {
			return // no usable key: a zero Key must not match anything
		}
		r, ok := calibration.Match(records, key)
		if !ok {
			return
		}
		for _, n := range r.EstimatedMiB {
			m.EstimatedMiB += n
		}
		for _, n := range r.MeasuredMiB {
			m.MeasuredMiB += n
		}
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

func (s *LanesService) correction(backend string) calibration.Correction {
	if s.cal == nil {
		return calibration.Correction{Backend: backend, Factor: 1}
	}
	return calibration.CorrectionFor(s.cal.Records(), backend)
}

// calibrateWhenReady samples only the llama-server that belongs to id. A
// model can disappear while the settle timer is running, so every lookup is
// checked again before the sample is stored.
func (s *LanesService) calibrateWhenReady(id string, readyAt time.Time) {
	time.Sleep(calibrationSettle)
	s.mu.Lock()
	stillReady := s.ready[id].Equal(readyAt)
	s.mu.Unlock()
	if !stillReady {
		return
	}
	if s.cal == nil {
		s.calibrationSkip(id, "calibration store is unavailable")
		return
	}

	info := s.sup.Info()
	if info.State != supervisor.Running {
		s.calibrationSkip(id, "llama-swap stopped before measurement")
		return
	}
	d, err := configstore.New(info.Config).Load()
	if err != nil {
		s.calibrationSkip(id, "config could not be read: "+err.Error())
		return
	}
	models, err := configstore.Models(d.Text)
	if err != nil {
		s.calibrationSkip(id, "config could not be parsed: "+err.Error())
		return
	}
	global := configstore.GlobalMacros(d.Text)
	var target configstore.ModelSummary
	found := false
	for _, m := range models {
		if m.ID == id {
			target, found = m, true
			break
		}
	}
	if !found {
		s.calibrationSkip(id, "model is no longer in config.yaml")
		return
	}
	key, ok := s.stableCalibrationKey(target, global)
	if !ok {
		s.calibrationSkip(id, "command is not a fully specified llama-server placement")
		return
	}
	running, err := s.running(info.URL)
	if err != nil || running[id] != "ready" {
		s.calibrationSkip(id, "model is no longer ready")
		return
	}

	// Bounded so a stuck service pipe can't hang this goroutine.
	listCtx, cancelList := context.WithTimeout(context.Background(), 5*time.Second)
	servers, err := s.calibrationServers(listCtx, info.PID)
	cancelList()
	if err != nil {
		s.calibrationSkip(id, "process list unavailable: "+err.Error())
		return
	}
	pids := map[string][]int{}
	for _, m := range models {
		if running[m.ID] != "ready" {
			continue
		}
		mc, ok := s.stableCalibrationKey(m, global)
		if !ok {
			continue
		}
		for pid, cmd := range servers {
			if samePath(cmd.Model, mc.Model) {
				pids[m.ID] = append(pids[m.ID], pid)
			}
		}
	}
	if len(pids[id]) != 1 {
		s.calibrationSkip(id, fmt.Sprintf("found %d llama-server processes for the model", len(pids[id])))
		return
	}
	owner := map[int][]string{}
	for modelID, candidates := range pids {
		for _, pid := range candidates {
			owner[pid] = append(owner[pid], modelID)
		}
	}
	if len(owner[pids[id][0]]) != 1 {
		s.calibrationSkip(id, "two ready models resolve to the same llama-server PID")
		return
	}

	usage, err := gpu.Windows{}.Processes()
	if err != nil {
		s.calibrationSkip(id, "GPU process usage unavailable: "+err.Error())
		return
	}
	gpus := s.gpuInfo()
	ds, err := s.listDevices(context.Background(), key.Build, library.ExpandEnv(target.Env))
	if err != nil {
		s.calibrationSkip(id, "device mapping unavailable: "+err.Error())
		return
	}
	mapped := devices.Match(gpus, ds)
	if len(key.DeviceIdentities) == 0 {
		key.DeviceIdentities = make([]gpu.Identity, len(key.Devices))
		for i, name := range key.Devices {
			for _, d := range mapped {
				if d.Name == name {
					if g, found := gpuByIndex(gpus, d.GPU); found {
						key.DeviceIdentities[i] = gpu.IdentityOf(g)
					}
				}
			}
		}
	}
	byDevice := map[string]devices.Mapped{}
	for _, d := range mapped {
		byDevice[d.Name] = d
	}
	measured := make([]int, len(key.Devices))
	anyMeasured := false
	for i, name := range key.Devices {
		m, ok := byDevice[name]
		if !ok || m.GPU < 0 {
			s.calibrationSkip(id, name+" could not be mapped to a Windows adapter")
			return
		}
		g, ok := gpuByIndex(gpus, m.GPU)
		if !ok {
			s.calibrationSkip(id, "mapped GPU disappeared before measurement")
			return
		}
		for _, u := range usage {
			if u.PID == pids[id][0] && strings.EqualFold(u.LUID, g.LUID) {
				measured[i] += u.UsedMiB
			}
		}
		anyMeasured = anyMeasured || measured[i] > 0
	}
	if !anyMeasured {
		s.calibrationSkip(id, "llama-server has no dedicated VRAM in the sample")
		return
	}

	c := lanes.Parse(lanes.Expand(target.Cmd, target.ID, target.Macros, global))
	split, _ := calibrationSplit(c.TensorSplit)
	kvk, kvv := effectiveKV(c.KV, c.KVV)
	est, err := estimator.Estimate(estimator.Request{Model: c.Model, MMProj: c.MMProj, Ctx: c.Ctx,
		KVTypeK: kvk, KVTypeV: kvv, FlashAttn: c.FlashAttn != "off", Split: split})
	if err != nil || len(est.PerGPUMiB) != len(measured) {
		s.calibrationSkip(id, "estimator could not reproduce the command line")
		return
	}
	if c.CPUMoE > 0 {
		_, perLayer, expertErr := estimator.ExpertLayers(c.Model)
		if expertErr != nil || perLayer == 0 {
			s.calibrationSkip(id, "could not reproduce CPU expert layers")
			return
		}
		for i := range est.PerGPUMiB {
			removed := c.CPUMoE * perLayer
			if len(split) > 1 && i < len(split) {
				removed = removed * split[i] / max(sum(split), 1)
			} else if len(est.PerGPUMiB) > 1 {
				// No explicit split: share the CPU layers' saving across the GPUs
				// rather than taking all of it off each one.
				removed /= len(est.PerGPUMiB)
			}
			est.PerGPUMiB[i] = max(est.PerGPUMiB[i]-removed, 0)
		}
	}
	s.mu.Lock()
	stillReady = s.ready[id].Equal(readyAt)
	s.mu.Unlock()
	if !stillReady {
		s.calibrationSkip(id, "model stopped before the sample could be saved")
		return
	}
	rec := calibration.Record{Model: key.Model, Build: key.Build, Version: library.VersionOf(key.Build), Backend: key.Backend, Devices: key.Devices, DeviceIdentities: key.DeviceIdentities,
		Split: key.Split, Ctx: key.Ctx, KVK: key.KVK, KVV: key.KVV, FlashAttn: key.FlashAttn, CPUMoE: key.CPUMoE,
		EstimatedMiB: est.PerGPUMiB, MeasuredMiB: measured, At: time.Now().UTC()}
	if err := s.cal.Record(rec); err != nil {
		s.calibrationSkip(id, "could not save sample: "+err.Error())
		return
	}
	logEvent(id, logstore.Info, "Measured VRAM for %s: %s estimate, %s measured", id,
		formatMiB(est.PerGPUMiB), formatMiB(measured))
}

// calibrationServers uses the service's process view when the service owns
// llama-swap. A user-session process scan cannot read service-owned command
// lines; desktop mode keeps the existing descendant scan.
func (s *LanesService) calibrationServers(ctx context.Context, llamaSwapPID int) (map[int]lanes.Cmd, error) {
	if s.sup != nil {
		if remote := s.sup.deviceClient(); remote != nil {
			processes, err := remote.LlamaServerProcesses(ctx)
			if err != nil {
				return nil, err
			}
			servers := map[int]lanes.Cmd{}
			for _, process := range processes {
				if cmd := lanes.Parse(process.CommandLine); cmd.LlamaServer {
					servers[process.PID] = cmd
				}
			}
			return servers, nil
		}
	}

	all, err := procs.Snapshot()
	if err != nil {
		return nil, err
	}
	// Read each of llama-swap's child command lines once, not once per model.
	servers := map[int]lanes.Cmd{}
	for pid := range all {
		if !procs.IsDescendant(all, pid, llamaSwapPID) {
			continue
		}
		if cmd := lanes.Parse(procs.CommandLine(pid)); cmd.LlamaServer {
			servers[pid] = cmd
		}
	}
	return servers, nil
}

func (s *LanesService) calibrationSkip(id, reason string) {
	logEvent(id, logstore.Debug, "VRAM calibration skipped: %s", reason)
}

func samePath(a, b string) bool {
	return a != "" && b != "" && strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
}

func gpuByIndex(gpus []gpu.GPU, index int) (gpu.GPU, bool) {
	for _, g := range gpus {
		if g.Index == index {
			return g, true
		}
	}
	return gpu.GPU{}, false
}

func formatMiB(values []int) string {
	total := 0
	for _, n := range values {
		total += n
	}
	return fmt.Sprintf("%.1f GiB", float64(total)/1024)
}
