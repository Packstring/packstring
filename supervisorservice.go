package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"

	"github.com/packstring/packstring/internal/configstore"
	"github.com/packstring/packstring/internal/installer"
	"github.com/packstring/packstring/internal/logstore"
	"github.com/packstring/packstring/internal/service"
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
	Binary           string `json:"binary"`  // resolved llama-swap path ("" if not found)
	Version          string `json:"version"` // llama-swap -version
	VersionWarning   string `json:"versionWarning"`
	Config           string `json:"config"` // config.yaml in use
	ServiceInstalled bool   `json:"serviceInstalled"`
	// ServicePackstringVersion is the Packstring build running the service,
	// distinct from Version, which is llama-swap's version.
	ServicePackstringVersion string `json:"servicePackstringVersion"`
	ServiceUpdateAvailable   bool   `json:"serviceUpdateAvailable"`
}

// SupervisorService runs llama-swap and exposes control to the UI and tray.
type SupervisorService struct {
	settings *settingsStore
	lan      *LANService
	onChange func(SupervisorInfo) // tray updates; set by main
	saving   sync.Mutex           // one SaveSettings at a time

	mu               sync.Mutex
	sup              *supervisor.Supervisor
	remote           *service.Client
	serviceInstalled bool
	serviceError     string
	remoteCancel     context.CancelFunc
	remoteWG         sync.WaitGroup
	remoteLast       SupervisorInfo
	remoteHaveLast   bool
	grantedConfig    string    // config whose paths the service account may read
	grantedMod       time.Time // its modification time when granted
	binary           string
	version          string
	versionWarning   string
	config           string
	lastErr          string
}

func NewSupervisorService(st *settingsStore) *SupervisorService {
	s := &SupervisorService{settings: st}
	s.detectService()
	s.rebuild()
	return s
}

func (s *SupervisorService) detectService() {
	installed, err := service.Installed()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.serviceInstalled, s.serviceError = installed, ""
	if err != nil {
		s.serviceError = "service discovery: " + err.Error()
	}
	if installed {
		s.remote = service.NewWindowsClient()
	}
}

// ServiceStartup auto-starts llama-swap if enabled.
func (s *SupervisorService) ServiceStartup(ctx context.Context, _ application.ServiceOptions) error {
	s.mu.Lock()
	remote := s.remote
	s.mu.Unlock()
	if remote != nil {
		s.startRemotePoll(ctx)
		return nil
	}
	if s.settings.get().AutoStart && s.info().Binary != "" {
		go func() { _ = s.Start() }()
	}
	return nil
}

// ServiceShutdown stops only a child supervisor. The installed service is a
// separate owner and must outlive the GUI.
func (s *SupervisorService) ServiceShutdown() error {
	s.mu.Lock()
	remote := s.remote
	cancel := s.remoteCancel
	s.remoteCancel = nil
	s.mu.Unlock()
	if remote != nil {
		if cancel != nil {
			cancel()
			s.remoteWG.Wait()
		}
		return nil
	}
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
	sup, remote, installed := s.sup, s.remote, s.serviceInstalled
	binary, version, warning, config, lastErr := s.binary, s.version, s.versionWarning, s.config, s.lastErr
	servicePackstringVersion := ""
	serviceErr := s.serviceError
	s.mu.Unlock()
	st := sup.Status()
	if remote != nil {
		// info runs on UI calls; don't let a busy or hung service freeze them.
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		remoteInfo, err := remote.StatusInfo(ctx)
		cancel()
		snapshot := service.SnapshotFor(installed, &remoteInfo.Status, err)
		if err != nil {
			snapshot = service.SnapshotFor(installed, nil, err)
		}
		if err == nil {
			if remoteInfo.Binary != "" {
				binary = remoteInfo.Binary
			}
			if remoteInfo.Version != "" {
				version = normalizeVersion(remoteInfo.Version)
				warning = versionWarning(version)
			}
			servicePackstringVersion = strings.TrimSpace(remoteInfo.PackstringVersion)
		}
		if servicePackstringVersion == "" {
			servicePackstringVersion = readInstalledServiceVersion()
		}
		if snapshot.Status.URL == "" {
			snapshot.Status.URL = st.URL
		}
		st = snapshot.Status
		if snapshot.Error != "" {
			st.Error = snapshot.Error
		}
	}
	if st.State == supervisor.Stopped && st.Error == "" && lastErr != "" {
		st.Error = lastErr
	}
	if st.State == supervisor.Stopped && st.Error == "" && serviceErr != "" {
		st.Error = serviceErr
	}
	comparison := ComparePackstringVersions(packstringVersion, servicePackstringVersion)
	return SupervisorInfo{
		Status:                   st,
		Binary:                   binary,
		Version:                  normalizeVersion(version),
		VersionWarning:           warning,
		Config:                   config,
		ServiceInstalled:         installed,
		ServicePackstringVersion: normalizeVersion(servicePackstringVersion),
		ServiceUpdateAvailable:   comparison == PackstringVersionAppNewer,
	}
}

