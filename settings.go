package main

import (
	"encoding/json"
	"errors"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"github.com/packstring/packstring/internal/gpu"
	"github.com/packstring/packstring/internal/power"
	"github.com/packstring/packstring/internal/supervisor"
)

// Settings are the app's own preferences (not llama-swap's config.yaml).
// Stored at %APPDATA%\Packstring\settings.json.
type Settings struct {
	LlamaSwapPath     string   `json:"llamaSwapPath"` // empty = auto-discover
	ConfigPath        string   `json:"configPath"`    // empty = %APPDATA%\Packstring\config.yaml
	Listen            string   `json:"listen"`        // empty = 127.0.0.1:8080
	AutoStart         bool     `json:"autoStart"`     // start llama-swap when the app opens
	GamingMode        bool     `json:"gamingMode"`
	GamingModels      []string `json:"gamingModels,omitempty"`
	GamingRestoring   bool     `json:"gamingRestoring,omitempty"`
	GamingMessage     string   `json:"gamingMessage,omitempty"`
	RestoreLastModels bool     `json:"restoreLastModels"` // service restores its last loaded models

	// LAN sharing keeps llama-swap loopback-only and exposes a small, keyed
	// gateway on the selected address.
	LANShare               bool         `json:"lanShare"`
	LANAddress             string       `json:"lanAddress"`
	LANPort                int          `json:"lanPort"`
	LANKeys                []LANKeyInfo `json:"lanKeys"`
	LANBatchSwaps          bool         `json:"lanBatchSwaps"`
	LANSwapDwellSeconds    int          `json:"lanSwapDwellSeconds"`
	LANQueueTimeoutSeconds int          `json:"lanQueueTimeoutSeconds"`

	// Model library: folders scanned for .gguf files and the user's own
	// llama-server builds. LM Studio's download folder and builds are added
	// automatically while LM Studio is installed, unless SkipLMStudio.
	ModelDirs             []string                 `json:"modelDirs"`
	Backends              []string                 `json:"backends"`
	SkipLMStudio          bool                     `json:"skipLMStudio"`
	PinnedModels          []string                 `json:"pinnedModels"` // model IDs that should keep their current build
	ModelBuildPins        map[string]ModelBuildPin `json:"modelBuildPins,omitempty"`
	UseBenchmarkSelection bool                     `json:"useBenchmarkSelection"` // choose builds from comparable benchmark results

	// Zoom is the text/UI size, 1 = 100 %. 0 means 100 %.
	Zoom float64 `json:"zoom"`

	// ShowHistoryBodies is deliberately off by default because captures contain
	// the user's prompts and model responses.
	ShowHistoryBodies bool `json:"showHistoryBodies"`

	// HFUser is the Hugging Face account name of the saved token, for
	// display. The token itself is stored encrypted in hf-token.bin.
	HFUser string `json:"hfUser"`

	// Inverted so an omitted value keeps the existing behaviour: load README images.
	HideReadmeImages bool `json:"hideReadmeImages"`

	// Profiles are Packstring's named sets of models to load together. They do
	// not replace llama-swap groups, which control what stays resident there.
	Profiles  []Profile              `json:"profiles"`
	Schedules []ProfileScheduleEntry `json:"schedules"`

	// DeviceIdentities remembers what each explicit model device meant when it
	// was placed. The nested keys are model ID, then llama.cpp device name.
	DeviceIdentities map[string]map[string]gpu.Identity `json:"deviceIdentities,omitempty"`

	// GPUPreferences is keyed by gpu.IdentityKey, never by the volatile
	// adapter index. Missing entries use the safe defaults.
	GPUPreferences          map[string]GPUPreference  `json:"gpuPreferences,omitempty"`
	PowerApplyAutomatically bool                      `json:"powerApplyAutomatically"`
	PowerProfiles           map[string]power.Profiles `json:"powerProfiles,omitempty"`

	// Explore remembers the last search filters so returning to the tab is quick.
	ExploreTask    string `json:"exploreTask"`
	ExploreMoeOnly bool   `json:"exploreMoeOnly"`

	// Installer preferences are deliberately separate from the llama-swap
	// settings: the first-run card is only for the per-user Packstring copy.
	InstallDismissed bool `json:"installDismissed"`
	// UpdateDismissedVersion silences the update offer for one running
	// version only, so the next release asks again.
	UpdateDismissedVersion string   `json:"updateDismissedVersion,omitempty"`
	CreatedShortcuts       []string `json:"createdShortcuts,omitempty"`
}

// GPUPreference is the user's per-adapter placement policy.
type GPUPreference struct {
	HeadroomMiB     int  `json:"headroomMiB"`
	AllowIntegrated bool `json:"allowIntegrated"`
}

// ModelBuildPin is optional so older settings continue to follow the lane's
// current build. LastGoodPath is updated only after a load and quality check.
type ModelBuildPin struct {
	BuildPath           string `json:"buildPath"`
	BuildNumber         string `json:"buildNumber,omitempty"`
	BuildFlavor         string `json:"buildFlavor,omitempty"`
	LastGoodPath        string `json:"lastGoodPath,omitempty"`
	LastGoodBuildNumber string `json:"lastGoodBuildNumber,omitempty"`
	LastGoodBuildFlavor string `json:"lastGoodBuildFlavor,omitempty"`
}

