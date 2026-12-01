//go:build windows

package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/packstring/packstring/internal/firewall"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

const (
	ServiceName        = "PackstringLlamaSwap"
	ServiceDisplayName = "Packstring llama-swap service"
	DefaultAdminListen = "127.0.0.1:8091"
	pipeName           = `\\.\pipe\PackstringLlamaSwap`
)

var ErrUnsupported = errors.New("Windows service mode is only available on Windows")

// Service account and GPU note:
//
// The service runs as its own virtual account, NT SERVICE\PackstringLlamaSwap
// (AccountName). Windows creates that account with the service and deletes it
// with the service; it has no password and the user never manages it.
//
// It must not run as LocalSystem: llama-swap runs whatever config.yaml says,
// and config.yaml (like llama-swap.exe and the builds) can be changed by the
// user's normal, unelevated programs. Under LocalSystem any of them could get
// SYSTEM rights without a UAC prompt. The virtual account has no more rights
// than a normal user (requirePrivileges drops SeImpersonatePrivilege, too),
// and it reads the user's files only where install grants it
// (GrantServiceAccess): the llama-swap, build and model folders the config
// uses, and config.yaml itself.
//
// The service's own executable is a copy in %ProgramFiles%\Packstring\Service
// and its state is in %ProgramData%\Packstring, both writable only by
// administrators (and, for the state, the service), so a normal program
// can't swap what the SCM starts.
//
// The virtual account has its own profile, so service.json holds the
// installing user's resolved llama-swap.exe and config.yaml paths, and the
// config's model commands keep their absolute model/build paths.
//
// GPU drivers must also expose CUDA, Vulkan and ROCm devices to a process in
// session 0. CUDA and Vulkan often do, while vendor driver policy, display
// ownership and ROCm/HIP SDK installation can differ. On real hardware verify
// the service can run llama-server --list-devices for each configured build.
// This is intentionally a deployment check, not an assumption hidden in
// service startup.

func dataDir() (string, error) {
	dir := os.Getenv("ProgramData")
	if dir == "" {
		return "", errors.New("ProgramData is not set")
	}
	return filepath.Join(dir, "Packstring"), nil
}

func serviceConfigPath() (string, error) {
	dir, err := dataDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "service.json"), nil
}

func gatewayConfigPath() (string, error) {
	dir, err := dataDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "lan-gateway.json"), nil
}

func serviceUsagePath() string {
	dir, err := dataDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "lan-api-usage.json")
}

func gamingStatePath() (string, error) {
	dir, err := dataDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "gaming.json"), nil
}

// programDir is where install copies Packstring.exe for the SCM to start.
func programDir() (string, error) {
	dir := os.Getenv("ProgramFiles")
	if dir == "" {
		return "", errors.New("ProgramFiles is not set")
	}
	return filepath.Join(dir, "Packstring", "Service"), nil
}

// installExe copies the running executable to programDir. The service must
// be stopped first: Windows can't replace a running exe.
func installExe() (string, error) {
	src, err := os.Executable()
	if err != nil {
		return "", err
	}
	dir, err := programDir()
	if err != nil {
		return "", err
	}
	if err := secureProgramDir(dir); err != nil {
		return "", fmt.Errorf("secure %s: %w", dir, err)
	}
	dst := filepath.Join(dir, "Packstring.exe")
	if strings.EqualFold(filepath.Clean(src), dst) {
		return dst, nil
	}
	in, err := os.Open(src)
	if err != nil {
		return "", err
	}
	defer in.Close()
	tmp := dst + ".new"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return "", err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(tmp)
		return "", err
	}
	if err := out.Close(); err != nil {
		os.Remove(tmp)
		return "", err
	}
	if err := os.Rename(tmp, dst); err != nil {
		os.Remove(tmp)
		return "", err
	}
	return dst, nil
}

func Installed() (bool, error) {
	name, err := windows.UTF16PtrFromString(ServiceName)
	if err != nil {
		return false, err
	}
	m, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT)
	if err != nil {
		return false, err
	}
	defer windows.CloseServiceHandle(m)
	s, err := windows.OpenService(m, name, windows.SERVICE_QUERY_STATUS)
	if err != nil {
		if err == windows.ERROR_SERVICE_DOES_NOT_EXIST {
			return false, nil
		}
		return false, err
	}
	windows.CloseServiceHandle(s)
	return true, nil
}

// InstallElevated asks the same executable to install the service. The
// elevated process writes the service config and sets the pipe ACL, so the
// unelevated GUI never writes privileged state itself.
func InstallElevated(cfg Config) error {
	if err := validateLaunchConfig(cfg); err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	adminListen := cfg.AdminListen
	if adminListen == "" {
		adminListen = DefaultAdminListen
	}
	return firewall.RunElevated(exe, []string{"--install-service", "--binary", cfg.Binary, "--config", cfg.Config, "--listen", cfg.Listen, "--admin-listen", adminListen, "--restore-last-models", strconv.FormatBool(cfg.RestoreLastModels)})
}