// installedVersionCache keeps the last version read from the service exe.
// info() runs every second, so the version resource is parsed again only
// when the file's path, size or modification time changes (an update).
var installedVersionCache struct {
	mu      sync.Mutex
	path    string
	size    int64
	mod     time.Time
	version string
}

// readInstalledServiceVersion is only a file read. It is used for services
// built before the named-pipe field was added and never executes the service.
func readInstalledServiceVersion() string {
	path, err := service.ExePath()
	if err != nil || path == "" {
		return ""
	}
	fi, err := os.Stat(path)
	if err != nil {
		return ""
	}
	c := &installedVersionCache
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.path == path && c.size == fi.Size() && c.mod.Equal(fi.ModTime()) {
		return c.version
	}
	version, err := installer.ReadVersion(path)
	if err != nil {
		version = ""
	}
	c.path, c.size, c.mod, c.version = path, fi.Size(), fi.ModTime(), strings.TrimSpace(version)
	return c.version
}

func normalizeVersion(version string) string {
	version = strings.TrimSpace(version)
	version = strings.TrimLeft(version, "vV")
	if version == "" {
		return ""
	}
	return "v" + version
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
// remoteStartTimeout bounds a service start or restart: long enough for
// llama-swap's own startup wait, short enough that a hung pipe can't freeze
// the GUI.
const remoteStartTimeout = 60 * time.Second

func (s *SupervisorService) Start() error {
	s.mu.Lock()
	remote := s.remote
	s.mu.Unlock()
	if remote != nil {
		s.grantServiceAccess(true)
		ctx, cancel := context.WithTimeout(context.Background(), remoteStartTimeout)
		defer cancel()
		err := remote.Start(ctx)
		if err == nil && s.lan != nil {
			if applyErr := s.lan.apply(); applyErr != nil {
				logEvent("", logstore.Warn, "LAN sharing is not running: %v", applyErr)
			}
		}
		return err
	}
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
	sup, remote := s.sup, s.remote
	s.mu.Unlock()
	if remote != nil {
		return remote.Stop(context.Background())
	}
	return sup.Stop(context.Background())
}

// Restart stops and starts llama-swap.
func (s *SupervisorService) Restart() error {
	s.mu.Lock()
	remote := s.remote
	s.mu.Unlock()
	if remote != nil {
		s.grantServiceAccess(true)
		ctx, cancel := context.WithTimeout(context.Background(), remoteStartTimeout)
		defer cancel()
		err := remote.Restart(ctx)
		if err == nil && s.lan != nil {
			if applyErr := s.lan.apply(); applyErr != nil {
				logEvent("", logstore.Warn, "LAN sharing is not running: %v", applyErr)
			}
		}
		return err
	}
	if err := s.Stop(); err != nil {
		return err
	}
	return s.Start()
}

// Logs returns the last n lines of llama-swap output.
func (s *SupervisorService) Logs(n int) []string {
	s.mu.Lock()
	sup, remote := s.sup, s.remote
	s.mu.Unlock()
	if remote != nil {
		lines, err := remote.Logs(context.Background(), n)
		if err != nil {
			return []string{"service: " + err.Error()}
		}
		return lines
	}
	return sup.Logs(n)
}

// syncServiceModels closes the short window in which an intentional unload
// could happen between two service /running polls.
func (s *SupervisorService) syncServiceModels() {
	s.mu.Lock()
	remote := s.remote
	s.mu.Unlock()
	if remote != nil {
		_ = remote.SyncRunning(context.Background())
	}
}

func (s *SupervisorService) remoteLinesSince(ctx context.Context, seq int64) ([]service.LogLine, int64, error) {
	s.mu.Lock()
	remote := s.remote
	s.mu.Unlock()
	if remote == nil {
		return nil, seq, service.ErrUnavailable
	}
	return remote.LinesSince(ctx, seq)
}

func (s *SupervisorService) deviceClient() *service.Client {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.remote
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
	s.mu.Lock()
	remote := s.remote
	s.mu.Unlock()
	if remote != nil {
		cfg, err := s.resolvedServiceConfig(set)
		if err != nil {
			return err
		}
		if err := service.GrantServiceAccess(cfg.Binary, cfg.Config); err != nil {
			logEvent("", logstore.Warn, "The llama-swap service may not be able to read every model: %v", err)
		}
		if err := remote.Reload(context.Background(), cfg); err != nil {
			return err
		}
		if _, err := s.settings.update(func(cur *Settings) {
			cur.LlamaSwapPath, cur.ConfigPath, cur.Listen, cur.AutoStart, cur.RestoreLastModels = set.LlamaSwapPath, set.ConfigPath, set.Listen, set.AutoStart, set.RestoreLastModels
		}); err != nil {
			return err
		}
		s.rebuild()
		if s.lan != nil {
			if err := s.lan.apply(); err != nil {
				logEvent("", logstore.Warn, "LAN sharing is not running: %v", err)
			}
		}
		return nil
	}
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
		cur.LlamaSwapPath, cur.ConfigPath, cur.Listen, cur.AutoStart, cur.RestoreLastModels = set.LlamaSwapPath, set.ConfigPath, set.Listen, set.AutoStart, set.RestoreLastModels
		cur.ShowHistoryBodies = set.ShowHistoryBodies
	})
	s.rebuild() // even if saving failed: the old supervisor is closed
	if err != nil {
		return err
	}
	// The LAN gateway forwards to llama-swap's address, which may have
	// changed. Its own settings are saved by LANService.SaveSharing.
	if s.lan != nil {
		if err := s.lan.apply(); err != nil {
			logEvent("", logstore.Warn, "LAN sharing is not running: %v", err)
		}
	}
	if wasRunning {
		return s.Start()
	}
	return nil
}

