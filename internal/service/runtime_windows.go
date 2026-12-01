//go:build windows

package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/packstring/packstring/internal/adminapi"
	"github.com/packstring/packstring/internal/configstore"
	"github.com/packstring/packstring/internal/devices"
	"github.com/packstring/packstring/internal/gpu"
	"github.com/packstring/packstring/internal/hostagent"
	"github.com/packstring/packstring/internal/hostapi"
	"github.com/packstring/packstring/internal/langateway"
	"github.com/packstring/packstring/internal/logstore"
	"github.com/packstring/packstring/internal/power"
	"github.com/packstring/packstring/internal/supervisor"
)

const gatewayHitsKept = 500

type runtime struct {
	mu           sync.Mutex
	op           sync.Mutex // serializes control operations from multiple pipe clients
	cfg          Config
	version      string
	sup          *supervisor.Supervisor
	pipe         *pipeServer
	logs         *lineCapture
	closed       bool
	logMu        sync.Mutex
	lastLogState supervisor.State
	gateway      *langateway.Gateway
	gatewayCfg   GatewayConfig
	gatewayErr   error
	gatewayHits  []GatewayHit

	restoreMu          sync.Mutex
	remembered         []string
	active             map[string]string
	restore            RestoreState
	crashes            []time.Time
	restoring          bool
	preserveRemembered bool
	restoreGeneration  uint64
	pollCancel         context.CancelFunc
	pollWG             sync.WaitGroup
	restoreRun         sync.Mutex
	restoreCancel      context.CancelFunc
	persistMu          sync.Mutex
	rememberedVersion  uint64
	admin              *adminapi.Authority
	adminAgent         *hostagent.Agent
	adminServer        *adminapi.Server
	adminError         error
	power              *power.Manager
	powerCancel        context.CancelFunc
	powerWG            sync.WaitGroup
	gaming             bool
	gamingModels       []string
	gamingChanging     bool
	gamingRestoring    bool
	gamingMessage      string
}

func newRuntime(cfg Config) (*runtime, error) {
	if err := validateConfig(cfg); err != nil {
		return nil, err
	}
	dir, err := dataDir()
	if err != nil {
		return nil, err
	}
	logs, err := newLineCapture(filepath.Join(dir, "logs"), defaultServiceLogFileBytes)
	if err != nil {
		return nil, fmt.Errorf("open service log: %w", err)
	}
	version, _ := supervisor.Version(cfg.Binary)
	recordPath := filepath.Join(dir, "power-record.json")
	records, recordErr := power.OpenAppliedStore(recordPath)
	if recordErr != nil {
		logs.close()
		return nil, fmt.Errorf("open power recovery record: %w", recordErr)
	}
	powerManager := power.NewManager(power.NewDefault(), records)
	powerManager.SetAutomatic(cfg.PowerProfilesEnabled)
	if recoverErr := powerManager.Recover(); recoverErr != nil {
		logs.add("packstring", "warn", "could not restore power limits left by a previous run: "+recoverErr.Error(), time.Now())
	}
	r := &runtime{cfg: cfg, version: version, logs: logs, active: map[string]string{}, restore: RestoreState{State: RestoreIdle}, power: powerManager}
	if authority, authorityErr := adminapi.NewAuthority(dir); authorityErr != nil {
		r.adminError = authorityErr
		r.logs.add("packstring", "error", "admin API unavailable: "+authorityErr.Error(), time.Now())
	} else {
		r.admin = authority
		authority.SetErrorLog(func(path string, err error) {
			r.logs.add("packstring", "error", "admin API "+path+": "+err.Error(), time.Now())
		})
		r.adminAgent, err = hostagent.New(hostagent.Options{
			HostIDPath: filepath.Join(dir, "host-id"), AgentVersion: AppVersion, ConfigPath: cfg.Config,
			InferenceBaseURL: "http://" + cfg.Listen + "/v1", Supervisor: r, GPU: gpu.Windows{},
			Running: r.runningState, Gateway: r.gatewayState, LogEntries: r.adminLogs,
		})
		if err != nil {
			r.adminError = err
			r.logs.add("packstring", "error", "admin API unavailable: "+err.Error(), time.Now())
		}
	}
	if path, err := rememberedModelsPath(); err == nil {
		if saved, loadErr := LoadRememberedModels(path); loadErr != nil {
			r.restore = RestoreState{State: RestoreFailed, Message: loadErr.Error()}
		} else {
			r.remembered = saved
		}
	}
	if path, err := gamingStatePath(); err == nil {
		if saved, loadErr := loadGamingState(path); loadErr != nil {
			r.gamingMessage = "couldn't read Gaming mode state: " + loadErr.Error()
		} else {
			r.gaming, r.gamingModels, r.gamingChanging = saved.Enabled, append([]string(nil), saved.Models...), saved.Enabled
		}
	}
	r.sup = r.makeSupervisor(cfg)
	r.pipe = newPipeServer(cfg.UserSID, r.handle)
	if gatewayCfg, err := loadGatewayConfig(); err == nil {
		r.gatewayCfg = gatewayCfg
		if gatewayCfg.Enabled {
			if err := r.startGateway(gatewayCfg); err != nil {
				r.gatewayErr = err
				// At boot the service can start before the network has the
				// LAN address, so binding fails; keep trying.
				go r.retryGateway()
			}
		}
	} else {
		r.gatewayErr = fmt.Errorf("read LAN gateway settings: %w", err)
	}
	return r, nil
}

