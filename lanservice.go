package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"

	"github.com/packstring/packstring/internal/firewall"
	"github.com/packstring/packstring/internal/langateway"
	"github.com/packstring/packstring/internal/logstore"
	"github.com/packstring/packstring/internal/secret"
	"github.com/packstring/packstring/internal/service"
)

const lanKeysPurpose = "Packstring LAN API keys v1"

type LANInterface struct {
	Name    string `json:"name"`
	Address string `json:"address"`
}

type LANKeyCreated struct {
	Info LANKeyInfo `json:"info"`
	Key  string     `json:"key"`
}

type LANStatus struct {
	Running bool                    `json:"running"`
	URL     string                  `json:"url"`
	Error   string                  `json:"error"`
	Queue   []langateway.QueueEntry `json:"queue,omitempty"`
	Usage   []langateway.KeyUsage   `json:"usage,omitempty"`
}

type LANService struct {
	settings *settingsStore
	sup      *SupervisorService

	mu      sync.Mutex
	gateway *langateway.Gateway
	keys    map[string]string
	loadErr error
	lastErr error // why the last start failed, if it did

	hits       lanHits // recent authorized requests, for request history's key labels
	pollCancel context.CancelFunc
	pollWG     sync.WaitGroup
}

// lanHit is one authorized LAN request that had a key label.
type lanHit struct {
	ip    string
	label string
	at    time.Time // when the gateway finished the request
}

// lanHits remembers the last few hundred labelled LAN requests so request
// history can name the key behind a llama-swap activity row. llama-swap v274
// doesn't put session headers in activity metadata; it shows gateway traffic
// as src "xff:<client ip>" with a finish time, which is matched here.
type lanHits struct {
	mu   sync.Mutex
	list []lanHit
}

const lanHitsKept = 500

func (h *lanHits) add(hit lanHit) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.list = append(h.list, hit)
	if len(h.list) > lanHitsKept {
		h.list = append([]lanHit(nil), h.list[len(h.list)-lanHitsKept:]...)
	}
}

// labelFor returns the label of the request from ip that finished closest to
// at, within 3 s (llama-swap's timestamp is rounded down to the second).
func (h *lanHits) labelFor(ip string, at time.Time) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	best, bestGap := "", 3*time.Second
	for _, hit := range h.list {
		if hit.ip != ip {
			continue
		}
		gap := hit.at.Sub(at)
		if gap < 0 {
			gap = -gap
		}
		if gap <= bestGap {
			best, bestGap = hit.label, gap
		}
	}
	return best
}

// keyLabelFor names the LAN key behind a llama-swap activity src such as
// "xff:192.168.1.50", or "" for local and unlabelled requests.
func (s *LANService) keyLabelFor(src string, finished time.Time) string {
	ip, ok := strings.CutPrefix(src, "xff:")
	if !ok || ip == "" {
		return ""
	}
	if i := strings.IndexByte(ip, ','); i >= 0 { // defensive: first hop only
		ip = strings.TrimSpace(ip[:i])
	}
	return s.hits.labelFor(ip, finished)
}

func lanKeysFile() secret.File {
	dir, err := appDataDir()
	if err != nil {
		dir = "."
	}
	return secret.File{Path: filepath.Join(dir, "lan-api-keys.bin"), Purpose: lanKeysPurpose}
}

func lanUsagePath() string {
	dir, err := appDataDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "lan-api-usage.json")
}

func NewLANService(settings *settingsStore, sup *SupervisorService) *LANService {
	keys, err := loadLANKeys()
	if keys == nil {
		keys = map[string]string{}
	}
	return &LANService{settings: settings, sup: sup, keys: keys, loadErr: err}
}

func loadLANKeys() (map[string]string, error) {
	text, err := lanKeysFile().Load()
	if errors.Is(err, secret.ErrNotSet) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, err
	}
	keys := map[string]string{}
	if err := json.Unmarshal([]byte(text), &keys); err != nil {
		return nil, fmt.Errorf("read LAN API keys: %w", err)
	}
	return keys, nil
}

