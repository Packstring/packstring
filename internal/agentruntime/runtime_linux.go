//go:build linux

// Package agentruntime assembles the headless Linux agent without importing
// Wails or the desktop package.
package agentruntime

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/packstring/packstring/internal/adminapi"
	"github.com/packstring/packstring/internal/admincontrol"
	"github.com/packstring/packstring/internal/gpu"
	"github.com/packstring/packstring/internal/hostagent"
	"github.com/packstring/packstring/internal/hostapi"
	"github.com/packstring/packstring/internal/logstore"
	"github.com/packstring/packstring/internal/power"
	"github.com/packstring/packstring/internal/swapclient"
)

// ContractReport is every snapshot at once, as "status" prints it.
type ContractReport struct {
	Info   hostapi.Info      `json:"info"`
	Health hostapi.Health    `json:"health"`
	GPUs   hostapi.GPUs      `json:"gpus"`
	Lanes  hostapi.Lanes     `json:"lanes"`
	Models hostapi.Models    `json:"models"`
	Logs   hostapi.Logs      `json:"logs"`
	Errors map[string]string `json:"errors,omitempty"`
}

// Contract collects the snapshots, keeping going past failures.
func Contract(agent *hostagent.Agent) ContractReport {
	report := ContractReport{Errors: map[string]string{}}
	var err error
	if report.Info, err = agent.Info(); err != nil {
		report.Errors["info"] = err.Error()
	}
	if report.Health, err = agent.Health(); err != nil {
		report.Errors["health"] = err.Error()
	}
	if report.GPUs, err = agent.GPUs(); err != nil {
		report.Errors["gpus"] = err.Error()
	}
	if report.Lanes, err = agent.Lanes(); err != nil {
		report.Errors["lanes"] = err.Error()
	}
	if report.Models, err = agent.Models(); err != nil {
		report.Errors["models"] = err.Error()
	}
	if report.Logs, err = agent.Logs(); err != nil {
		report.Errors["logs"] = err.Error()
	}
	if len(report.Errors) == 0 {
		report.Errors = nil
	}
	return report
}

func logEvent(logs *logstore.Store, level, text string) {
	logs.Add(logstore.Entry{Time: time.Now(), Source: logstore.Packstring, Level: level, Text: text})
}

const DefaultControlSocket = "/run/packstring-agent/control.sock"

type Config struct {
	LlamaSwapURL    string
	LlamaSwapConfig string
	AdminListen     string
	StateDir        string
	ControlSocket   string
	AgentVersion    string
	// InferenceURL is the OpenAI-compatible base URL LAN clients should use
	// for this host's llama-swap. It must be a literal private IPv4 address
	// assigned to this host; see InferenceStatus.
	InferenceURL string
}

type Runtime struct {
	Agent       *hostagent.Agent
	Authority   *adminapi.Authority
	Admin       *adminapi.Server
	Control     *admincontrol.Server
	Logs        *logstore.Store
	powerCancel context.CancelFunc
	powerWG     sync.WaitGroup
}

func New(cfg Config) (*Runtime, error) {
	agent, logs, control, err := newAgent(cfg)
	if err != nil {
		return nil, err
	}
	if cfg.StateDir == "" {
		cfg.StateDir = "/var/lib/packstring-agent"
	}
	if cfg.AdminListen == "" {
		cfg.AdminListen = adminapi.DefaultListen
	}
	if cfg.ControlSocket == "" {
		cfg.ControlSocket = DefaultControlSocket
	}
	authority, err := adminapi.NewAuthority(filepath.Join(cfg.StateDir, "admin"))
	if err != nil {
		logs.Close()
		return nil, err
	}
	authority.SetErrorLog(func(path string, err error) {
		logEvent(logs, logstore.Error, "admin API "+path+": "+err.Error())
	})
	audit := &adminapi.AuditFile{Path: filepath.Join(cfg.StateDir, "audit.jsonl")}
	authority.SetControl(control, func(record adminapi.AuditRecord) {
		level := logstore.Info
		if record.Result == hostapi.ResultFailed || record.Result == hostapi.ResultRefused {
			level = logstore.Error
		}
		logs.Add(logstore.Entry{Time: record.Time, Source: logstore.Packstring, Model: record.Model, Level: level, Text: record.String()})
		if err := audit.Write(record); err != nil {
			logEvent(logs, logstore.Error, "couldn't write the audit file: "+err.Error())
		}
	})
	adminServer, err := adminapi.Listen(cfg.AdminListen, authority, agent)
	if err != nil {
		logEvent(logs, logstore.Error, "admin API couldn't listen on "+cfg.AdminListen+": "+err.Error())
		logs.Close()
		return nil, err
	}
	controlSocket, err := admincontrol.NewServer(cfg.ControlSocket, authority, os.Getgid())
	if err != nil {
		adminServer.Listener.Close()
		logs.Close()
		return nil, err
	}
	info, err := agent.Info()
	if err != nil {
		adminServer.Listener.Close()
		logs.Close()
		return nil, err
	}
	controlSocket.SetHost(info.HostID, func() (json.RawMessage, error) { return json.Marshal(Contract(agent)) })
	logEvent(logs, logstore.Info, "packstring-agent "+cfg.AgentVersion+" started; admin API on "+cfg.AdminListen)
	if url, note := InferenceStatus(cfg.InferenceURL, hostHolds); url != "" {
		logEvent(logs, logstore.Info, "advertising inference URL "+url)
	} else if cfg.InferenceURL != "" {
		logEvent(logs, logstore.Error, note)
	}
	return &Runtime{Agent: agent, Authority: authority, Admin: adminServer, Control: controlSocket, Logs: logs}, nil
}