// retryGateway retries a failed start every 10 s for up to 10 minutes, until
// it runs, the service stops, or the GUI applies new settings.
func (r *runtime) retryGateway() {
	for i := 0; i < 60; i++ {
		time.Sleep(10 * time.Second)
		r.op.Lock()
		r.mu.Lock()
		cfg, done := r.gatewayCfg, r.closed || r.gateway != nil || !r.gatewayCfg.Enabled
		r.mu.Unlock()
		if done {
			r.op.Unlock()
			return
		}
		err := r.applyGatewayLocked(cfg)
		r.op.Unlock()
		if err == nil {
			return
		}
	}
}

func (r *runtime) makeSupervisor(cfg Config) *supervisor.Supervisor {
	s := supervisor.New(supervisor.Options{
		Binary: cfg.Binary, Config: cfg.Config, Listen: cfg.Listen, WatchConfig: true,
		OnLine: func(line string) { r.logs.add("proxy", "", line, time.Now()) },
	})
	s.OnChange(func(st supervisor.Status) {
		r.logSupervisor(st)
		if st.State == supervisor.Crashed {
			r.noteCrash()
			r.beginRestore()
			go r.restartAfterCrash(s)
		}
	})
	return s
}

func (r *runtime) Start(ctx context.Context) error {
	if err := r.startSupervisor(ctx); err != nil {
		return err
	}
	r.startPolling(ctx)
	return nil
}

// startInitial is separate from a user-requested Start: only the service
// process's first start is a cold start and may restore persisted models.
func (r *runtime) startInitial(ctx context.Context) error {
	if err := r.startSupervisor(ctx); err != nil {
		return err
	}
	if !r.isGaming() {
		r.restoreModels(ctx, true, false)
	} else {
		r.restoreMu.Lock()
		ids := append([]string(nil), r.gamingModels...)
		r.gamingMessage = "Gaming mode is on. Direct llama-swap clients are not held; use Packstring's LAN gateway."
		r.restoreMu.Unlock()
		go r.unloadGaming(ids)
	}
	r.startPolling(ctx)
	return nil
}

func (r *runtime) startSupervisor(ctx context.Context) error {
	r.op.Lock()
	defer r.op.Unlock()
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return errors.New("service is stopping")
	}
	s := r.sup
	r.mu.Unlock()
	return s.Start(ctx)
}

func (r *runtime) Serve(context.Context) error {
	r.startAdmin()
	r.startPowerWatchdog()
	return r.pipe.Serve()
}

func (r *runtime) startPowerWatchdog() {
	r.mu.Lock()
	if r.power == nil || r.powerCancel != nil || r.closed {
		r.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	r.powerCancel = cancel
	r.powerWG.Add(1)
	r.mu.Unlock()
	go func() {
		defer r.powerWG.Done()
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := r.power.Watchdog(); err != nil {
					r.logs.add("packstring", "warn", "power watchdog: "+err.Error(), time.Now())
				}
			}
		}
	}()
}

func (r *runtime) Close() {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	r.closed = true
	s, p, g, adminServer := r.sup, r.pipe, r.gateway, r.adminServer
	r.mu.Unlock()
	r.restoreMu.Lock()
	r.restoreGeneration++
	r.restoreMu.Unlock()
	r.mu.Lock()
	if r.powerCancel != nil {
		r.powerCancel()
		r.powerCancel = nil
	}
	r.mu.Unlock()
	r.powerWG.Wait()
	p.Close()
	if adminServer != nil {
		_ = adminServer.HTTP.Close()
	}
	r.stopPolling()
	r.cancelRestore()
	if g != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = g.Close(ctx)
		cancel()
	}
	_ = s.Stop(context.Background())
	if r.power != nil {
		if err := r.power.RestoreAll(); err != nil {
			r.logs.add("packstring", "error", "could not restore stock GPU power limits: "+err.Error(), time.Now())
		}
	}
	r.logs.close()
}

func (r *runtime) Status() supervisor.Status {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.sup == nil {
		return supervisor.Status{State: supervisor.Stopped}
	}
	return r.sup.Status()
}

func (r *runtime) runningState() map[string]string {
	r.restoreMu.Lock()
	defer r.restoreMu.Unlock()
	out := make(map[string]string, len(r.active))
	for id, state := range r.active {
		out[id] = state
	}
	return out
}

