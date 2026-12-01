// Package hostapi defines the versioned, read-only contract shared by a
// Packstring agent and its clients. It has no transport or platform code.
package hostapi

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	APIPrefix  = "/admin/api/v1"
	InfoPath   = APIPrefix + "/info"
	HealthPath = APIPrefix + "/health"
	GPUsPath   = APIPrefix + "/gpus"
	LanesPath  = APIPrefix + "/lanes"
	ModelsPath = APIPrefix + "/models"
	LogsPath   = APIPrefix + "/logs"
	PowerPath  = APIPrefix + "/power"
	// SessionPath tells a client its own device ID and scope.
	SessionPath = APIPrefix + "/session"
	// ActionsPath takes POSTed model actions from control-scope devices.
	ActionsPath = APIPrefix + "/actions"

	// APIMin and APIMax describe the first contract version implemented here.
	APIMin = 1
	APIMax = 1

	// DefaultStalenessThreshold is deliberately short enough for a polling UI
	// to distinguish a live host from an interrupted agent.
	DefaultStalenessThreshold = 15 * time.Second
)

// SnapshotMeta is present on every response-shaped snapshot.
type SnapshotMeta struct {
	HostID             string    `json:"hostId"`
	AgentVersion       string    `json:"agentVersion"`
	ObservedAt         time.Time `json:"observedAt"`
	SnapshotGeneration uint64    `json:"snapshotGeneration"`
}

// Info describes the host agent and the API versions it can serve.
type Info struct {
	SnapshotMeta
	DisplayName  string   `json:"displayName"`
	OS           string   `json:"os"`
	APIMin       int      `json:"apiMin"`
	APIMax       int      `json:"apiMax"`
	Capabilities []string `json:"capabilities"`
}

type HealthState string

const (
	StateHealthy      HealthState = "healthy"
	StateStarting     HealthState = "starting"
	StateStopped      HealthState = "stopped"
	StateFailed       HealthState = "failed"
	StateUnknown      HealthState = "unknown"
	StateDisconnected HealthState = "disconnected"
)

// Health keeps the agent, llama-swap, and inference gateway states separate.
type Health struct {
	SnapshotMeta
	Agent     HealthState `json:"agent"`
	LlamaSwap HealthState `json:"llamaSwap"`
	Gateway   HealthState `json:"gateway"`
	LastError string      `json:"lastError,omitempty"`
}

type GPUs struct {
	SnapshotMeta
	GPUs []GPU `json:"gpus"`
	// SampleError says why live samples are missing or partial when the
	// adapters could still be listed. With no samples at all each GPU reports
	// available: false; with partial ones, the missing values' own
	// *Available flags are false.
	SampleError string `json:"sampleError,omitempty"`
}

type GPU struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Vendor     string    `json:"vendor"`
	TotalMiB   int       `json:"totalMiB"`
	Integrated bool      `json:"integrated"`
	Available  bool      `json:"available"`
	Sample     GPUSample `json:"sample"`
}

type GPUSample struct {
	ObservedAt      time.Time `json:"observedAt"`
	UsedMiB         int       `json:"usedMiB"`
	FreeMiB         int       `json:"freeMiB"`
	MemoryAvailable bool      `json:"memoryAvailable"`
	UtilPct         int       `json:"utilPct"`
	UtilAvailable   bool      `json:"utilAvailable"`
	TempC           int       `json:"tempC"`
	TempAvailable   bool      `json:"tempAvailable"`
	PowerW          float64   `json:"powerW"`
	PowerAvailable  bool      `json:"powerAvailable"`
}

type Lanes struct {
	SnapshotMeta
	Lanes    []Lane      `json:"lanes"`
	Split    []LaneModel `json:"split"`
	Unpinned []LaneModel `json:"unpinned"`
}

type Lane struct {
	GPU         GPURef      `json:"gpu"`
	Models      []LaneModel `json:"models"`
	PoolMiB     int         `json:"poolMiB"`
	PlannedMiB  int         `json:"plannedMiB"`
	RealFreeMiB int         `json:"realFreeMiB"`
}

type GPURef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type LaneModel struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	GPUIDs       []string `json:"gpuIds"`
	Backend      string   `json:"backend"`
	State        string   `json:"state"`
	Notes        []string `json:"notes"`
	LoadStage    string   `json:"loadStage"`
	EstimatedMiB int      `json:"estimatedMiB"`
	MeasuredMiB  int      `json:"measuredMiB"`
}

type Models struct {
	SnapshotMeta
	Models []Model `json:"models"`
}

type ModelStatus string