func (s *SupervisorService) resolvedServiceConfig(set Settings) (service.Config, error) {
	binary, err := supervisor.Discover(set.LlamaSwapPath)
	if err != nil {
		return service.Config{}, fmt.Errorf("llama-swap path: %w", err)
	}
	config, err := resolveConfigPath(set)
	if err != nil {
		return service.Config{}, fmt.Errorf("config: %w", err)
	}
	return service.Config{Binary: binary, Config: config, Listen: listenOrDefault(set), AdminListen: service.DefaultAdminListen, RestoreLastModels: set.RestoreLastModels, PowerProfilesEnabled: set.PowerApplyAutomatically}, nil
}

// InstallService elevates once, then the service owns llama-swap across GUI
// exits and logouts. The service uses the resolved user paths in its config.
func (s *SupervisorService) InstallService() error {
	s.mu.Lock()
	installed := s.serviceInstalled
	s.mu.Unlock()
	if installed {
		return errors.New("llama-swap service is already installed")
	}
	return s.installService()
}

// installService is shared by first install and update so both use exactly
// one elevated --install-service operation.
func (s *SupervisorService) installService() error {
	cfg, err := s.resolvedServiceConfig(s.settings.get())
	if err != nil {
		return err
	}
	if err := service.InstallElevated(cfg); err != nil {
		return err
	}
	s.detectService()
	s.rebuild()
	s.startRemotePoll(context.Background())
	if s.lan != nil {
		s.lan.serviceModeChanged(true)
	}
	return nil
}