func (r *runtime) gatewayState() (hostapi.HealthState, string) {
	status := r.gatewayStatus()
	if status.Error != "" {
		return hostapi.StateFailed, status.Error
	}
	if status.Running {
		return hostapi.StateHealthy, ""
	}
	return hostapi.StateStopped, ""
}

func (r *runtime) adminLogs() ([]hostapi.LogEntry, error) {
	lines := r.logs.since(0)
	out := make([]hostapi.LogEntry, 0, len(lines))
	for _, line := range lines {
		out = append(out, hostapi.LogEntry{Time: line.Time, Source: line.Source, Level: line.Level,
			Text: logstore.RedactCommandLine(logstore.Redact(line.Text))})
	}
	return out, nil
}

func (r *runtime) restartAfterCrash(s *supervisor.Supervisor) {
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	<-timer.C
	r.op.Lock()
	r.mu.Lock()
	if r.closed || r.sup != s {
		r.mu.Unlock()
		r.op.Unlock()
		return
	}
	r.mu.Unlock()
	if err := s.Start(context.Background()); err != nil {
		r.op.Unlock()
		r.setRestore(RestoreState{State: RestoreFailed, Message: "llama-swap restart failed: " + err.Error()})
		return
	}
	r.op.Unlock()
	r.restoreModels(context.Background(), false, true)
	r.mu.Lock()
	stillRunning := !r.closed && r.sup == s && s.Status().State == supervisor.Running
	r.mu.Unlock()
	if stillRunning {
		r.startPolling(context.Background())
	}
}

func (r *runtime) handle(req Request) Response {
	resp := Response{Version: ProtocolVersion, ID: req.ID, OK: true}
	ctx := context.Background()
	var err error
	switch req.Action {
	case ActionStart:
		err = r.Start(ctx)
	case ActionStop:
		err = r.stop(ctx)
	case ActionRestart:
		err = r.restart(ctx)
	case ActionStatus:
		r.mu.Lock()
		st := r.sup.Status()
		binary, version := r.cfg.Binary, r.version
		r.mu.Unlock()
		resp.Status = &st
		resp.Binary = binary
		resp.ServiceVersion = version
		resp.PackstringVersion = AppVersion
		r.addRestoreResponse(&resp)
	case ActionLogs:
		r.mu.Lock()
		resp.Logs = r.sup.Logs(req.Lines)
		r.mu.Unlock()
	case ActionLinesSince:
		seq := int64(req.Lines)
		if req.Lines < 0 {
			seq = 0
		}
		all := r.logs.since(seq)
		resp.Lines = responseLines(all)
		if len(resp.Lines) > 0 {
			resp.NextSeq = resp.Lines[len(resp.Lines)-1].Seq
		} else if len(all) == 0 {
			resp.NextSeq = r.logs.next()
		} else {
			resp.NextSeq = seq
		}
	case ActionReload:
		if req.Config == nil {
			err = errors.New("reload has no configuration")
		} else {
			err = r.reload(ctx, *req.Config)
		}
	case ActionSyncRunning:
		err = r.syncRunning(ctx)
	case ActionGateway:
		if req.Gateway != nil {
			err = r.applyGateway(*req.Gateway)
		}
		st := r.gatewayStatus()
		resp.Gateway = &st
	case ActionGaming:
		if req.Gaming != nil {
			err = r.setGaming(req.Gaming.Enabled)
		}
		st := r.gatewayStatus()
		resp.Gateway = &st
	case ActionListDevices:
		if err = validateDeviceRequest(req.Binary); err == nil {
			resp.DeviceOutput, err = devices.ListOutput(ctx, req.Binary, req.Env)
		}
	case ActionListProcesses:
		r.mu.Lock()
		pid := r.sup.Status().PID
		r.mu.Unlock()
		resp.Processes, err = listOwnedLlamaServers(pid)
	case ActionAdminEnroll:
		if r.admin == nil {
			err = errors.New("admin API is unavailable")
			break
		}
		var enrollment adminapi.Enrollment
		enrollment, err = r.admin.Enroll(req.AdminLabel, req.AdminCSR, req.AdminPublicKey)
		if err == nil {
			resp.AdminCertificate = enrollment.Certificate
			resp.AdminCACertificate = enrollment.CACertificate
			resp.AdminFingerprint = enrollment.Fingerprint
			resp.AdminDevice = &enrollment.Device
			r.mu.Lock()
			resp.AdminListen = r.cfg.AdminListen
			r.mu.Unlock()
		}
	case ActionAdminDevices:
		if r.admin == nil {
			err = errors.New("admin API is unavailable")
		} else {
			resp.AdminDevices = r.admin.Devices()
		}
	case ActionAdminRevoke:
		if r.admin == nil {
			err = errors.New("admin API is unavailable")
		} else {
			err = r.admin.Revoke(req.AdminDeviceID)
		}
	case ActionPowerStatus:
		if r.power == nil {
			err = errors.New("power control is unavailable")
		} else {
			var snapshot power.Snapshot
			snapshot, err = r.power.Snapshot()
			resp.PowerSnapshot = &snapshot
		}
	case ActionPowerSet:
		if req.PowerRequest == nil {
			err = errors.New("power request is missing")
		} else if r.power == nil {
			err = errors.New("power control is unavailable")
		} else {
			var device power.Device
			device, err = r.power.Apply(*req.PowerRequest)
			resp.PowerDevice = &device
		}
	case ActionPowerRestore:
		if r.power == nil {
			err = errors.New("power control is unavailable")
		} else if req.PowerIdentity.Name == "" {
			err = errors.New("power identity is missing")
		} else {
			err = r.power.Restore(req.PowerIdentity)
		}
	case ActionPowerEnergy:
		if r.power == nil {
			err = errors.New("power control is unavailable")
		} else if req.PowerIdentity.Name == "" {
			err = errors.New("power identity is missing")
		} else {
			resp.PowerEnergyMiliJ, err = r.power.Energy(req.PowerIdentity)
		}
	case ActionPowerAutomatic:
		if r.power == nil || req.PowerAutomatic == nil {
			err = errors.New("power automatic setting is unavailable")
		} else {
			r.power.SetAutomatic(*req.PowerAutomatic)
			if !*req.PowerAutomatic {
				err = r.power.RestoreAll()
			}
		}
	default:
		err = fmt.Errorf("unknown service action %q", req.Action)
	}
	if err != nil {
		resp.OK = false
		resp.Error = err.Error()
	}
	return resp
}