const (
	ModelReady   ModelStatus = "ready"
	ModelLoading ModelStatus = "loading"
	ModelStopped ModelStatus = "stopped"
	ModelFailed  ModelStatus = "failed"
	ModelUnknown ModelStatus = "unknown"
)

type Model struct {
	ID               string      `json:"id"`
	Name             string      `json:"name"`
	Aliases          []string    `json:"aliases"`
	Status           ModelStatus `json:"status"`
	Ready            bool        `json:"ready"`
	InferenceBaseURL string      `json:"inferenceBaseUrl"`
	// InferenceURLNote says why InferenceBaseURL is empty (not configured,
	// refused, or the address isn't on this host), so the GUI can show it.
	InferenceURLNote string `json:"inferenceUrlNote,omitempty"`
}

type Logs struct {
	SnapshotMeta
	Entries   []LogEntry `json:"entries"`
	Truncated bool       `json:"truncated"`
}

type LogEntry struct {
	Time   time.Time `json:"time"`
	Source string    `json:"source"`
	Model  string    `json:"model,omitempty"`
	Level  string    `json:"level"`
	Text   string    `json:"text"`
}

// Agent is the transport-independent headless boundary. Implementations may
// use a local service, a Linux daemon, or a future read-only HTTP adapter.
type Agent interface {
	Info() (Info, error)
	Health() (Health, error)
	GPUs() (GPUs, error)
	Lanes() (Lanes, error)
	Models() (Models, error)
	Logs() (Logs, error)
}

type Negotiation struct {
	Compatible          bool
	ClientAPI           int
	UsableCapabilities  []string
	UnknownCapabilities []string
	Reason              string
}

// Negotiate chooses one API version in the overlap and ignores capabilities
// the client does not know, preserving forward compatibility.
func Negotiate(info Info, clientMin, clientMax int, supported []string) Negotiation {
	n := Negotiation{}
	if clientMin <= 0 || clientMax < clientMin || info.APIMin <= 0 || info.APIMax < info.APIMin {
		n.Reason = "invalid API compatibility range"
		return n
	}
	min, max := max(clientMin, info.APIMin), min(clientMax, info.APIMax)
	if min > max {
		n.Reason = fmt.Sprintf("API ranges do not overlap: client %d-%d, host %d-%d", clientMin, clientMax, info.APIMin, info.APIMax)
		return n
	}
	n.Compatible, n.ClientAPI = true, max
	known := map[string]bool{}
	for _, capability := range supported {
		known[capability] = true
	}
	for _, capability := range info.Capabilities {
		if known[capability] {
			n.UsableCapabilities = append(n.UsableCapabilities, capability)
		} else {
			n.UnknownCapabilities = append(n.UnknownCapabilities, capability)
		}
	}
	return n
}

// Freshness reports whether a snapshot may still be shown as live. A missing
// observation or a non-positive threshold is unknown, not stale.
type Freshness string

const (
	Fresh   Freshness = "fresh"
	Stale   Freshness = "stale"
	Unknown Freshness = "unknown"
)

func SnapshotFreshness(snapshot SnapshotMeta, now time.Time, threshold time.Duration) Freshness {
	if snapshot.SnapshotGeneration == 0 || snapshot.ObservedAt.IsZero() || now.IsZero() || threshold <= 0 || snapshot.ObservedAt.After(now) {
		return Unknown
	}
	if now.Sub(snapshot.ObservedAt) > threshold {
		return Stale
	}
	return Fresh
}

var ErrInvalidHostID = errors.New("invalid Packstring host ID")

// LoadOrCreateHostID persists a random identity once. The path is injected so
// tests never touch real application data.
func LoadOrCreateHostID(path string) (string, error) {
	return loadOrCreateHostID(path, rand.Reader)
}

func loadOrCreateHostID(path string, source io.Reader) (string, error) {
	if path == "" {
		return "", errors.New("host ID path is empty")
	}
	if b, err := os.ReadFile(path); err == nil {
		id := strings.TrimSpace(string(b))
		if validHostID(id) {
			return id, nil
		}
		return "", ErrInvalidHostID
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	var raw [16]byte
	if _, err := io.ReadFull(source, raw[:]); err != nil {
		return "", fmt.Errorf("generate host ID: %w", err)
	}
	id := hex.EncodeToString(raw[:])
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(id+"\n"), 0o600); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, path); err != nil {
		if existing, readErr := os.ReadFile(path); readErr == nil {
			_ = os.Remove(tmp)
			id := strings.TrimSpace(string(existing))
			if validHostID(id) {
				return id, nil
			}
		}
		_ = os.Remove(tmp)
		return "", err
	}
	return id, nil
}

func validHostID(id string) bool {
	if len(id) != 32 {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil
}