func saveLANKeys(keys map[string]string) error {
	b, err := json.Marshal(keys)
	if err != nil {
		return err
	}
	return lanKeysFile().Save(string(b))
}

// ServiceStartup starts the gateway only when sharing was explicitly enabled.
func (s *LANService) ServiceStartup(ctx context.Context, _ application.ServiceOptions) error {
	if s.remoteOwned() {
		s.startGatewayPoll(ctx)
		if err := s.apply(); err != nil {
			logEvent("", logstore.Warn, "LAN sharing is not running: %v", err)
		}
		return nil
	}
	if err := s.apply(); err != nil {
		logEvent("", logstore.Warn, "LAN sharing is not running: %v", err)
	}
	return nil
}

func (s *LANService) ServiceShutdown() error {
	s.stopGatewayPoll()
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closeLocked()
}

func (s *LANService) closeLocked() error {
	if s.gateway == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	err := s.gateway.Close(ctx)
	cancel()
	s.gateway = nil
	if err == nil {
		logEvent("", logstore.Info, "LAN API gateway stopped")
	}
	return err
}

// apply replaces the gateway configuration from the current settings.
func (s *LANService) apply() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !shouldStartLocalGateway(s.remoteOwned()) {
		return s.applyRemoteLocked()
	}
	return s.applyLocked()
}

func shouldStartLocalGateway(serviceOwnsGateway bool) bool {
	return !serviceOwnsGateway
}

// serviceModeChanged switches ownership after an install or uninstall. The
// GUI never binds a second listener while the Windows service is installed.
func (s *LANService) serviceModeChanged(installed bool) {
	if installed {
		s.mu.Lock()
		if err := s.closeLocked(); err != nil {
			logEvent("", logstore.Warn, "LAN gateway handoff: %v", err)
		}
		s.mu.Unlock()
		s.startGatewayPoll(context.Background())
	} else {
		s.stopGatewayPoll()
	}
	if err := s.apply(); err != nil {
		logEvent("", logstore.Warn, "LAN sharing is not running: %v", err)
	}
}

