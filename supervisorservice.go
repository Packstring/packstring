package main

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"

	"github.com/wailsapp/wails/v3/pkg/application"

	"github.com/packstring/packstring/internal/configstore"
	"github.com/packstring/packstring/internal/logstore"
	"github.com/packstring/packstring/internal/supervisor"
)

// StatusEvent is emitted whenever llama-swap's state changes.
const StatusEvent = "supervisor:status"

func init() {
	application.RegisterEvent[SupervisorInfo](StatusEvent)
}

// SupervisorInfo is what the UI shows about llama-swap.
type SupervisorInfo struct {
	supervisor.Status
	Binary         string `json:"binary"`  // resolved llama-swap path ("" if not found)
	Version        string `json:"version"` // llama-swap -version
	VersionWarning string `json:"versionWarning"`
	Config         string `json:"config"` // config.yaml in use
}

// SupervisorService runs llama-swap and exposes control to the UI and tray.
type SupervisorService struct {
	settings *settingsStore
	lan      *LANService
	onChange func(SupervisorInfo) // tray updates; set by main
	saving   sync.Mutex           // one SaveSettings at a time

	mu             sync.Mutex
	sup            *supervisor.Supervisor
	binary         string
	version        string
	versionWarning string
	config         string
	lastErr        string
}

func NewSupervisorService(st *settingsStore) *SupervisorService {
	s := &SupervisorService{settings: st}
	s.rebuild()
	return s
}

// ServiceStartup auto-starts llama-swap if enabled.
func (s *SupervisorService) ServiceStartup(ctx context.Context, _ application.ServiceOptions) error {
	if s.settings.get().AutoStart && s.info().Binary != "" {
		go func() { _ = s.Start() }()
	}
	return nil
}

// ServiceShutdown stops llama-swap when the app quits. (If the app is killed
// instead, the Job Object still takes llama-swap and its children down.)
func (s *SupervisorService) ServiceShutdown() error {
	s.mu.Lock()
	sup := s.sup
	s.mu.Unlock()
	if sup != nil {
		return sup.Stop(context.Background())
	}
	return nil
}

// rebuild re-resolves binary/config from settings and creates a fresh supervisor.
func (s *SupervisorService) rebuild() {
	set := s.settings.get()
	binary, derr := supervisor.Discover(set.LlamaSwapPath)
	config, cerr := resolveConfigPath(set)

	s.mu.Lock()
	s.binary, s.config, s.version, s.versionWarning, s.lastErr = "", config, "", "", ""
	switch {
	case derr != nil:
		s.lastErr = "llama-swap not found: install it (winget install llama-swap) or set its path in Settings"
		if !errors.Is(derr, supervisor.ErrNotFound) {
			s.lastErr = "llama-swap path: " + derr.Error()
		}
	case cerr != nil:
		s.lastErr = "config: " + cerr.Error()
	default:
		s.binary = binary
	}
	sup := supervisor.New(supervisor.Options{
		Binary:      s.binary,
		Config:      config,
		Listen:      listenOrDefault(set),
		WatchConfig: true,
		OnLine:      logProxyLine,
	})
	sup.OnChange(func(st supervisor.Status) {
		logSupervisor(st)
		s.emit()
	})
	s.sup = sup
	s.mu.Unlock()

	if binary != "" && derr == nil {
		if v, err := supervisor.Version(binary); err == nil {
			s.mu.Lock()
			s.version = v
			s.versionWarning = versionWarning(v)
			s.mu.Unlock()
		}
	}
	s.emit()
}

func (s *SupervisorService) info() SupervisorInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.sup.Status()
	if st.State == supervisor.Stopped && st.Error == "" && s.lastErr != "" {
		st.Error = s.lastErr
	}
	return SupervisorInfo{Status: st, Binary: s.binary, Version: s.version, VersionWarning: s.versionWarning, Config: s.config}
}