// NewAgent builds snapshots without binding either listener.
func NewAgent(cfg Config) (*hostagent.Agent, *logstore.Store, error) {
	agent, logs, _, err := newAgent(cfg)
	return agent, logs, err
}

// newAgent also returns the llama-swap controller the admin API's model
// actions use; its load errors feed the Models snapshot.
func newAgent(cfg Config) (*hostagent.Agent, *logstore.Store, *swapclient.Controller, error) {
	if cfg.LlamaSwapURL == "" {
		cfg.LlamaSwapURL = "http://127.0.0.1:8080"
	}
	if cfg.AdminListen == "" {
		cfg.AdminListen = adminapi.DefaultListen
	}
	if cfg.StateDir == "" {
		cfg.StateDir = "/var/lib/packstring-agent"
	}
	if cfg.ControlSocket == "" {
		cfg.ControlSocket = DefaultControlSocket
	}
	if cfg.AgentVersion == "" {
		cfg.AgentVersion = "dev"
	}
	if err := os.MkdirAll(cfg.StateDir, 0o700); err != nil {
		return nil, nil, nil, err
	}
	logs := logstore.New(filepath.Join(cfg.StateDir, "logs"))
	records, err := power.OpenAppliedStore(filepath.Join(cfg.StateDir, "power-record.json"))
	if err != nil {
		logs.Close()
		return nil, nil, nil, err
	}
	powerManager := power.NewManager(power.NewDefault(), records)
	_ = powerManager.Recover()
	control := &swapclient.Controller{Base: cfg.LlamaSwapURL}
	status := hostagent.HTTPStatusSource{Base: strings.TrimRight(cfg.LlamaSwapURL, "/"), Client: &http.Client{Timeout: 2 * time.Second}}
	agent, err := hostagent.New(hostagent.Options{
		HostIDPath: filepath.Join(cfg.StateDir, "host-id"), DisplayName: "", OS: "linux", AgentVersion: cfg.AgentVersion,
		ConfigPath: cfg.LlamaSwapConfig, Supervisor: status, GPU: gpu.Default(), Logs: logs,
		Running:      func() map[string]string { return hostagent.ProbeRunning(cfg.LlamaSwapURL) },
		LoadErrors:   control.LoadErrors,
		Inference:    func() (string, string) { return InferenceStatus(cfg.InferenceURL, hostHolds) },
		Capabilities: []string{"info", "health", "gpus", "lanes", "models", "logs", hostapi.CapabilityActions},
		Power:        powerManager,
		// The Linux agent has no inference gateway of its own yet.
		Gateway: func() (hostapi.HealthState, string) { return hostapi.StateStopped, "" },
	})
	if err != nil {
		logs.Close()
		return nil, nil, nil, err
	}
	control.Models = func() ([]string, error) {
		models, err := agent.Models()
		if err != nil {
			return nil, err
		}
		ids := make([]string, 0, len(models.Models))
		for _, m := range models.Models {
			ids = append(ids, m.ID)
		}
		return ids, nil
	}
	return agent, logs, control, nil
}

func (r *Runtime) Serve(ctx context.Context) error {
	if r == nil || r.Admin == nil || r.Control == nil {
		return errors.New("agent runtime is incomplete")
	}
	if err := r.Control.Listen(); err != nil {
		return err
	}
	watchCtx, cancel := context.WithCancel(ctx)
	r.powerCancel = cancel
	r.powerWG.Add(1)
	go func() {
		defer r.powerWG.Done()
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-watchCtx.Done():
				return
			case <-ticker.C:
				if r.Agent != nil {
					_, _ = r.Agent.PowerSnapshot() // also confirms the backend is alive
					// The manager's watchdog is intentionally not exposed over HTTP;
					// it runs here in the privileged agent process.
					_ = r.Agent.WatchdogPower()
				}
			}
		}
	}()
	go r.Admin.HTTP.Serve(r.Admin.Listener)
	return r.Control.Serve(ctx)
}

func (r *Runtime) Close() {
	if r == nil {
		return
	}
	if r.Control != nil {
		_ = r.Control.Close()
	}
	if r.powerCancel != nil {
		r.powerCancel()
		r.powerCancel = nil
	}
	r.powerWG.Wait()
	if r.Admin != nil && r.Admin.HTTP != nil {
		_ = r.Admin.HTTP.Close()
	}
	if r.Logs != nil {
		if r.Agent != nil {
			_ = r.Agent.RestoreAllPower()
		}
		r.Logs.Close()
	}
}

var _ hostagent.StatusSource = hostagent.HTTPStatusSource{}