// SaveSharing saves the LAN settings and restarts only the gateway;
// llama-swap and its loaded models are left alone.
func (s *LANService) SaveSharing(share bool, address string, port int) error {
	if port == 0 {
		port = 8081
	}
	if port < 1 || port > 65535 {
		return fmt.Errorf("invalid LAN port %d", port)
	}
	if share {
		if err := validLANAddress(address); err != nil {
			return err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.settings.update(func(cur *Settings) {
		cur.LANShare, cur.LANAddress, cur.LANPort = share, address, port
	}); err != nil {
		return err
	}
	return s.applyLocked()
}

// SetGaming updates the local gateway hold without changing LAN sharing.
func (s *LANService) SetGaming(enabled bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gateway != nil {
		s.gateway.SetGaming(enabled)
	}
}

// applyLocked records why the gateway isn't running, for Status.
func (s *LANService) applyLocked() error {
	if s.remoteOwned() {
		return s.applyRemoteLocked()
	}
	err := s.startLocked()
	s.lastErr = err
	return err
}

func (s *LANService) startLocked() error {
	set := s.settings.get()
	if err := s.closeLocked(); err != nil {
		return err
	}
	if !set.LANShare {
		return nil
	}
	if s.loadErr != nil {
		return fmt.Errorf("read encrypted LAN API keys: %w", s.loadErr)
	}
	if len(s.keys) == 0 {
		return errors.New("LAN sharing needs at least one API key")
	}
	if err := validLANAddress(set.LANAddress); err != nil {
		return err
	}
	port := set.LANPort
	if port == 0 {
		port = 8081
	}
	if port < 1 || port > 65535 {
		return fmt.Errorf("invalid LAN port %d", port)
	}
	keys := make([]string, 0, len(s.keys))
	labels := make(map[string]string, len(set.LANKeys))
	for _, info := range set.LANKeys {
		if key := s.keys[info.ID]; key != "" && info.Label != "" {
			labels[key] = info.Label
		}
	}
	for _, key := range s.keys {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	address := net.JoinHostPort(set.LANAddress, fmt.Sprintf("%d", port))
	upstream := s.sup.info()
	keySettings := make(map[string]langateway.KeySettings, len(set.LANKeys))
	keyIDs := make(map[string]string, len(set.LANKeys))
	for _, info := range set.LANKeys {
		if key := s.keys[info.ID]; key != "" {
			keySettings[key] = langateway.KeySettings{Priority: langateway.Priority(info.Priority), MaxInFlight: info.MaxInFlight, TokensPerDay: info.TokensPerDay, RequestsPerMinute: info.RequestsPerMinute, ConcurrentRequests: info.ConcurrentRequests}
			keyIDs[key] = info.ID
		}
	}
	g, err := langateway.New(langateway.Config{
		ListenAddress: address,
		Upstream:      upstream.URL,
		Gaming:        set.GamingMode,
		Keys:          keys,
		KeyLabels:     labels,
		KeySettings:   keySettings,
		KeyIDs:        keyIDs,
		UsagePath:     lanUsagePath(),
		Scheduling:    s.schedulerConfig(set, &langateway.HTTPConfigSource{Upstream: upstream.URL, ConfigPath: upstream.Config}),
		Log: func(entry langateway.RequestLog) {
			logEvent("", logstore.Info, "LAN request %s %s %d in %s", entry.ClientIP, entry.Path, entry.Status, entry.Duration.Round(time.Millisecond))
			if entry.KeyLabel != "" {
				s.hits.add(lanHit{ip: entry.ClientIP, label: entry.KeyLabel, at: time.Now()})
			}
		},
	})
	if err != nil {
		return err
	}
	if err := g.Start(); err != nil {
		return fmt.Errorf("start LAN gateway: %w", err)
	}
	s.gateway = g
	logEvent("", logstore.Info, "LAN API gateway listening on %s", address)
	return nil
}

func (s *LANService) remoteOwned() bool {
	return s.sup != nil && s.sup.serviceClient() != nil
}

func (s *LANService) applyRemoteLocked() error {
	if err := s.closeLocked(); err != nil {
		s.lastErr = err
		return err
	}
	set := s.settings.get()
	client := s.sup.serviceClient()
	if client == nil {
		s.lastErr = service.ErrUnavailable
		return service.ErrUnavailable
	}
	// The service answers gateway changes quickly; don't let a stuck pipe
	// freeze the GUI.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if set.LANShare && s.loadErr != nil {
		err := fmt.Errorf("read encrypted LAN API keys: %w", s.loadErr)
		_, pushErr := client.ApplyGateway(ctx, &service.GatewayConfig{Listen: gatewayListen(set)})
		if pushErr != nil {
			err = pushErr
		}
		s.lastErr = err
		return err
	}
	cfg, err := s.gatewayConfigLocked(set)
	if err != nil {
		s.lastErr = err
		return err
	}
	if set.LANShare && len(cfg.KeyHashes) == 0 {
		err := errors.New("LAN sharing needs at least one API key")
		cfg.Enabled = false // revoke must not leave the old service key active
		_, pushErr := client.ApplyGateway(ctx, &cfg)
		if pushErr != nil {
			err = pushErr
		}
		s.lastErr = err
		return err
	}
	status, err := client.ApplyGateway(ctx, &cfg)
	if err != nil {
		s.lastErr = err
		return err
	}
	s.lastErr = nil
	s.addGatewayHits(status.Hits)
	return nil
}

func (s *LANService) gatewayConfigLocked(set Settings) (service.GatewayConfig, error) {
	cfg := service.GatewayConfig{Enabled: set.LANShare, BatchSwaps: set.LANBatchSwaps, SwapDwellSeconds: set.LANSwapDwellSeconds, QueueTimeoutSeconds: set.LANQueueTimeoutSeconds}
	cfg.Listen = gatewayListen(set)
	if set.LANShare {
		if err := validLANAddress(set.LANAddress); err != nil {
			return service.GatewayConfig{}, err
		}
		port := set.LANPort
		if port == 0 {
			port = 8081
		}
		if port < 1 || port > 65535 {
			return service.GatewayConfig{}, fmt.Errorf("invalid LAN port %d", port)
		}
	}
	ids := make([]string, 0, len(s.keys))
	for id := range s.keys {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		key := s.keys[id]
		info := LANKeyInfo{ID: id}
		for _, item := range set.LANKeys {
			if item.ID == id {
				info = item
				break
			}
		}
		hash, err := langateway.HashKey(key, info.Label, info.Last4)
		if err != nil {
			return service.GatewayConfig{}, err
		}
		hash.ID = id
		hash.Priority = langateway.Priority(info.Priority)
		hash.MaxInFlight = info.MaxInFlight
		hash.TokensPerDay, hash.RequestsPerMinute, hash.ConcurrentRequests = info.TokensPerDay, info.RequestsPerMinute, info.ConcurrentRequests
		cfg.KeyHashes = append(cfg.KeyHashes, hash)
	}
	return cfg, nil
}

func (s *LANService) schedulerConfig(set Settings, source langateway.RuntimeSource) *langateway.SchedulerConfig {
	dwell := time.Duration(set.LANSwapDwellSeconds) * time.Second
	timeout := time.Duration(set.LANQueueTimeoutSeconds) * time.Second
	return &langateway.SchedulerConfig{
		Source: source, BatchSwaps: set.LANBatchSwaps, Dwell: dwell, QueueTimeout: timeout,
		Log: func(event langateway.SchedulerEvent) {
			if message := langateway.FormatSchedulerEvent(event); message != "" {
				logEvent("", logstore.Info, "%s", message)
			}
		},
	}
}

func gatewayListen(set Settings) string {
	port := set.LANPort
	if port == 0 {
		port = 8081
	}
	return net.JoinHostPort(set.LANAddress, fmt.Sprintf("%d", port))
}

func validLANAddress(address string) error {
	if address == "" {
		return errors.New("choose a network interface before enabling LAN sharing")
	}
	ip := net.ParseIP(address)
	if ip == nil || ip.To4() == nil {
		return fmt.Errorf("LAN address must be an IPv4 address: %q", address)
	}
	return nil
}

// Status is intentionally small; the actual key material never crosses into
// the frontend.
func (s *LANService) Status() LANStatus {
	set := s.settings.get()
	status := LANStatus{URL: clientLANURL(set)}
	if s.remoteOwned() {
		client := s.sup.serviceClient()
		if client == nil {
			status.Error = service.ErrUnavailable.Error()
			return status
		}
		// Polled in the background: a hung service must not block shutdown.
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		remote, err := client.GatewayStatus(ctx)
		if err != nil {
			status.Error = err.Error()
			return status
		}
		s.addGatewayHits(remote.Hits)
		status.Running, status.Error = remote.Running, remote.Error
		status.Queue = append([]langateway.QueueEntry(nil), remote.Queue...)
		status.Usage = append([]langateway.KeyUsage(nil), remote.Usage...)
		if remote.URL != "" {
			status.URL = remote.URL
		}
		if set.LANShare && !status.Running && status.Error == "" {
			status.Error = "LAN sharing is not running"
		}
		return status
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loadErr != nil {
		status.Error = "encrypted LAN API keys could not be read"
	}
	if s.gateway != nil {
		status.Running = true
		status.Queue = s.gateway.Queue()
		status.Usage = s.gateway.Usage()
	} else if set.LANShare && status.Error == "" {
		status.Error = "LAN sharing is not running"
		if s.lastErr != nil {
			status.Error += ": " + s.lastErr.Error()
		}
	}
	return status
}

func (s *LANService) addGatewayHits(hits []service.GatewayHit) {
	for _, hit := range hits {
		if hit.ClientIP != "" && hit.Label != "" && !hit.At.IsZero() {
			s.hits.add(lanHit{ip: hit.ClientIP, label: hit.Label, at: hit.At})
		}
	}
}

func (s *LANService) startGatewayPoll(parent context.Context) {
	s.mu.Lock()
	if s.pollCancel != nil {
		s.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(parent)
	s.pollCancel = cancel
	s.pollWG.Add(1)
	s.mu.Unlock()
	go func() {
		defer s.pollWG.Done()
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			_ = s.Status()
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	}()
}

func (s *LANService) stopGatewayPoll() {
	s.mu.Lock()
	cancel := s.pollCancel
	s.pollCancel = nil
	s.mu.Unlock()
	if cancel != nil {
		cancel()
		s.pollWG.Wait()
	}
}

func clientLANURL(set Settings) string {
	port := set.LANPort
	if port == 0 {
		port = 8081
	}
	if set.LANAddress == "" {
		return ""
	}
	return "http://" + net.JoinHostPort(set.LANAddress, fmt.Sprintf("%d", port)) + "/v1"
}

// Interfaces lists usable IPv4 addresses and adds an explicit all-interface
// choice only after the safer per-interface choices.
func (s *LANService) Interfaces() ([]LANInterface, error) {
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	var out []LANInterface
	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 {
			continue // a disconnected adapter would never get traffic
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			ip, _, err := net.ParseCIDR(addr.String())
			if err != nil || ip.To4() == nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
				continue
			}
			out = append(out, LANInterface{Name: iface.Name, Address: ip.To4().String()})
		}
	}
	out = append(out, LANInterface{Name: "All interfaces (explicit)", Address: "0.0.0.0"})
	return out, nil
}

func (s *LANService) ListKeys() []LANKeyInfo {
	set := s.settings.get()
	out := append([]LANKeyInfo(nil), set.LANKeys...)
	for i := range out {
		if out[i].Priority != string(langateway.PriorityLow) && out[i].Priority != string(langateway.PriorityHigh) {
			out[i].Priority = string(langateway.PriorityNormal)
		}
		if out[i].MaxInFlight <= 0 {
			out[i].MaxInFlight = langateway.DefaultKeyMaxInFlight
		}
	}
	return out
}

func (s *LANService) GenerateKey(label string) (LANKeyCreated, error) {
	label = strings.TrimSpace(label)
	if label == "" {
		label = "Unnamed key"
	}
	secretBytes := make([]byte, 32)
	idBytes := make([]byte, 12)
	if _, err := rand.Read(secretBytes); err != nil {
		return LANKeyCreated{}, err
	}
	if _, err := rand.Read(idBytes); err != nil {
		return LANKeyCreated{}, err
	}
	key := "ps-" + base64.RawURLEncoding.EncodeToString(secretBytes)
	info := LANKeyInfo{ID: base64.RawURLEncoding.EncodeToString(idBytes), Label: label, Last4: key[len(key)-4:], Priority: string(langateway.PriorityNormal), MaxInFlight: langateway.DefaultKeyMaxInFlight}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loadErr != nil {
		return LANKeyCreated{}, s.loadErr
	}
	old := cloneKeys(s.keys)
	s.keys[info.ID] = key
	if err := saveLANKeys(s.keys); err != nil {
		s.keys = old
		return LANKeyCreated{}, err
	}
	if _, err := s.settings.update(func(set *Settings) { set.LANKeys = append(set.LANKeys, info) }); err != nil {
		s.keys = old
		_ = saveLANKeys(old)
		return LANKeyCreated{}, err
	}
	if s.settings.get().LANShare || s.remoteOwned() {
		if err := s.applyLocked(); err != nil {
			logEvent("", logstore.Warn, "LAN API key saved, but the gateway is not running: %v", err)
		}
	}
	return LANKeyCreated{Info: info, Key: key}, nil
}

// lanKeyFilename keeps the suggested name usable on Windows and prevents a
// label from turning into a path. A blank or entirely unsafe label gets the
// short default name.
func lanKeyFilename(label string) string {
	var safe strings.Builder
	hasSafeChar := false
	for _, r := range strings.TrimSpace(label) {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			hasSafeChar = true
			safe.WriteRune(r)
		case r == ' ', r == '-', r == '_', r == '.':
			hasSafeChar = true
			safe.WriteRune(r)
		default:
			safe.WriteByte('_')
		}
	}
	name := strings.Trim(safe.String(), " .")
	// Keep the name well under Windows' 255-character limit. Only ASCII is
	// written above, so cutting bytes can't split a character.
	if len(name) > 64 {
		name = strings.TrimRight(name[:64], " .")
	}
	if !hasSafeChar || name == "" {
		return "packstring-key.txt"
	}
	return "packstring-key-" + name + ".txt"
}

func writeLANKeyFile(path, key string) error {
	if err := validateLANKeyForFile(key); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(key+"\n"), 0o600)
}