func UninstallElevated() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	return firewall.RunElevated(exe, []string{"--uninstall-service"})
}

func InstallFromArgs(args []string) error {
	cfg := Config{Binary: arg(args, "--binary"), Config: arg(args, "--config"), Listen: arg(args, "--listen"), AdminListen: arg(args, "--admin-listen"), RestoreLastModels: true}
	if cfg.AdminListen == "" {
		cfg.AdminListen = DefaultAdminListen
	}
	if raw := arg(args, "--restore-last-models"); raw != "" {
		value, err := strconv.ParseBool(raw)
		if err != nil {
			return fmt.Errorf("restore-last-models: %w", err)
		}
		cfg.RestoreLastModels = value
	}
	if err := validateLaunchConfig(cfg); err != nil {
		return err
	}
	token, err := windows.OpenCurrentProcessToken()
	if err != nil {
		return err
	}
	defer token.Close()
	user, err := token.GetTokenUser()
	if err != nil {
		return err
	}
	cfg.UserSID = user.User.Sid.String()
	if cfg.UserSID == "" {
		return errors.New("could not determine installing user SID")
	}
	m, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	// Reinstall: stop the old service so its exe can be replaced.
	existing, err := m.OpenService(ServiceName)
	if err == nil {
		stopAndWait(existing)
		existing.Close()
	}
	dir, err := dataDir()
	if err != nil {
		return err
	}
	if err := secureDataDir(dir, cfg.UserSID); err != nil {
		return fmt.Errorf("secure %s: %w", dir, err)
	}
	if err := prepareGatewayConfig(); err != nil {
		return fmt.Errorf("secure LAN gateway state: %w", err)
	}
	if err := saveConfig(cfg); err != nil {
		return err
	}
	exe, err := installExe()
	if err != nil {
		return fmt.Errorf("copy Packstring for the service: %w", err)
	}
	if err := GrantServiceAccess(cfg.Binary, cfg.Config); err != nil {
		return fmt.Errorf("let the service read llama-swap, builds and models: %w", err)
	}
	c := mgr.Config{
		// CreateService fills in the type when it is 0, but UpdateConfig
		// passes it to ChangeServiceConfig as is, and 0 fails with "The
		// parameter is incorrect", so reinstalling over a service failed.
		ServiceType:      windows.SERVICE_WIN32_OWN_PROCESS,
		StartType:        mgr.StartAutomatic,
		ErrorControl:     mgr.ErrorNormal,
		DisplayName:      ServiceDisplayName,
		Description:      "Keeps Packstring's llama-swap available without the GUI.",
		DelayedAutoStart: true,
		ServiceStartName: AccountName,
		SidType:          windows.SERVICE_SID_TYPE_UNRESTRICTED,
	}
	s, err := m.CreateService(ServiceName, exe, c, "--service")
	if err != nil {
		if !errors.Is(err, windows.ERROR_SERVICE_EXISTS) {
			return err
		}
		s, err = m.OpenService(ServiceName)
		if err != nil {
			return err
		}
		// An older install (LocalSystem, exe elsewhere): bring it in line.
		// CreateService builds and quotes the command line itself from exe and
		// its args; UpdateConfig takes it verbatim, so quote it here.
		c.BinaryPathName = `"` + exe + `" --service`
		if err := s.UpdateConfig(c); err != nil {
			s.Close()
			return err
		}
	}
	defer s.Close()
	if err := requirePrivileges(s.Handle, "SeChangeNotifyPrivilege"); err != nil {
		return err
	}
	if err := s.SetRecoveryActions([]mgr.RecoveryAction{{Type: mgr.ServiceRestart, Delay: 5 * time.Second}}, 86400); err != nil {
		return err
	}
	// Before Start: group membership is read when the service's token is made.
	// Without it GPU memory use is missing from the admin API, but the
	// service still works, so this doesn't fail the install.
	if err := setPerfMonitorMember(true); err != nil {
		fmt.Fprintln(os.Stderr, "warning: couldn't add the service to Performance Monitor Users; GPU memory use won't be reported:", err)
	}
	if err := s.Start(); err != nil && !errors.Is(err, windows.ERROR_SERVICE_ALREADY_RUNNING) {
		return err
	}
	return nil
}

