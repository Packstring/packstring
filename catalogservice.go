package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/packstring/packstring/internal/companion"
	"github.com/packstring/packstring/internal/configstore"
	"github.com/packstring/packstring/internal/hostapi"
	"github.com/packstring/packstring/internal/lanes"
	"github.com/packstring/packstring/internal/supervisor"
	"github.com/packstring/packstring/internal/swapclient"
)

// The combined model catalog (#25, decision 3): every model on this PC and on
// each paired host, with the host it runs on and the OpenAI-compatible base
// URL a LAN client uses for it. It is read-only; each URL reaches only its
// own agent or llama-swap peer.

// Catalog host states.
const (
	CatalogHostOnline     = "online"     // agent and llama-swap answer
	CatalogHostSwapDown   = "swap-down"  // reachable, but llama-swap isn't running
	CatalogHostOffline    = "offline"    // couldn't read the host
	CatalogHostConnecting = "connecting" // the first read hasn't finished yet
	CatalogHostPairing    = "needs-pairing"
)

const localCatalogHostID = "local"

// CatalogHost is one machine in the catalog.
type CatalogHost struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Local bool   `json:"local"`
	State string `json:"state"`
	// Error says why the host is not online, in words for the owner.
	Error     string    `json:"error,omitempty"`
	FetchedAt time.Time `json:"fetchedAt"`
	// CachedAt is set when the models shown are the last ones read from a
	// host that can't be read now.
	CachedAt         time.Time `json:"cachedAt,omitempty"`
	InferenceBaseURL string    `json:"inferenceBaseUrl"`
	// InferenceURLNote says why there is no URL, or what using it needs.
	InferenceURLNote  string    `json:"inferenceUrlNote,omitempty"`
	ModelCount        int       `json:"modelCount"`
	Source            string    `json:"source"`
	PeerLastFetchedAt time.Time `json:"peerLastFetchedAt,omitempty"`
	PeerLastAttempt   time.Time `json:"peerLastAttempt,omitempty"`
	PeerTruncated     bool      `json:"peerTruncated,omitempty"`
	PeerDropped       int       `json:"peerDropped,omitempty"`
}

// CatalogModel is one model on one host.
type CatalogModel struct {
	HostID    string   `json:"hostId"`
	HostLabel string   `json:"hostLabel"`
	Local     bool     `json:"local"`
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Aliases   []string `json:"aliases"`
	// Status is the model's own state; "unavailable" when its host can't
	// serve it right now.
	Status string `json:"status"`
	// Available is true when a request to InferenceBaseURL can reach it
	// (llama-swap loads a stopped model on demand).
	Available        bool     `json:"available"`
	Backend          string   `json:"backend"`
	GPUs             []string `json:"gpus"`
	InferenceBaseURL string   `json:"inferenceBaseUrl"`
	InferenceURLNote string   `json:"inferenceUrlNote,omitempty"`
	// Source identifies the authority for this row. Agent rows carry richer
	// placement/state data; peer rows come from llama-swap's /v1/models.
	Source   string `json:"source"`
	TargetID string `json:"targetId,omitempty"`
}

type Catalog struct {
	Hosts     []CatalogHost  `json:"hosts"`
	Models    []CatalogModel `json:"models"`
	FetchedAt time.Time      `json:"fetchedAt"`
}

// catalogPart is one host's contribution before merging.
type catalogPart struct {
	Host   CatalogHost
	Models []CatalogModel
}

// mergeCatalog puts this PC first, then hosts by label, and lists models by
// name with the same model on several hosts kept together (this PC first).
func mergeCatalog(parts []catalogPart, now time.Time) Catalog {
	out := Catalog{Hosts: []CatalogHost{}, Models: []CatalogModel{}, FetchedAt: now}
	parts = dedupePeerParts(parts)
	order := map[string]int{}
	sort.SliceStable(parts, func(i, j int) bool {
		a, b := parts[i].Host, parts[j].Host
		if a.Local != b.Local {
			return a.Local
		}
		if la, lb := strings.ToLower(a.Label), strings.ToLower(b.Label); la != lb {
			return la < lb
		}
		return a.ID < b.ID
	})
	for i, p := range parts {
		p.Host.ModelCount = len(p.Models)
		out.Hosts = append(out.Hosts, p.Host)
		order[p.Host.ID] = i
		out.Models = append(out.Models, p.Models...)
	}
	key := func(m CatalogModel) string {
		if m.Name != "" {
			return strings.ToLower(m.Name)
		}
		return strings.ToLower(m.ID)
	}
	sort.SliceStable(out.Models, func(i, j int) bool {
		a, b := out.Models[i], out.Models[j]
		if ka, kb := key(a), key(b); ka != kb {
			return ka < kb
		}
		if a.ID != b.ID {
			return a.ID < b.ID
		}
		return order[a.HostID] < order[b.HostID]
	})
	return out
}