// UpdateService replaces the service executable and restarts it through the
// existing elevated install path. The service data directory is untouched.
func (s *SupervisorService) UpdateService() error {
	s.mu.Lock()
	installed := s.serviceInstalled
	s.mu.Unlock()
	if !installed {
		return errors.New("llama-swap service is not installed")
	}
	return s.installService()
}

// UninstallService elevates once and returns control to the normal child mode.
func (s *SupervisorService) UninstallService() error {
	s.mu.Lock()
	installed := s.serviceInstalled
	s.mu.Unlock()
	if !installed {
		return errors.New("llama-swap service is not installed")
	}
	if err := service.UninstallElevated(); err != nil {
		return err
	}
	s.mu.Lock()
	if s.remoteCancel != nil {
		s.remoteCancel()
		s.remoteCancel = nil
	}
	s.remote = nil
	s.serviceInstalled = false
	s.mu.Unlock()
	s.remoteWG.Wait()
	s.rebuild()
	if s.lan != nil {
		s.lan.serviceModeChanged(false)
	}
	return nil
}

func (s *SupervisorService) serviceClient() *service.Client {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.remote
}

func (s *SupervisorService) gamingActive() bool {
	if client := s.serviceClient(); client != nil {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		status, err := client.GamingStatus(ctx)
		cancel()
		return err == nil && (status.Gaming || status.RestoringGaming)
	}
	return s.settings != nil && func() bool {
		set := s.settings.get()
		return set.GamingMode || set.GamingRestoring
	}()
}

func (s *SupervisorService) startRemotePoll(parent context.Context) {
	s.mu.Lock()
	if s.remoteCancel != nil || s.remote == nil {
		s.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(parent)
	s.remoteCancel = cancel
	s.remoteWG.Add(1)
	s.mu.Unlock()
	go func() {
		defer s.remoteWG.Done()
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			s.remoteRefresh()
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	}()
}

func (s *SupervisorService) remoteRefresh() {
	s.grantServiceAccess(false)
	info := s.info()
	s.mu.Lock()
	changed := !s.remoteHaveLast || info.State != s.remoteLast.State || info.Error != s.remoteLast.Error || info.PID != s.remoteLast.PID ||
		info.RestoreState != s.remoteLast.RestoreState || info.RestoreMessage != s.remoteLast.RestoreMessage || info.RestoreCount != s.remoteLast.RestoreCount ||
		info.Binary != s.remoteLast.Binary || info.Version != s.remoteLast.Version || info.ServicePackstringVersion != s.remoteLast.ServicePackstringVersion || info.ServiceUpdateAvailable != s.remoteLast.ServiceUpdateAvailable
	s.remoteLast, s.remoteHaveLast = info, true
	s.mu.Unlock()
	if changed {
		// The service journals its own lifecycle transitions and LogService
		// imports them with their original times; logging them here would make
		// every service start and crash appear twice.
		s.emit()
	}
}

// grantServiceAccess lets the service account read the folders the config
// uses (internal/service.AccessPaths). The user owns those files, so this
// needs no UAC. The config is checked every second while the service is in
// use and granted again when it changes (a model added from a new folder);
// force grants even if it hasn't, before a start.
func (s *SupervisorService) grantServiceAccess(force bool) {
	cfg, err := s.resolvedServiceConfig(s.settings.get())
	if err != nil {
		return
	}
	st, err := os.Stat(cfg.Config)
	if err != nil {
		return
	}
	s.mu.Lock()
	same := s.grantedConfig == cfg.Config && s.grantedMod.Equal(st.ModTime())
	s.mu.Unlock()
	if same && !force {
		return
	}
	if err := service.GrantServiceAccess(cfg.Binary, cfg.Config); err != nil {
		logEvent("", logstore.Warn, "The llama-swap service may not be able to read every model: %v", err)
	}
	s.mu.Lock()
	s.grantedConfig, s.grantedMod = cfg.Config, st.ModTime()
	s.mu.Unlock()
}

// OpenLlamaSwapUI opens llama-swap's own web UI in the browser.
func (s *SupervisorService) OpenLlamaSwapUI() error {
	return application.Get().Browser.OpenURL(s.info().URL + "/ui")
}
