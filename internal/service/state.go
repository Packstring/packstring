package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/packstring/packstring/internal/adminapi"
	"github.com/packstring/packstring/internal/supervisor"
)

type GamingState struct {
	Enabled bool     `json:"enabled"`
	Models  []string `json:"models,omitempty"`
}

func NormalizeGamingModels(ids []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if id != "" && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

func EncodeGamingState(state GamingState) ([]byte, error) {
	state.Models = NormalizeGamingModels(state.Models)
	return json.Marshal(state)
}

func DecodeGamingState(b []byte) (GamingState, error) {
	var state GamingState
	if err := json.Unmarshal(b, &state); err != nil {
		return GamingState{}, err
	}
	state.Models = NormalizeGamingModels(state.Models)
	return state, nil
}

// validateAdminListen also rejects port 0: a configured port must be fixed so
// enrolled clients can find it again.
func validateAdminListen(address string) error {
	if err := adminapi.ValidateLoopbackAddress(address); err != nil {
		return err
	}
	if _, port, _ := net.SplitHostPort(address); port == "0" {
		return errors.New("admin API listen port is invalid")
	}
	return nil
}

// validateLlamaSwapListen keeps the management API off the LAN. LAN sharing
// has its own keyed gateway; the service must never turn the proxy itself into
// that gateway through a pipe reload.
func validateLlamaSwapListen(address string) error {
	// Settings accepts "localhost" (see listenOrDefault), so the service must too.
	if host, port, err := net.SplitHostPort(address); err == nil && strings.EqualFold(host, "localhost") {
		address = net.JoinHostPort("127.0.0.1", port)
	}
	if err := adminapi.ValidateLoopbackAddress(address); err != nil {
		return fmt.Errorf("llama-swap listen address must be loopback: %w", err)
	}
	if _, port, _ := net.SplitHostPort(address); port == "0" {
		return errors.New("llama-swap listen port is invalid")
	}
	return nil
}

// ErrReloadNeedsReinstall: a pipe reload tried to change what the service
// runs. Only an elevated reinstall may do that.
var ErrReloadNeedsReinstall = errors.New("changing llama-swap.exe or config.yaml's location needs the service to be reinstalled from Settings")

// checkReload accepts a reload from the pipe only if it keeps the binary,
// config path and owning user the service was installed with; empty fields
// keep the current value. It is pure so it can be tested off Windows.
func checkReload(current Config, next *Config) error {
	if next.UserSID == "" {
		next.UserSID = current.UserSID
	}
	if next.Binary == "" {
		next.Binary = current.Binary
	}
	if next.Config == "" {
		next.Config = current.Config
	}
	if next.AdminListen == "" {
		next.AdminListen = current.AdminListen
	}
	same := func(a, b string) bool { return strings.EqualFold(filepath.Clean(a), filepath.Clean(b)) }
	if !same(next.Binary, current.Binary) || !same(next.Config, current.Config) || next.UserSID != current.UserSID || next.AdminListen != current.AdminListen {
		return ErrReloadNeedsReinstall
	}
	return nil
}

func validateGatewayConfig(cfg GatewayConfig) error {
	if cfg.SwapDwellSeconds < 0 || cfg.QueueTimeoutSeconds < 0 {
		return errors.New("LAN gateway scheduling values are invalid")
	}
	if cfg.QueueTimeoutSeconds == 0 && cfg.SwapDwellSeconds != 0 {
		return errors.New("LAN gateway queue timeout is invalid")
	}
	if !cfg.Enabled {
		return nil
	}
	if len(cfg.KeyHashes) == 0 {
		return errors.New("LAN gateway needs at least one key hash")
	}
	host, portText, err := net.SplitHostPort(cfg.Listen)
	if err != nil || net.ParseIP(host) == nil || net.ParseIP(host).To4() == nil {
		return errors.New("LAN gateway listen address must be an IPv4 address")
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 {
		return errors.New("LAN gateway listen port is invalid")
	}
	return nil
}

// Snapshot is the GUI-facing interpretation of service discovery plus a
// status request. In particular, an installed but stopped service is not
// mistaken for permission to start a second child supervisor in the GUI.
type Snapshot struct {
	Installed bool
	Connected bool
	Status    supervisor.Status
	Error     string
}

// SnapshotFor maps transport state to a useful UI state.
func SnapshotFor(installed bool, status *supervisor.Status, err error) Snapshot {
	if !installed {
		return Snapshot{}
	}
	if err == nil && status != nil {
		return Snapshot{Installed: true, Connected: true, Status: *status}
	}
	st := supervisor.Status{State: supervisor.Stopped}
	message := "service is installed but not running"
	if err != nil && !errors.Is(err, ErrUnavailable) {
		message = "service: " + err.Error()
	}
	return Snapshot{Installed: true, Status: st, Error: message}
}
