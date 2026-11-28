package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/packstring/packstring/internal/gpu"
	"github.com/packstring/packstring/internal/hostagent"
	"github.com/packstring/packstring/internal/hostapi"
	"github.com/packstring/packstring/internal/logstore"
	"github.com/packstring/packstring/internal/service"
	"github.com/packstring/packstring/internal/supervisor"
)

type hostContractReport struct {
	Info   hostapi.Info      `json:"info"`
	Health hostapi.Health    `json:"health"`
	GPUs   hostapi.GPUs      `json:"gpus"`
	Lanes  hostapi.Lanes     `json:"lanes"`
	Models hostapi.Models    `json:"models"`
	Logs   hostapi.Logs      `json:"logs"`
	Errors map[string]string `json:"errors,omitempty"`
}

type serviceStatusSource struct{ client *service.Client }

func (s serviceStatusSource) Status() supervisor.Status {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	status, err := s.client.Status(ctx)
	if err != nil {
		return supervisor.Status{State: supervisor.Stopped, Error: "service: " + err.Error()}
	}
	return status
}

// probeStatusSource reports llama-swap from its /health endpoint.
type probeStatusSource struct{ base string }

func (p probeStatusSource) Status() supervisor.Status {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.base+"/health", nil)
	if err != nil {
		return supervisor.Status{State: supervisor.Stopped, URL: p.base, Error: err.Error()}
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return supervisor.Status{State: supervisor.Stopped, URL: p.base}
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return supervisor.Status{State: supervisor.Starting, URL: p.base, Error: "llama-swap /health: " + resp.Status}
	}
	return supervisor.Status{State: supervisor.Running, URL: p.base}
}

// probeRunning reads llama-swap's loaded models; nil when it isn't reachable.
func probeRunning(base string) map[string]string {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/running", nil)
	if err != nil {
		return nil
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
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
	for _, r := range body.Running {
		out[r.Model] = r.State
	}
	return out
}

// printHostContract is deliberately assembled without NewSupervisorService:
// that Wails-facing constructor resolves missing config files by creating one.
func printHostContract() error {
	dir, err := appDataDir()
	if err != nil {
		return fmt.Errorf("app data directory: %w", err)
	}
	settings := defaultSettings()
	if st, loadErr := loadSettings(); loadErr == nil {
		settings = st.get()
	}
	configPath := settings.ConfigPath
	if configPath == "" {
		configPath = filepath.Join(dir, "config.yaml")
	}
	inferenceURL := ""
	if settings.LANShare {
		inferenceURL = clientLANURL(settings)
	}
	base := "http://" + listenOrDefault(settings)
	// This process doesn't own llama-swap (the GUI or the service does), so ask
	// the running one rather than an unstarted supervisor.
	var statusSource hostagent.StatusSource = probeStatusSource{base: base}
	var gateway func() (hostapi.HealthState, string)
	if installed, _ := service.Installed(); installed {
		client := service.NewWindowsClient()
		statusSource = serviceStatusSource{client: client}
		gateway = func() (hostapi.HealthState, string) {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			status, err := client.GatewayStatus(ctx)
			if err != nil {
				return hostapi.StateUnknown, "service gateway: " + err.Error()
			}
			if status.Error != "" {
				return hostapi.StateFailed, status.Error
			}
			if status.Running {
				return hostapi.StateHealthy, ""
			}
			return hostapi.StateStopped, ""
		}
	}
	agent, err := hostagent.New(hostagent.Options{
		HostIDPath:       filepath.Join(dir, "host-id"),
		AgentVersion:     packstringVersion,
		ConfigPath:       configPath,
		Supervisor:       statusSource,
		GPU:              gpu.Windows{},
		Logs:             logstore.New(logsDir()),
		Gateway:          gateway,
		Running:          func() map[string]string { return probeRunning(base) },
		InferenceBaseURL: inferenceURL,
	})
	if err != nil {
		return err
	}
	report := hostContractReport{Errors: map[string]string{}}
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
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetIndent("", "  ")
	return encoder.Encode(report)
}
