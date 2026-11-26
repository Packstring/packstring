package service

import (
	"errors"
	"path/filepath"
	"strings"

	"github.com/packstring/packstring/internal/supervisor"
)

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
	same := func(a, b string) bool { return strings.EqualFold(filepath.Clean(a), filepath.Clean(b)) }
	if !same(next.Binary, current.Binary) || !same(next.Config, current.Config) || next.UserSID != current.UserSID {
		return ErrReloadNeedsReinstall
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
