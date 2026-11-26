//go:build windows

package service

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/packstring/packstring/internal/devices"
	"github.com/packstring/packstring/internal/supervisor"
)

type runtime struct {
	mu     sync.Mutex
	op     sync.Mutex // serializes control operations from multiple pipe clients
	cfg    Config
	sup    *supervisor.Supervisor
	pipe   *pipeServer
	closed bool
}

func newRuntime(cfg Config) (*runtime, error) {
	if err := validateConfig(cfg); err != nil {
		return nil, err
	}
	r := &runtime{cfg: cfg}
	r.sup = r.makeSupervisor(cfg)
	r.pipe = newPipeServer(cfg.UserSID, r.handle)
	return r, nil
}

func (r *runtime) makeSupervisor(cfg Config) *supervisor.Supervisor {
	s := supervisor.New(supervisor.Options{Binary: cfg.Binary, Config: cfg.Config, Listen: cfg.Listen, WatchConfig: true})
	s.OnChange(func(st supervisor.Status) {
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
	s, p := r.sup, r.pipe
	r.mu.Unlock()
	p.Close()
	_ = s.Stop(context.Background())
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
	case ActionReload:
		if req.Config == nil {
			err = errors.New("reload has no configuration")
		} else {
			err = r.reload(ctx, *req.Config)
		}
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
	r.mu.Unlock()
	if wasRunning {
		return next.Start(ctx)
	}
	return nil
}