// logSupervisor keeps service lifecycle events in the same journal as proxy
// output, including the automatic restart after a llama-swap crash.
func (r *runtime) logSupervisor(st supervisor.Status) {
	r.logMu.Lock()
	previous := r.lastLogState
	if st.State == previous {
		r.logMu.Unlock()
		return
	}
	r.lastLogState = st.State
	r.logMu.Unlock()

	text, level := "", "info"
	switch st.State {
	case supervisor.Starting:
		if previous == supervisor.Crashed {
			text = "llama-swap restarted"
		} else {
			text = "llama-swap starting"
		}
	case supervisor.Running:
		text = fmt.Sprintf("llama-swap started (pid %d, %s)", st.PID, st.URL)
	case supervisor.Stopped:
		text = "llama-swap stopped"
	case supervisor.Crashed:
		level = "error"
		text = fmt.Sprintf("llama-swap exited with code %d: %s", st.ExitCode, st.Error)
	}
	if text != "" {
		r.logs.add("packstring", level, text, time.Now())
	}
}

func (r *runtime) stop(ctx context.Context) error {
	r.op.Lock()
	defer r.op.Unlock()
	r.cancelRestore()
	r.stopPolling()
	r.mu.Lock()
	s := r.sup
	r.mu.Unlock()
	err := s.Stop(ctx)
	r.clearRemembered()
	return err
}

func (r *runtime) restart(ctx context.Context) error {
	r.op.Lock()
	defer r.op.Unlock()
	r.cancelRestore()
	r.stopPolling()
	r.mu.Lock()
	s := r.sup
	r.mu.Unlock()
	r.clearRemembered()
	err := s.Restart(ctx)
	if err == nil {
		r.startPolling(ctx)
	}
	return err
}

func (r *runtime) reload(ctx context.Context, cfg Config) error {
	r.op.Lock()
	defer r.op.Unlock()
	r.mu.Lock()
	current := r.cfg
	r.mu.Unlock()
	// The pipe is reachable by any process of the installing user, but the
	// service runs with more rights: it must never let the pipe choose what
	// it executes. Changing llama-swap.exe or config.yaml's location (or the
	// owning user) takes an elevated reinstall; only the listen address can be
	// changed here.
	if err := checkReload(current, &cfg); err != nil {
		return err
	}
	if err := validateConfig(cfg); err != nil {
		return err
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return errors.New("service is stopping")
	}
	old := r.sup
	wasRunning := old.Status().State == supervisor.Running || old.Status().State == supervisor.Starting
	r.mu.Unlock()
	if wasRunning {
		// Capture before the config write can make llama-swap reload and empty
		// /running. The GUI will restore this reviewed set after the reload.
		r.pollOnce(ctx)
	}
	if err := saveConfig(cfg); err != nil {
		return err
	}
	r.cancelRestore()
	r.restoreMu.Lock()
	r.preserveRemembered = true
	r.restoreMu.Unlock()
	if err := old.Close(ctx); err != nil {
		r.restoreMu.Lock()
		r.preserveRemembered = false
		r.restoreMu.Unlock()
		return err
	}
	r.filterRemembered(cfg.Config)
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return errors.New("service is stopping")
	}
	r.mu.Unlock()
	next := r.makeSupervisor(cfg)
	r.mu.Lock()
	r.cfg, r.sup = cfg, next
	if r.power != nil {
		r.power.SetAutomatic(cfg.PowerProfilesEnabled)
	}
	gatewayCfg := r.gatewayCfg
	r.mu.Unlock()
	if gatewayCfg.Enabled {
		if err := r.restartGateway(gatewayCfg); err != nil {
			return err
		}
	}
	if wasRunning {
		if err := next.Start(ctx); err != nil {
			return err
		}
		r.startPolling(ctx)
	}
	return nil
}