// dedupePeerParts drops peer rows that duplicate a paired agent's richer row.
// A peer may still advertise an extra model, so only identical model IDs are
// removed; the source host remains visible when it has anything unique.
func dedupePeerParts(parts []catalogPart) []catalogPart {
	agentByHost := map[string]map[string]bool{}
	for _, part := range parts {
		if part.Host.Source == "llama-swap-peer" || part.Host.InferenceBaseURL == "" {
			continue
		}
		host := hostPort(part.Host.InferenceBaseURL)
		if host == "" {
			continue
		}
		ids := agentByHost[host]
		if ids == nil {
			ids = map[string]bool{}
			agentByHost[host] = ids
		}
		for _, model := range part.Models {
			ids[strings.ToLower(model.ID)] = true
		}
	}
	out := make([]catalogPart, 0, len(parts))
	for _, part := range parts {
		if part.Host.Source != "llama-swap-peer" {
			out = append(out, part)
			continue
		}
		ids := agentByHost[hostPort(part.Host.InferenceBaseURL)]
		if len(ids) == 0 {
			out = append(out, part)
			continue
		}
		kept := part.Models[:0]
		for _, model := range part.Models {
			if !ids[strings.ToLower(model.ID)] {
				kept = append(kept, model)
			}
		}
		if len(kept) > 0 || len(part.Models) == 0 {
			part.Models = kept
			out = append(out, part)
		}
	}
	return out
}

func hostPort(raw string) string {
	u, err := url.Parse(strings.TrimRight(raw, "/"))
	if err != nil || u.Host == "" {
		return ""
	}
	port := u.Port()
	if port == "" {
		switch strings.ToLower(u.Scheme) {
		case "http":
			port = "80"
		case "https":
			port = "443"
		}
	}
	if port == "" {
		return strings.ToLower(u.Host)
	}
	return strings.ToLower(net.JoinHostPort(u.Hostname(), port))
}

// modelStatus maps a llama-swap state the way the host agent does.
func modelStatus(state, loadErr string) string {
	if loadErr != "" {
		return string(hostapi.ModelFailed)
	}
	switch state {
	case "ready":
		return string(hostapi.ModelReady)
	case "starting", "loading":
		return string(hostapi.ModelLoading)
	case "", "stopped":
		return string(hostapi.ModelStopped)
	default:
		return string(hostapi.ModelUnknown)
	}
}

// localInferenceURL is the URL another machine uses for this PC's models.
// Packstring keeps its own llama-swap on loopback (listenOrDefault), so the
// only way in from the LAN is the LAN-sharing gateway, which needs a key.
func localInferenceURL(set Settings, lan LANStatus) (string, string) {
	if !set.LANShare {
		return "", "llama-swap on this PC listens on " + listenOrDefault(set) + " only. Turn on LAN sharing in Settings to give other machines a URL."
	}
	url, err := hostapi.ValidateInferenceURL(clientLANURL(set))
	if err != nil {
		return "", "LAN sharing's address can't be offered to the LAN: " + err.Error()
	}
	if !lan.Running {
		note := "LAN sharing is on but not running"
		if lan.Error != "" {
			note += ": " + lan.Error
		}
		return url, note + ". Requests need a LAN API key as a Bearer token."
	}
	return url, "Requests need a LAN API key (Settings → LAN sharing) as a Bearer token."
}