// LANKeyInfo is metadata only. The key is encrypted outside settings.json.
type LANKeyInfo struct {
	ID                 string `json:"id"`
	Label              string `json:"label"`
	Last4              string `json:"last4"`
	Priority           string `json:"priority"`
	MaxInFlight        int    `json:"maxInFlight"`
	TokensPerDay       int64  `json:"tokensPerDay,omitempty"`
	RequestsPerMinute  int    `json:"requestsPerMinute,omitempty"`
	ConcurrentRequests int    `json:"concurrentRequests,omitempty"`
}

func defaultSettings() Settings {
	return Settings{AutoStart: true, RestoreLastModels: true, LANPort: 8081, LANBatchSwaps: true, LANSwapDwellSeconds: 120, LANQueueTimeoutSeconds: 180, UseBenchmarkSelection: true}
}

type settingsStore struct {
	mu   sync.Mutex
	path string
	s    Settings
}

func appDataDir() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "Packstring"), nil
}

func loadSettings() (*settingsStore, error) {
	dir, err := appDataDir()
	if err != nil {
		return nil, err
	}
	st := &settingsStore{path: filepath.Join(dir, "settings.json")}
	return st, st.load()
}

// load reads the settings file over the defaults; a missing file is fine.
func (st *settingsStore) load() error {
	b, err := os.ReadFile(st.path) // outside the lock: no need to hold it for I/O
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.s = defaultSettings()
	if b == nil {
		return nil
	}
	return json.Unmarshal(b, &st.s)
}

func (st *settingsStore) get() Settings {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.s
}

// update changes settings under the lock and saves them, so two changes at
// once (say a download adding its folder while the text size changes) can't
// overwrite each other the way get-modify-set can.
func (st *settingsStore) update(fn func(*Settings)) (Settings, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	s := st.s
	// Copy-on-write for the maps: get hands out st.s by value, which shares
	// them, so fn writing into them in place would race with readers (a
	// fatal concurrent map read and write).
	s.DeviceIdentities = cloneDeviceIdentities(s.DeviceIdentities)
	s.GPUPreferences = maps.Clone(s.GPUPreferences)
	s.PowerProfiles = maps.Clone(s.PowerProfiles)
	s.ModelBuildPins = maps.Clone(s.ModelBuildPins)
	// Slices of structs share their array too: fn editing LANKeys[i] in place
	// would race with readers holding an earlier copy.
	s.LANKeys = slices.Clone(s.LANKeys)
	fn(&s)
	if err := st.writeLocked(s); err != nil {
		return st.s, err
	}
	return s, nil
}

func defaultGPUPreference(_ gpu.GPU) GPUPreference {
	return GPUPreference{HeadroomMiB: 1536, AllowIntegrated: false}
}

func (st *settingsStore) gpuPreference(g gpu.GPU) GPUPreference {
	p := defaultGPUPreference(g)
	if st == nil {
		return p
	}
	set := st.get()
	if saved, ok := set.GPUPreferences[gpu.IdentityKey(gpu.IdentityOf(g))]; ok {
		if saved.HeadroomMiB > 0 {
			p.HeadroomMiB = saved.HeadroomMiB
		}
		p.AllowIntegrated = saved.AllowIntegrated
	}
	return p
}

func cloneDeviceIdentities(m map[string]map[string]gpu.Identity) map[string]map[string]gpu.Identity {
	if m == nil {
		return nil
	}
	out := make(map[string]map[string]gpu.Identity, len(m))
	for id, names := range m {
		out[id] = maps.Clone(names)
	}
	return out
}

func (st *settingsStore) writeLocked(s Settings) error {
	if err := os.MkdirAll(filepath.Dir(st.path), 0o755); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(s, "", "  ")
	tmp := st.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, st.path); err != nil {
		return err
	}
	st.s = s
	return nil
}

// starterConfig is written when the user has no config yet. It has no models,
// so llama-swap starts and serves its UI, and models are added from Packstring.
const starterConfig = `# llama-swap configuration, created by Packstring.
# Edit by hand or from Packstring; comments are preserved.
# Reference: https://github.com/mostlygeek/llama-swap/blob/main/config.example.yaml

healthCheckTimeout: 300

models: {}
`

// resolveConfigPath returns the config path to use, creating a starter file if needed.
func resolveConfigPath(s Settings) (string, error) {
	p := s.ConfigPath
	if p == "" {
		dir, err := appDataDir()
		if err != nil {
			return "", err
		}
		p = filepath.Join(dir, "config.yaml")
	}
	if _, err := os.Stat(p); errors.Is(err, os.ErrNotExist) && s.ConfigPath == "" {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return "", err
		}
		if err := os.WriteFile(p, []byte(starterConfig), 0o644); err != nil {
			return "", err
		}
	}
	return p, nil
}

func listenOrDefault(s Settings) string {
	if s.Listen == "" {
		return supervisor.DefaultListen
	}
	host, _, err := net.SplitHostPort(s.Listen)
	if err != nil || !isLoopbackHost(host) {
		return supervisor.DefaultListen
	}
	return s.Listen
}

func isLoopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