func (r *runtime) addRestoreResponse(resp *Response) {
	r.restoreMu.Lock()
	defer r.restoreMu.Unlock()
	resp.RestoreState = r.restore.State
	resp.RestoreMessage = r.restore.Message
	resp.RestoreCount = r.restore.Count
}

func (r *runtime) setRestore(st RestoreState) {
	r.restoreMu.Lock()
	r.restore = st
	r.restoreMu.Unlock()
}

func (r *runtime) beginRestore() {
	r.restoreMu.Lock()
	r.restoreGeneration++
	r.restoring = true
	r.restore = RestoreState{State: RestoreRestoring, Message: "waiting for llama-swap to become healthy"}
	r.restoreMu.Unlock()
}

func (r *runtime) noteCrash() {
	now := time.Now()
	r.restoreMu.Lock()
	cutoff := now.Add(-defaultCrashWindow)
	kept := r.crashes[:0]
	for _, at := range r.crashes {
		if !at.Before(cutoff) {
			kept = append(kept, at)
		}
	}
	r.crashes = append(kept, now)
	r.restoreMu.Unlock()
}

func (r *runtime) startPolling(parent context.Context) {
	r.restoreMu.Lock()
	if r.pollCancel != nil {
		r.restoreMu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(parent)
	r.pollCancel = cancel
	r.pollWG.Add(1)
	r.restoreMu.Unlock()
	go func() {
		defer r.pollWG.Done()
		tick := time.NewTicker(3 * time.Second)
		defer tick.Stop()
		r.pollOnce(ctx)
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				r.pollOnce(ctx)
			}
		}
	}()
}

// stopPolling ends the /running poll and waits for it. The poll takes only
// mu and restoreMu, so callers may hold op.
func (r *runtime) stopPolling() {
	r.restoreMu.Lock()
	cancel := r.pollCancel
	r.pollCancel = nil
	r.restoreMu.Unlock()
	if cancel != nil {
		cancel()
		r.pollWG.Wait()
	}
}

func (r *runtime) pollOnce(ctx context.Context) {
	_ = r.syncRunning(ctx)
}

func (r *runtime) syncRunning(ctx context.Context) error {
	r.mu.Lock()
	st := r.sup.Status()
	r.mu.Unlock()
	if st.State != supervisor.Running {
		return errors.New("llama-swap isn't running")
	}
	ids, err := r.running(ctx, st.URL)
	if err != nil {
		return err
	}
	r.observeRunning(ids)
	return nil
}