// localCatalog turns the lanes view into catalog entries for this PC.
func localCatalog(view LanesView, set Settings, lan LANStatus, now time.Time) catalogPart {
	url, note := localInferenceURL(set, lan)
	host := CatalogHost{ID: localCatalogHostID, Label: "This PC", Local: true, FetchedAt: now,
		InferenceBaseURL: url, InferenceURLNote: note, Source: "packstring-local"}
	switch {
	case view.Error != "":
		host.State, host.Error = CatalogHostSwapDown, view.Error
	case !view.Running:
		host.State, host.Error = CatalogHostSwapDown, "llama-swap isn't running on this PC."
	default:
		host.State = CatalogHostOnline
	}
	names := map[int]string{}
	for _, l := range view.Lanes {
		names[l.GPU.Index] = l.GPU.Name
	}
	var models []CatalogModel
	add := func(m lanes.Model, gpus []string) {
		status := modelStatus(m.State, view.LoadErrors[m.ID])
		if !view.Running {
			status = string(hostapi.ModelStopped)
		}
		models = append(models, CatalogModel{HostID: host.ID, HostLabel: host.Label, Local: true,
			ID: m.ID, Name: m.Name, Aliases: []string{}, Status: status, Available: host.State == CatalogHostOnline && url != "",
			Backend: m.Backend, GPUs: gpus, InferenceBaseURL: url, InferenceURLNote: note,
			Source: "packstring-local", TargetID: m.ID})
	}
	for _, l := range view.Lanes {
		for _, m := range l.Models {
			add(m, []string{l.GPU.Name})
		}
	}
	for _, m := range view.Split {
		var gpus []string
		for _, i := range m.GPUs {
			if n := names[i]; n != "" {
				gpus = append(gpus, n)
			}
		}
		add(m, gpus)
	}
	for _, m := range view.Unpinned {
		add(m, []string{})
	}
	return catalogPart{Host: host, Models: models}
}

// remoteCache is the last good model list of a host, kept so its models stay
// listed (as unavailable) while it can't be read.
type remoteCache struct {
	Models hostapi.Models `json:"models"`
	Lanes  *hostapi.Lanes `json:"lanes,omitempty"`
	// DisplayName is the host's own name (its hostname).
	DisplayName string    `json:"displayName,omitempty"`
	At          time.Time `json:"at"`
}

// remoteLabel names a paired host: its own name, freshest first.
func remoteLabel(saved SavedHost, snap *RemoteSnapshot, cache *remoteCache) string {
	if snap != nil && snap.Info != nil {
		if name := cleanHostName(snap.Info.DisplayName); name != "" {
			return name
		}
	}
	if cache != nil {
		if name := cleanHostName(cache.DisplayName); name != "" {
			return name
		}
	}
	return saved.Label
}

