//go:build windows

package service

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"time"

	"github.com/packstring/packstring/internal/devices"
	"github.com/packstring/packstring/internal/langateway"
	"github.com/packstring/packstring/internal/supervisor"
)

const gatewayHitsKept = 500

type runtime struct {
	mu           sync.Mutex
	op           sync.Mutex // serializes control operations from multiple pipe clients
	cfg          Config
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
	r := &runtime{cfg: cfg, logs: logs}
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
			go r.restartAfterCrash(s)
		}
	})
	return s
}

func (r *runtime) Start(ctx context.Context) error {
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

func (r *runtime) Serve(context.Context) error { return r.pipe.Serve() }

func (r *runtime) Close() {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	r.closed = true
	s, p, g := r.sup, r.pipe, r.gateway
	r.mu.Unlock()
	p.Close()
	if g != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = g.Close(ctx)
		cancel()
	}
	_ = s.Stop(context.Background())
	r.logs.close()
}

func (r *runtime) restartAfterCrash(s *supervisor.Supervisor) {
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	<-timer.C
	r.op.Lock()
	defer r.op.Unlock()
	r.mu.Lock()
	if r.closed || r.sup != s {
		r.mu.Unlock()
		return
	}
	r.mu.Unlock()
	_ = s.Start(context.Background())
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
		r.mu.Unlock()
		resp.Status = &st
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
	case ActionGateway:
		if req.Gateway != nil {
			err = r.applyGateway(*req.Gateway)
		}
		st := r.gatewayStatus()
		resp.Gateway = &st
	case ActionListDevices:
		if err = validateDeviceRequest(req.Binary); err == nil {
			resp.DeviceOutput, err = devices.ListOutput(ctx, req.Binary, req.Env)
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
	r.mu.Lock()
	s := r.sup
	r.mu.Unlock()
	return s.Stop(ctx)
}

func (r *runtime) restart(ctx context.Context) error {
	r.op.Lock()
	defer r.op.Unlock()
	r.mu.Lock()
	s := r.sup
	r.mu.Unlock()
	return s.Restart(ctx)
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
	if err := saveConfig(cfg); err != nil {
		return err
	}
	if err := old.Close(ctx); err != nil {
		return err
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return errors.New("service is stopping")
	}
	r.mu.Unlock()
	next := r.makeSupervisor(cfg)
	r.mu.Lock()
	r.cfg, r.sup = cfg, next
	gatewayCfg := r.gatewayCfg
	r.mu.Unlock()
	if gatewayCfg.Enabled {
		if err := r.restartGateway(gatewayCfg); err != nil {
			return err
		}
	}
	if wasRunning {
		return next.Start(ctx)
	}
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
	g, err := langateway.New(langateway.Config{
		ListenAddress: cfg.Listen,
		Upstream:      "http://" + r.cfg.Listen,
		KeyHashes:     cfg.KeyHashes,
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
	status.Hits = append([]GatewayHit(nil), r.gatewayHits...)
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