func (r *runtime) running(ctx context.Context, base string) ([]string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/running", nil)
	if err != nil {
		return nil, err
	}
	requestCtx, cancel := context.WithTimeout(req.Context(), 3*time.Second)
	defer cancel()
	req = req.WithContext(requestCtx)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("llama-swap /running: %s", resp.Status)
	}
	var body struct {
		Running []struct {
			Model string `json:"model"`
			State string `json:"state"`
		} `json:"running"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(body.Running))
	for _, model := range body.Running {
		if model.Model != "" && (model.State == "ready" || model.State == "starting") {
			ids = append(ids, model.Model)
		}
	}
	return ids, nil
}

func (r *runtime) observeRunning(ids []string) {
	r.restoreMu.Lock()
	r.active = make(map[string]string, len(ids))
	for _, id := range ids {
		r.active[id] = "ready"
	}
	if r.restoring || (r.preserveRemembered && len(ids) == 0) {
		r.restoreMu.Unlock()
		return
	}
	r.preserveRemembered = false
	old := append([]string(nil), r.remembered...)
	current := map[string]bool{}
	for _, id := range ids {
		current[id] = true
	}
	ordered := make([]string, 0, len(ids))
	for _, id := range old {
		if current[id] {
			ordered = append(ordered, id)
			delete(current, id)
		}
	}
	for _, id := range ids {
		if current[id] {
			ordered = append(ordered, id)
			delete(current, id)
		}
	}
	// The poll runs every few seconds; only touch running.json on a change.
	if slices.Equal(old, ordered) {
		r.restoreMu.Unlock()
		return
	}
	r.remembered = ordered
	r.rememberedVersion++
	version := r.rememberedVersion
	r.restoreMu.Unlock()
	r.persistRemembered(ordered, version)
}

func (r *runtime) clearRemembered() {
	r.cancelRestore()
	r.restoreMu.Lock()
	r.remembered = nil
	r.active = map[string]string{}
	r.preserveRemembered = false
	r.restoring = false
	r.restoreGeneration++
	r.restore = RestoreState{State: RestoreSkipped, Message: "models were not restored after a planned stop"}
	r.rememberedVersion++
	version := r.rememberedVersion
	r.restoreMu.Unlock()
	r.persistRemembered(nil, version)
}

func (r *runtime) filterRemembered(path string) {
	configured, err := r.configuredModels(path)
	if err != nil {
		return
	}
	r.restoreMu.Lock()
	filtered := make([]string, 0, len(r.remembered))
	for _, id := range r.remembered {
		if configured[id] {
			filtered = append(filtered, id)
		}
	}
	r.remembered = filtered
	r.rememberedVersion++
	version := r.rememberedVersion
	r.restoreMu.Unlock()
	r.persistRemembered(filtered, version)
}

func (r *runtime) cancelRestore() {
	r.restoreMu.Lock()
	cancel := r.restoreCancel
	r.restoreMu.Unlock()
	if cancel != nil {
		cancel()
	}
	r.restoreRun.Lock()
	r.restoreRun.Unlock()
}

func (r *runtime) persistRemembered(ids []string, version uint64) {
	r.persistMu.Lock()
	defer r.persistMu.Unlock()
	r.restoreMu.Lock()
	current := r.rememberedVersion
	r.restoreMu.Unlock()
	if version != current {
		return
	}
	path, err := rememberedModelsPath()
	if err != nil {
		return
	}
	if err := SaveRememberedModels(path, ids); err != nil {
		r.setRestore(RestoreState{State: RestoreFailed, Message: "couldn't save remembered models: " + err.Error()})
	}
}

func (r *runtime) restoreModels(ctx context.Context, cold, unexpected bool) {
	r.restoreRun.Lock()
	defer r.restoreRun.Unlock()
	ctx, cancel := context.WithCancel(ctx)
	r.restoreMu.Lock()
	r.restoreCancel = cancel
	generation := r.restoreGeneration
	r.restoreMu.Unlock()
	defer func() {
		cancel()
		r.restoreMu.Lock()
		r.restoreCancel = nil
		r.restoreMu.Unlock()
	}()
	r.restoreMu.Lock()
	remembered := append([]string(nil), r.remembered...)
	crashes := append([]time.Time(nil), r.crashes...)
	r.restoreMu.Unlock()
	if !r.restoreCurrent(generation) {
		return
	}
	cfg := r.config()
	configured, err := r.configuredModels(cfg.Config)
	if err != nil {
		r.finishRestore(generation, RestoreState{State: RestoreFailed, Message: "couldn't read config.yaml for restore: " + err.Error()})
		return
	}
	if !r.restoreCurrent(generation) {
		return
	}
	plan := PlanRestore(RestorePlanInput{
		Remembered: remembered, Configured: configured, RestoreLastModels: cfg.RestoreLastModels,
		ColdStart: cold, UnexpectedExit: unexpected,
		CrashTimes: crashes, Now: time.Now(), CrashLimit: defaultCrashLimit, CrashWindow: defaultCrashWindow,
	})
	if !plan.Allowed {
		state := RestoreSkipped
		if unexpected && CrashLoopBlocked(crashes, time.Now(), defaultCrashLimit, defaultCrashWindow) {
			state = RestoreBlocked
		}
		if !cfg.RestoreLastModels {
			r.restoreMu.Lock()
			r.preserveRemembered = true
			r.restoreMu.Unlock()
		}
		r.finishRestore(generation, RestoreState{State: state, Message: plan.Reason})
		return
	}

	label := "after llama-swap started"
	if unexpected {
		label = "after llama-swap restarted"
	}
	r.setRestore(RestoreState{State: RestoreRestoring, Message: "Restoring remembered models " + label})
	loaded := 0
	var failures []string
	for _, id := range plan.IDs {
		if !r.restoreCurrent(generation) || ctx.Err() != nil {
			return
		}
		if err := r.loadModel(ctx, id); err != nil {
			failures = append(failures, id+": "+err.Error())
			continue
		}
		loaded++
	}
	message := fmt.Sprintf("Restored %d models %s", loaded, label)
	if len(plan.Skipped) > 0 {
		message += fmt.Sprintf("; skipped %d no longer in config.yaml", len(plan.Skipped))
	}
	if len(failures) > 0 {
		message += "; failed: " + failures[0]
		for _, failure := range failures[1:] {
			message += ", " + failure
		}
	}
	if ctx.Err() != nil {
		return
	}
	state := RestoreRestored
	if loaded == 0 && len(failures) > 0 {
		state = RestoreFailed
	}
	r.finishRestore(generation, RestoreState{State: state, Message: message, Count: loaded})
}

func (r *runtime) restoreCurrent(generation uint64) bool {
	r.restoreMu.Lock()
	defer r.restoreMu.Unlock()
	return r.restoreGeneration == generation
}

func (r *runtime) finishRestore(generation uint64, st RestoreState) {
	r.restoreMu.Lock()
	if r.restoreGeneration != generation {
		r.restoreMu.Unlock()
		return
	}
	r.restoring = false
	r.preserveRemembered = st.State == RestoreBlocked || st.State == RestoreSkipped
	r.restore = st
	r.restoreMu.Unlock()
}

func (r *runtime) config() Config {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.cfg
}

func (r *runtime) configuredModels(path string) (map[string]bool, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	models, err := configstore.Models(string(b))
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(models))
	for _, model := range models {
		out[model.ID] = true
	}
	return out, nil
}

func (r *runtime) loadModel(parent context.Context, id string) error {
	r.mu.Lock()
	base := r.sup.Status().URL
	r.mu.Unlock()
	ctx, cancel := context.WithTimeout(parent, 30*time.Minute)
	defer cancel()
	u := base + "/upstream/" + url.PathEscape(id) + "/health"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return fmt.Errorf("llama-swap: %s: %s", resp.Status, string(body))
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	return nil
}

func (r *runtime) applyGateway(cfg GatewayConfig) error {
	r.op.Lock()
	defer r.op.Unlock()
	return r.applyGatewayLocked(cfg)
}

func (r *runtime) applyGatewayLocked(cfg GatewayConfig) error {
	if err := validateGatewayConfig(cfg); err != nil {
		return err
	}
	var next *langateway.Gateway
	if cfg.Enabled {
		var err error
		next, err = r.newGateway(cfg)
		if err != nil {
			return err
		}
	}
	if err := saveGatewayConfig(cfg); err != nil {
		return err
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return errors.New("service is stopping")
	}
	old := r.gateway
	r.gateway = nil
	r.gatewayCfg = cfg
	r.gatewayErr = nil
	r.mu.Unlock()
	if old != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = old.Close(ctx)
		cancel()
	}
	if next != nil {
		if err := next.Start(); err != nil {
			r.mu.Lock()
			r.gatewayErr = fmt.Errorf("start LAN gateway: %w", err)
			r.mu.Unlock()
			return err
		}
		r.mu.Lock()
		r.gateway = next
		r.mu.Unlock()
	}
	return nil
}

func (r *runtime) restartGateway(cfg GatewayConfig) error {
	if !cfg.Enabled {
		return nil
	}
	return r.applyGatewayLocked(cfg)
}

func (r *runtime) newGateway(cfg GatewayConfig) (*langateway.Gateway, error) {
	upstream := "http://" + r.cfg.Listen
	batch := cfg.BatchSwaps
	// Gateway files written before scheduling existed have both new duration
	// fields absent. Preserve the feature's default-on behavior for them.
	if cfg.SwapDwellSeconds == 0 && cfg.QueueTimeoutSeconds == 0 {
		batch = true
	}
	g, err := langateway.New(langateway.Config{
		ListenAddress: cfg.Listen,
		Upstream:      upstream,
		KeyHashes:     cfg.KeyHashes,
		UsagePath:     serviceUsagePath(),
		Gaming:        r.isGaming(),
		Scheduling: &langateway.SchedulerConfig{
			Source:       &langateway.HTTPConfigSource{Upstream: upstream, ConfigPath: r.cfg.Config},
			BatchSwaps:   batch,
			Dwell:        time.Duration(cfg.SwapDwellSeconds) * time.Second,
			QueueTimeout: time.Duration(cfg.QueueTimeoutSeconds) * time.Second,
			Log: func(event langateway.SchedulerEvent) {
				if message := langateway.FormatSchedulerEvent(event); message != "" {
					r.logs.add("packstring", "info", message, time.Now())
				}
			},
		},
		Log: func(entry langateway.RequestLog) {
			if entry.KeyLabel == "" {
				return
			}
			r.mu.Lock()
			r.gatewayHits = append(r.gatewayHits, GatewayHit{ClientIP: entry.ClientIP, Label: entry.KeyLabel, At: time.Now()})
			if len(r.gatewayHits) > gatewayHitsKept {
				r.gatewayHits = append([]GatewayHit(nil), r.gatewayHits[len(r.gatewayHits)-gatewayHitsKept:]...)
			}
			r.mu.Unlock()
		},
	})
	if err != nil {
		return nil, err
	}
	return g, nil
}

func (r *runtime) isGaming() bool {
	r.restoreMu.Lock()
	defer r.restoreMu.Unlock()
	return r.gaming
}

func (r *runtime) setGaming(enabled bool) error {
	r.op.Lock()
	defer r.op.Unlock()
	if enabled {
		if r.isGaming() {
			return nil
		}
		r.mu.Lock()
		running := r.sup.Status().State == supervisor.Running
		r.mu.Unlock()
		if running {
			if err := r.syncRunning(context.Background()); err != nil {
				return err
			}
		}
		r.restoreMu.Lock()
		ids := make([]string, 0, len(r.active))
		seen := map[string]bool{}
		for _, id := range r.remembered {
			if _, ok := r.active[id]; ok && !seen[id] {
				ids = append(ids, id)
				seen[id] = true
			}
		}
		for id := range r.active {
			if !seen[id] {
				ids = append(ids, id)
			}
		}
		ids = NormalizeGamingModels(ids)
		r.gaming, r.gamingModels, r.gamingChanging, r.gamingRestoring = true, ids, true, false
		r.gamingMessage = "Freeing GPUs for Gaming mode. Direct llama-swap clients are not held; use Packstring's LAN gateway."
		r.restoreMu.Unlock()
		if err := r.persistGamingState(); err != nil {
			r.restoreMu.Lock()
			r.gaming, r.gamingChanging = false, false
			r.gamingModels = nil
			r.restoreMu.Unlock()
			return err
		}
		r.setGatewayGaming(true)
		go r.unloadGaming(ids)
		return nil
	}
	r.restoreMu.Lock()
	if !r.gaming || r.gamingRestoring || r.gamingChanging {
		r.restoreMu.Unlock()
		return nil
	}
	ids := append([]string(nil), r.gamingModels...)
	r.gamingRestoring = true
	r.gamingMessage = "Restoring models"
	r.restoreMu.Unlock()
	go r.restoreGaming(ids)
	return nil
}

func (r *runtime) setGatewayGaming(enabled bool) {
	r.mu.Lock()
	g := r.gateway
	r.mu.Unlock()
	if g != nil {
		g.SetGaming(enabled)
	}
}

func (r *runtime) unloadGaming(ids []string) {
	var failed string
	for _, id := range ids {
		if err := r.unloadModel(context.Background(), id); err != nil && failed == "" {
			failed = id + ": " + err.Error()
		}
	}
	r.restoreMu.Lock()
	if failed == "" {
		r.gamingMessage = "Gaming mode is on. Direct llama-swap clients are not held; use Packstring's LAN gateway."
		r.gamingChanging = false
	} else {
		r.gamingMessage = "Gaming mode is on; unload failed: " + failed
		r.gamingChanging = false
	}
	r.restoreMu.Unlock()
}

func (r *runtime) restoreGaming(ids []string) {
	// Try every model, then end Gaming mode either way so the hold lifts.
	var failed []string
	for _, id := range ids {
		if err := r.loadModel(context.Background(), id); err != nil {
			failed = append(failed, id+": "+err.Error())
		}
	}
	message := "Models restored"
	if len(failed) > 0 {
		message = "Gaming mode is off, but some models did not come back: " + strings.Join(failed, "; ")
	}
	r.restoreMu.Lock()
	r.gaming, r.gamingChanging, r.gamingRestoring, r.gamingModels = false, false, false, nil
	r.gamingMessage = message
	r.restoreMu.Unlock()
	if err := r.persistGamingState(); err != nil {
		r.restoreMu.Lock()
		r.gamingMessage = message + ". The Gaming mode state could not be saved: " + err.Error()
		r.restoreMu.Unlock()
	}
	r.setGatewayGaming(false)
}

func (r *runtime) unloadModel(parent context.Context, id string) error {
	r.mu.Lock()
	base := r.sup.Status().URL
	r.mu.Unlock()
	ctx, cancel := context.WithTimeout(parent, 2*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/models/unload/"+url.PathEscape(id), nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return fmt.Errorf("llama-swap: %s: %s", resp.Status, string(body))
	}
	return nil
}

func (r *runtime) persistGamingState() error {
	path, err := gamingStatePath()
	if err != nil {
		return err
	}
	r.restoreMu.Lock()
	state := GamingState{Enabled: r.gaming, Models: append([]string(nil), r.gamingModels...)}
	r.restoreMu.Unlock()
	b, err := EncodeGamingState(state)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	if err := replaceFile(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func loadGamingState(path string) (GamingState, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return GamingState{}, nil
	}
	if err != nil {
		return GamingState{}, err
	}
	return DecodeGamingState(b)
}

func (r *runtime) startGateway(cfg GatewayConfig) error {
	if err := validateGatewayConfig(cfg); err != nil {
		return err
	}
	g, err := r.newGateway(cfg)
	if err != nil {
		return err
	}
	if err := g.Start(); err != nil {
		return fmt.Errorf("start LAN gateway: %w", err)
	}
	r.gateway = g
	return nil
}

func (r *runtime) gatewayStatus() GatewayStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	status := GatewayStatus{Error: errorText(r.gatewayErr)}
	if r.gatewayCfg.Enabled {
		status.URL = gatewayURL(r.gatewayCfg.Listen)
	}
	if r.gateway != nil {
		status.Running = true
	}
	if r.gateway != nil {
		status.Queue = r.gateway.Queue()
	}
	status.Hits = append([]GatewayHit(nil), r.gatewayHits...)
	if r.gateway != nil {
		status.Usage = r.gateway.Usage()
	}
	r.restoreMu.Lock()
	status.Gaming, status.ChangingGaming, status.RestoringGaming = r.gaming, r.gamingChanging, r.gamingRestoring
	status.GamingModels = append([]string(nil), r.gamingModels...)
	status.GamingMessage = r.gamingMessage
	r.restoreMu.Unlock()
	return status
}

func gatewayURL(listen string) string {
	if listen == "" {
		return ""
	}
	return "http://" + listen + "/v1"
}

func errorText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