// remoteCatalog builds a paired host's entries. snap is nil while the first
// read is still in progress. It returns the cache to keep.
func remoteCatalog(saved SavedHost, snap *RemoteSnapshot, cache *remoteCache, now time.Time) (catalogPart, *remoteCache) {
	host := CatalogHost{ID: saved.ID, Label: remoteLabel(saved, snap, cache), FetchedAt: now, Source: "packstring-agent"}
	var models *hostapi.Models
	var lanesSnap *hostapi.Lanes
	switch {
	case saved.Problem != "":
		host.State, host.Error = CatalogHostPairing, saved.Problem
	case snap == nil:
		host.State, host.Error = CatalogHostConnecting, "Still connecting over SSH."
	case snap.Error != "":
		host.State, host.Error = CatalogHostOffline, snap.Error
		if snap.ErrorKind == RemoteErrPairing {
			host.State = CatalogHostPairing
		}
	case snap.Models == nil:
		host.State, host.Error = CatalogHostOffline, "The agent couldn't list its models: "+snap.Errors["models"]
	default:
		models, lanesSnap = snap.Models, snap.Lanes
		host.State = CatalogHostOnline
		if snap.Health == nil || snap.Health.LlamaSwap != hostapi.StateHealthy {
			host.State, host.Error = CatalogHostSwapDown, "llama-swap isn't running on this host."
			if snap.Health != nil && snap.Health.LastError != "" {
				host.Error += " " + snap.Health.LastError
			}
		}
		// Lanes failing on its own keeps the previous lanes for backend/GPU.
		if lanesSnap == nil && cache != nil {
			lanesSnap = cache.Lanes
		}
		cache = &remoteCache{Models: *models, Lanes: lanesSnap, At: now}
		if snap.Info != nil {
			cache.DisplayName = snap.Info.DisplayName
		}
	}
	if models == nil && cache != nil {
		models, lanesSnap = &cache.Models, cache.Lanes
		host.CachedAt = cache.At
	}
	online := host.State == CatalogHostOnline

	type placement struct {
		backend string
		gpus    []string
	}
	where := map[string]placement{}
	if lanesSnap != nil {
		names := map[string]string{}
		for _, l := range lanesSnap.Lanes {
			names[l.GPU.ID] = l.GPU.Name
		}
		for _, l := range lanesSnap.Lanes {
			for _, m := range l.Models {
				where[m.ID] = placement{m.Backend, []string{l.GPU.Name}}
			}
		}
		for _, group := range [][]hostapi.LaneModel{lanesSnap.Split, lanesSnap.Unpinned} {
			for _, m := range group {
				var gpus []string
				for _, id := range m.GPUIDs {
					if n := names[id]; n != "" {
						gpus = append(gpus, n)
					} else {
						gpus = append(gpus, id)
					}
				}
				where[m.ID] = placement{m.Backend, gpus}
			}
		}
	}

	var out []CatalogModel
	if models != nil {
		for _, m := range models.Models {
			// Don't pass on whatever a host claims: the same rule as the
			// agent's own check applies here.
			url, note := "", m.InferenceURLNote
			if m.InferenceBaseURL != "" {
				if v, err := hostapi.ValidateInferenceURL(m.InferenceBaseURL); err == nil {
					url, note = v, ""
				} else {
					note = "The host advertised an address Packstring won't offer: " + err.Error()
				}
			} else if note == "" {
				note = "This host's agent doesn't advertise an inference URL (older agent, or inferenceURL isn't set in its agent.yaml)."
			}
			if host.InferenceBaseURL == "" && url != "" {
				host.InferenceBaseURL = url
			}
			if host.InferenceURLNote == "" && url == "" {
				host.InferenceURLNote = note
			}
			status := string(m.Status)
			if !online {
				status = "unavailable"
			}
			p := where[m.ID]
			if p.gpus == nil {
				p.gpus = []string{}
			}
			aliases := append([]string{}, m.Aliases...)
			out = append(out, CatalogModel{HostID: host.ID, HostLabel: host.Label, ID: m.ID, Name: m.Name, Aliases: aliases,
				Status: status, Available: online && url != "", Backend: p.backend, GPUs: p.gpus,
				InferenceBaseURL: url, InferenceURLNote: note, Source: "packstring-agent", TargetID: m.ID})
		}
	}
	return catalogPart{Host: host, Models: out}, cache
}