// SaveKey asks for a destination only after the key has been generated. An
// empty path is the normal result when the user cancels the dialog.
func (s *LANService) SaveKey(label, key string) (string, error) {
	if err := validateLANKeyForFile(key); err != nil {
		return "", err
	}
	path, err := application.Get().Dialog.SaveFile().
		SetMessage("Choose where to save the LAN API key").
		SetFilename(lanKeyFilename(label)).
		AddFilter("Text file", "*.txt").PromptForSingleSelection()
	if err != nil || path == "" {
		return "", err
	}
	if err := writeLANKeyFile(path, key); err != nil {
		return "", err
	}
	return path, nil
}

// Kept separate so SaveKey's dialog path stays thin and the file contract is
// easy to exercise without starting Wails.
func validateLANKeyForFile(key string) error {
	if key == "" {
		return errors.New("LAN API key is empty")
	}
	if strings.ContainsAny(key, "\r\n") {
		return errors.New("LAN API key contains a line break")
	}
	return nil
}

// SaveKeySettings changes scheduling metadata only; the encrypted key does
// not need to be rewritten.
func (s *LANService) SaveKeySettings(id, priority string, maxInFlight int, tokensPerDay int64, requestsPerMinute, concurrentRequests int) error {
	priority = string(langateway.Priority(priority))
	settings := langateway.KeySettings{Priority: langateway.Priority(priority), MaxInFlight: maxInFlight, TokensPerDay: tokensPerDay, RequestsPerMinute: requestsPerMinute, ConcurrentRequests: concurrentRequests}
	settings = normalizeLANKeySettings(settings)
	s.mu.Lock()
	defer s.mu.Unlock()
	found := false
	set, err := s.settings.update(func(cur *Settings) {
		for i := range cur.LANKeys {
			if cur.LANKeys[i].ID == id {
				found = true
				cur.LANKeys[i].Priority = string(settings.Priority)
				cur.LANKeys[i].MaxInFlight = settings.MaxInFlight
				cur.LANKeys[i].TokensPerDay = settings.TokensPerDay
				cur.LANKeys[i].RequestsPerMinute = settings.RequestsPerMinute
				cur.LANKeys[i].ConcurrentRequests = settings.ConcurrentRequests
			}
		}
	})
	if err != nil {
		return err
	}
	if !found {
		return errors.New("LAN API key not found")
	}
	if set.LANShare || s.remoteOwned() {
		return s.applyLocked()
	}
	return nil
}