func stopAndWait(s *mgr.Service) {
	st, err := s.Query()
	if err != nil || st.State == svc.Stopped {
		return
	}
	_, _ = s.Control(svc.Stop)
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if st, err := s.Query(); err == nil && st.State == svc.Stopped {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func UninstallFromArgs([]string) error {
	m, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	s, err := m.OpenService(ServiceName)
	if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		return removeConfig()
	}
	if err != nil {
		return err
	}
	defer s.Close()
	stopAndWait(s)
	// While the service still exists, so its account name still resolves.
	if err := setPerfMonitorMember(false); err != nil {
		fmt.Fprintln(os.Stderr, "warning: couldn't remove the service from Performance Monitor Users:", err)
	}
	if err := s.Delete(); err != nil && !errors.Is(err, windows.ERROR_SERVICE_MARKED_FOR_DELETE) {
		return err
	}
	if dir, err := programDir(); err == nil {
		_ = os.RemoveAll(dir) // best effort; the folder is admin-only either way
	}
	return removeConfig()
}

func Run() error {
	return svc.Run(ServiceName, &serviceHandler{})
}

func HasArg(args []string, want string) bool {
	for _, arg := range args {
		if arg == want {
			return true
		}
	}
	return false
}

func validateLaunchConfig(cfg Config) error {
	if cfg.Binary == "" || cfg.Config == "" || cfg.Listen == "" {
		return errors.New("service configuration is incomplete")
	}
	if err := validateLlamaSwapListen(cfg.Listen); err != nil {
		return err
	}
	if cfg.AdminListen != "" {
		if err := validateAdminListen(cfg.AdminListen); err != nil {
			return err
		}
	}
	return nil
}

func validateConfig(cfg Config) error {
	if err := validateLaunchConfig(cfg); err != nil {
		return err
	}
	if cfg.UserSID == "" {
		return errors.New("service user SID is missing")
	}
	return nil
}

func arg(args []string, name string) string {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == name {
			return args[i+1]
		}
	}
	return ""
}

func saveConfig(cfg Config) error {
	p, err := serviceConfigPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	b, err := EncodeMessage(cfg)
	if err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b[:len(b)-1], 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

func saveGatewayConfig(cfg GatewayConfig) error {
	p, err := gatewayConfigPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	b, err := EncodeMessage(cfg)
	if err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b[:len(b)-1], 0o600); err != nil {
		return err
	}
	if err := protectGatewayFile(tmp); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, p); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return protectGatewayFile(p)
}

func loadGatewayConfig() (GatewayConfig, error) {
	p, err := gatewayConfigPath()
	if err != nil {
		return GatewayConfig{}, err
	}
	b, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return GatewayConfig{}, nil
	}
	if err != nil {
		return GatewayConfig{}, err
	}
	var cfg GatewayConfig
	if err := DecodeMessage(b, &cfg); err != nil {
		return GatewayConfig{}, err
	}
	return cfg, nil
}

func prepareGatewayConfig() error {
	p, err := gatewayConfigPath()
	if err != nil {
		return err
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return protectGatewayFile(p)
}

func loadConfig() (Config, error) {
	p, err := serviceConfigPath()
	if err != nil {
		return Config{}, err
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return Config{}, err
	}
	var cfg Config
	if err := DecodeMessage(b, &cfg); err != nil {
		return Config{}, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(b, &fields); err == nil {
		if _, ok := fields["restoreLastModels"]; !ok {
			cfg.RestoreLastModels = true
		}
	}
	if cfg.AdminListen == "" {
		cfg.AdminListen = DefaultAdminListen
	}
	if err := validateConfig(cfg); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func removeConfig() error {
	p, err := serviceConfigPath()
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	gp, err := gatewayConfigPath()
	if err != nil {
		return err
	}
	if err := os.Remove(gp); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

type serviceHandler struct{}

// Execute ignores SCM arguments: service.json is the single authoritative
// copy, so the service never falls back to its own profile.
func (h *serviceHandler) Execute(_ []string, requests <-chan svc.ChangeRequest, changes chan<- svc.Status) (bool, uint32) {
	cfg, err := loadConfig()
	if err != nil {
		changes <- svc.Status{State: svc.StopPending, WaitHint: 1000}
		return false, 1
	}
	rt, err := newRuntime(cfg)
	if err != nil {
		return false, 1
	}
	changes <- svc.Status{State: svc.StartPending, WaitHint: 3000}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go rt.startInitial(ctx)
	serveErr := make(chan error, 1)
	go func() { serveErr <- rt.Serve(ctx) }()
	changes <- svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown}
	for {
		select {
		case req, ok := <-requests:
			if !ok {
				cancel()
				rt.Close()
				return false, 0
			}
			if req.Cmd == svc.Stop || req.Cmd == svc.Shutdown {
				changes <- svc.Status{State: svc.StopPending, WaitHint: 12000}
				cancel()
				rt.Close()
				return false, 0
			}
		case <-serveErr:
			cancel()
			rt.Close()
			return false, 1
		}
	}
}

// ExePath is where the installed service runs from, so firewall rules that
// name a program can name the right one.
func ExePath() (string, error) {
	dir, err := programDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "Packstring.exe"), nil
}