// localPeerCatalog derives peer model rows from this host's /v1/models list.
// The list contains fully qualified IDs (peerID/modelID); /api/peers only
// supplies status, while config.yaml supplies each peer's proxy URL.
func localPeerCatalog(configured []configstore.PeerSummary, statuses []swapclient.Peer, models []swapclient.Model, now time.Time) []catalogPart {
	statusByID := make(map[string]swapclient.Peer, len(statuses))
	for _, status := range statuses {
		statusByID[status.ID] = status
	}
	known := make(map[string]bool, len(configured))
	for _, peer := range configured {
		known[peer.ID] = true
	}
	modelByPeer := make(map[string][]swapclient.Model)
	for _, model := range models {
		parts := strings.SplitN(model.ID, "/", 2)
		if len(parts) == 2 && known[parts[0]] && parts[1] != "" {
			modelByPeer[parts[0]] = append(modelByPeer[parts[0]], swapclient.Model{ID: parts[1], Name: model.Name, Aliases: model.Aliases})
		}
	}
	out := make([]catalogPart, 0, len(configured))
	for _, peer := range configured {
		base, err := swapclient.NormalizeBaseURL(peer.Proxy)
		hostID := peerHostID(peer.ID, base)
		host := CatalogHost{ID: hostID, Label: peer.ID, State: CatalogHostOffline, FetchedAt: now, Source: "llama-swap-peer"}
		if err != nil {
			host.Error = "configured peer proxy is invalid: " + err.Error()
			out = append(out, catalogPart{Host: host})
			continue
		}
		host.InferenceBaseURL = base + "/v1"
		status, hasStatus := statusByID[peer.ID]
		if hasStatus {
			host.ModelCount = status.Models
			if status.Catalog != nil {
				host.PeerLastFetchedAt = status.Catalog.FetchedAt
				host.PeerLastAttempt = status.Catalog.LastAttempt
				host.PeerTruncated = status.Catalog.Truncated
				host.PeerDropped = status.Catalog.Dropped
				host.Error = status.Catalog.LastError
			}
			if (status.Catalog != nil && status.Catalog.Available) || (status.Catalog == nil && status.Models > 0) {
				host.State = CatalogHostOnline
			} else if host.Error == "" {
				host.Error = "peer catalog is unavailable"
			}
		} else {
			host.Error = "peer status was not returned by llama-swap"
		}
		peerModels := modelByPeer[peer.ID]
		if host.ModelCount == 0 {
			host.ModelCount = len(peerModels)
		}
		rows := make([]CatalogModel, 0, len(peerModels))
		for _, model := range peerModels {
			target := peer.ID + "/" + model.ID
			rows = append(rows, CatalogModel{HostID: hostID, HostLabel: host.Label, ID: model.ID, Name: model.Name,
				Aliases: append([]string(nil), model.Aliases...), Status: string(hostapi.ModelUnknown), Available: host.State == CatalogHostOnline,
				InferenceBaseURL: host.InferenceBaseURL, Source: "llama-swap-peer", TargetID: target})
		}
		out = append(out, catalogPart{Host: host, Models: rows})
	}
	return out
}

func peerHostID(id, base string) string {
	seed := id + "\x00" + base
	sum := sha256.Sum256([]byte(seed))
	return "peer-" + fmt.Sprintf("%x", sum[:8])
}

// CatalogService serves the combined catalog to the GUI.
type CatalogService struct {
	lanes    *LanesService
	lan      *LANService
	sup      *SupervisorService
	settings *settingsStore
	remote   *RemoteHostsService
	now      func() time.Time
	// wait is how long Get waits for a host before showing it as still
	// connecting; its read carries on and the next Get picks it up.
	wait time.Duration

	mu       sync.Mutex
	caches   map[string]*remoteCache
	inflight map[string]*remoteRead
	local    func() LanesView
	snapshot func(id string) (RemoteSnapshot, error)
}

type remoteRead struct {
	done chan struct{}
	snap RemoteSnapshot
	err  error
}

func NewCatalogService(lanesSvc *LanesService, lan *LANService, settings *settingsStore, remote *RemoteHostsService, sup ...*SupervisorService) *CatalogService {
	s := &CatalogService{lanes: lanesSvc, lan: lan, settings: settings, remote: remote, now: time.Now, wait: 12 * time.Second,
		caches: map[string]*remoteCache{}, inflight: map[string]*remoteRead{}}
	if len(sup) > 0 {
		s.sup = sup[0]
	}
	s.local = lanesSvc.Get
	s.snapshot = remote.Snapshot
	return s
}

// Get returns the catalog: this PC plus every paired host, read in parallel.
func (s *CatalogService) Get() (Catalog, error) {
	hosts, err := s.remote.List()
	if err != nil {
		return Catalog{}, err
	}
	results := make([]catalogPart, len(hosts)+1)
	var localPeers []catalogPart
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		var set Settings
		if s.settings != nil {
			set = s.settings.get()
		}
		var lan LANStatus
		if s.lan != nil && set.LANShare {
			lan = s.lan.Status()
		}
		now := s.now()
		results[0] = localCatalog(s.local(), set, lan, now)
		if s.sup != nil {
			info := s.sup.Info()
			if info.State == supervisor.Running && info.URL != "" && companion.Supports(info.Version, companion.PeersVersion) {
				configured := []configstore.PeerSummary{}
				if info.Config != "" {
					if doc, loadErr := configstore.New(info.Config).Load(); loadErr == nil {
						configured, _ = configstore.Peers(doc.Text)
					}
				}
				client := swapclient.NewClient(info.URL, nil)
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				statuses, statusErr := client.Peers(ctx)
				models, modelErr := client.Models(ctx, info.URL)
				cancel()
				if statusErr != nil {
					statuses = nil
				}
				if modelErr != nil {
					models = nil
				}
				localPeers = localPeerCatalog(configured, statuses, models, now)
			}
		}
	}()
	for i, h := range hosts {
		wg.Add(1)
		go func(i int, h SavedHost) {
			defer wg.Done()
			var snap *RemoteSnapshot
			if h.Problem == "" {
				snap = s.read(h.ID)
			}
			s.mu.Lock()
			cache := s.caches[h.ID]
			if cache == nil {
				cache = s.loadCache(h.ID)
			}
			s.mu.Unlock()
			part, next := remoteCatalog(h, snap, cache, s.now())
			if next != cache && next != nil {
				s.mu.Lock()
				s.caches[h.ID] = next
				s.mu.Unlock()
				// Write only when the list changed, not on every poll.
				if !sameCacheContent(cache, next) {
					s.saveCache(h.ID, next)
				}
			}
			results[i+1] = part
		}(i, h)
	}
	wg.Wait()
	parts := append(results, localPeers...)
	return mergeCatalog(parts, s.now()), nil
}