func normalizeLANKeySettings(settings langateway.KeySettings) langateway.KeySettings {
	if settings.Priority != langateway.PriorityLow && settings.Priority != langateway.PriorityHigh {
		settings.Priority = langateway.PriorityNormal
	}
	if settings.MaxInFlight <= 0 {
		settings.MaxInFlight = langateway.DefaultKeyMaxInFlight
	}
	if settings.MaxInFlight > 100 {
		settings.MaxInFlight = 100
	}
	if settings.TokensPerDay < 0 {
		settings.TokensPerDay = 0
	}
	if settings.RequestsPerMinute < 0 {
		settings.RequestsPerMinute = 0
	}
	if settings.ConcurrentRequests < 0 {
		settings.ConcurrentRequests = 0
	}
	if settings.RequestsPerMinute > 100000 {
		settings.RequestsPerMinute = 100000
	}
	if settings.ConcurrentRequests > 1000 {
		settings.ConcurrentRequests = 1000
	}
	return settings
}

// SaveScheduling updates queue policy and restarts only the gateway.
func (s *LANService) SaveScheduling(batch bool, dwellSeconds, timeoutSeconds int) error {
	if dwellSeconds < 0 || timeoutSeconds < 1 {
		return errors.New("invalid LAN scheduling values")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.settings.update(func(set *Settings) {
		set.LANBatchSwaps, set.LANSwapDwellSeconds, set.LANQueueTimeoutSeconds = batch, dwellSeconds, timeoutSeconds
	}); err != nil {
		return err
	}
	return s.applyLocked()
}

func (s *LANService) RevokeKey(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.keys[id]; !ok {
		return errors.New("LAN API key not found")
	}
	old := cloneKeys(s.keys)
	delete(s.keys, id)
	if err := saveLANKeys(s.keys); err != nil {
		s.keys = old
		return err
	}
	set, err := s.settings.update(func(set *Settings) {
		filtered := make([]LANKeyInfo, 0, len(set.LANKeys))
		for _, info := range set.LANKeys {
			if info.ID != id {
				filtered = append(filtered, info)
			}
		}
		set.LANKeys = filtered
		if len(s.keys) == 0 {
			// Sharing needs a key, so revoking the last one turns it off
			// rather than leaving sharing "on" with a gateway that can't
			// start and reporting the revoke as failed (#128).
			set.LANShare = false
		}
	})
	if err != nil {
		s.keys = old
		_ = saveLANKeys(old)
		return err
	}
	if set.LANShare || s.remoteOwned() {
		return s.applyLocked()
	}
	return nil
}

func cloneKeys(keys map[string]string) map[string]string {
	copy := make(map[string]string, len(keys))
	for id, key := range keys {
		copy[id] = key
	}
	return copy
}

func (s *LANService) FirewallStatus() (bool, error) {
	return firewall.Exists()
}

func (s *LANService) AddFirewallRule() error {
	port := s.settings.get().LANPort
	if port == 0 {
		port = 8081
	}
	// netsh allows several rules with one name, so an existing rule is moved
	// to the current port rather than duplicated.
	op, verb := firewall.Add, "added"
	if exists, err := firewall.Exists(); err == nil && exists {
		op, verb = firewall.SetPort, "updated"
	}
	if err := op(port); err != nil {
		return err
	}
	logEvent("", logstore.Info, "Firewall rule %q %s: TCP %d, private networks, local subnet only", firewall.RuleName, verb, port)
	return nil
}

func (s *LANService) RemoveFirewallRule() error {
	if err := firewall.Remove(); err != nil {
		return err
	}
	logEvent("", logstore.Info, "Firewall rule %q removed", firewall.RuleName)
	return nil
}

// FirewallInfo tells the LAN panel which firewall decides inbound access.
// When a third-party firewall is on, Windows Firewall rules don't apply and
// the panel says what to allow in that product instead (#127).
type FirewallInfo struct {
	ThirdParty []string `json:"thirdParty"`
	Program    string   `json:"program"`
}

func (s *LANService) FirewallInfo() FirewallInfo {
	var info FirewallInfo
	if products, err := firewall.Products(); err == nil {
		for _, p := range products {
			if p.Enabled {
				info.ThirdParty = append(info.ThirdParty, p.Name)
			}
		}
	}
	// In service mode the gateway runs inside the installed service copy.
	if s.remoteOwned() {
		info.Program, _ = service.ExePath()
	} else {
		info.Program, _ = os.Executable()
	}
	return info
}