func versionWarning(version string) string {
	want := strings.TrimPrefix(configstore.SchemaVersion, "v")
	got := strings.TrimPrefix(strings.TrimSpace(version), "v")
	// Compare the leading number only, so "274.1", "274-rc1" or "274-g3a2b1c"
	// still count as 274.
	if i := strings.IndexFunc(got, func(r rune) bool { return r < '0' || r > '9' }); i >= 0 {
		got = got[:i]
	}
	actual, err := strconv.Atoi(got)
	minimum, minErr := strconv.Atoi(want)
	if err != nil || minErr != nil || actual >= minimum {
		return ""
	}
	return fmt.Sprintf("older than supported schema %s; update llama-swap", configstore.SchemaVersion)
}

func (s *SupervisorService) emit() {
	info := s.info()
	if app := application.Get(); app != nil {
		app.Event.Emit(StatusEvent, info)
	}
	if s.onChange != nil {
		s.onChange(info)
	}
}

// Info returns the current llama-swap status.
func (s *SupervisorService) Info() SupervisorInfo { return s.info() }

// Start launches llama-swap. If the supervisor it picked up was retired by
// a settings save meanwhile, it tries once more with the new one.
func (s *SupervisorService) Start() error {
	for attempt := 0; ; attempt++ {
		s.mu.Lock()
		sup, binary, lastErr := s.sup, s.binary, s.lastErr
		s.mu.Unlock()
		if binary == "" {
			return errors.New(lastErr)
		}
		err := sup.Start(context.Background())
		if errors.Is(err, supervisor.ErrClosed) && attempt == 0 {
			continue
		}
		return err
	}
}

// Stop stops llama-swap and every model it started.
func (s *SupervisorService) Stop() error {
	s.mu.Lock()
	sup := s.sup
	s.mu.Unlock()
	return sup.Stop(context.Background())
}

// Restart stops and starts llama-swap.
func (s *SupervisorService) Restart() error {
	if err := s.Stop(); err != nil {
		return err
	}
	return s.Start()
}

// Logs returns the last n lines of llama-swap output.
func (s *SupervisorService) Logs(n int) []string {
	s.mu.Lock()
	sup := s.sup
	s.mu.Unlock()
	return sup.Logs(n)
}

// GetSettings returns the app settings.
func (s *SupervisorService) GetSettings() Settings { return s.settings.get() }

// SaveSettings applies the llama-swap settings from the llama-swap panel
// (binary, config file, listen address, auto-start), restarting llama-swap
// if it was running. Only those fields are taken from set: the panel holds a
// copy loaded earlier, and other settings (model folders, text size...) may
// have changed since. Calls are serialised, so two saves can't interleave
// their stop, write and restart.
func (s *SupervisorService) SaveSettings(set Settings) error {
	if set.Listen != "" && listenOrDefault(set) != set.Listen {
		return fmt.Errorf("llama-swap's listen address must be on this PC (127.0.0.1:port or localhost:port), not %q; use Share on my network for other devices", set.Listen)
	}
	s.saving.Lock()
	defer s.saving.Unlock()
	st := s.info().State
	wasRunning := st == supervisor.Running || st == supervisor.Starting
	// Close, not Stop: the old supervisor is being replaced, so a Start that
	// grabbed it a moment ago must not bring it back (it would keep running,
	// unreachable, holding the port).
	s.mu.Lock()
	old := s.sup
	s.mu.Unlock()
	if err := old.Close(context.Background()); err != nil {
		return err
	}
	_, err := s.settings.update(func(cur *Settings) {
		cur.LlamaSwapPath, cur.ConfigPath, cur.Listen, cur.AutoStart = set.LlamaSwapPath, set.ConfigPath, set.Listen, set.AutoStart
		cur.ShowHistoryBodies = set.ShowHistoryBodies
	})
	s.rebuild() // even if saving failed: the old supervisor is closed
	if err != nil {
		return err
	}
	// The LAN gateway forwards to llama-swap's address, which may have
	// changed. Its own settings are saved by LANService.SaveSharing.
	if s.lan != nil {
		if err := s.lan.Apply(); err != nil {
			logEvent("", logstore.Warn, "LAN sharing is not running: %v", err)
		}
	}
	if wasRunning {
		return s.Start()
	}
	return nil
}

// OpenLlamaSwapUI opens llama-swap's own web UI in the browser.
func (s *SupervisorService) OpenLlamaSwapUI() error {
	return application.Get().Browser.OpenURL(s.info().URL + "/ui")
}