// read waits up to s.wait for a host's snapshot, sharing one read per host
// so a slow host never piles up requests. nil means it isn't back yet.
func (s *CatalogService) read(id string) *RemoteSnapshot {
	s.mu.Lock()
	r := s.inflight[id]
	if r == nil {
		r = &remoteRead{done: make(chan struct{})}
		s.inflight[id] = r
		go func() {
			r.snap, r.err = s.snapshot(id)
			s.mu.Lock()
			delete(s.inflight, id)
			s.mu.Unlock()
			close(r.done)
		}()
	}
	s.mu.Unlock()
	select {
	case <-r.done:
		if r.err != nil {
			return &RemoteSnapshot{HostID: id, Error: r.err.Error(), ErrorKind: RemoteErrUnreachable}
		}
		return &r.snap
	case <-time.After(s.wait):
		return nil
	}
}

// Close drops the catalog's tunnels; the view calls it when it is hidden.
func (s *CatalogService) Close() {
	hosts, err := s.remote.List()
	if err != nil {
		return
	}
	for _, h := range hosts {
		s.remote.Close(h.ID)
	}
}

func sameCacheContent(a, b *remoteCache) bool {
	if a == nil || b == nil {
		return a == b
	}
	strip := func(c *remoteCache) []byte {
		m := c.Models
		m.SnapshotMeta = hostapi.SnapshotMeta{}
		var l *hostapi.Lanes
		if c.Lanes != nil {
			copied := *c.Lanes
			copied.SnapshotMeta = hostapi.SnapshotMeta{}
			l = &copied
		}
		out, _ := json.Marshal(struct {
			M hostapi.Models
			L *hostapi.Lanes
		}{m, l})
		return out
	}
	return string(strip(a)) == string(strip(b))
}

const catalogCacheFile = "catalog-cache.json"

func (s *CatalogService) cachePath(id string) string {
	if s.remote == nil || s.remote.baseDir == nil || !validSavedHostID(id) {
		return ""
	}
	base, err := s.remote.baseDir()
	if err != nil {
		return ""
	}
	return filepath.Join(base, "hosts", id, catalogCacheFile)
}

// loadCache reads the cache saved by an earlier run; s.mu is held.
func (s *CatalogService) loadCache(id string) *remoteCache {
	path := s.cachePath(id)
	if path == "" {
		return nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var c remoteCache
	if json.Unmarshal(b, &c) != nil {
		return nil
	}
	s.caches[id] = &c
	return &c
}

func (s *CatalogService) saveCache(id string, c *remoteCache) {
	path := s.cachePath(id)
	if path == "" {
		return
	}
	b, err := json.Marshal(c)
	if err != nil {
		return
	}
	// A unique temp file per write: two Get calls may save the same host
	// at once, and a shared name would let one truncate the other's file.
	tmp, err := os.CreateTemp(filepath.Dir(path), "catalog-cache-*.tmp")
	if err != nil {
		return
	}
	name := tmp.Name()
	defer os.Remove(name) // no-op once renamed
	_, werr := tmp.Write(b)
	if cerr := tmp.Close(); werr == nil && cerr == nil {
		_ = os.Rename(name, path)
	}
}
