package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/packstring/packstring/internal/configstore"
	"github.com/packstring/packstring/internal/gpu"
	"github.com/packstring/packstring/internal/hostapi"
	"github.com/packstring/packstring/internal/lanes"
	"github.com/packstring/packstring/internal/swapclient"
)

var catalogNow = time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)

func remoteSnap(url string) *RemoteSnapshot {
	return &RemoteSnapshot{
		HostID: "h1",
		Health: &hostapi.Health{Agent: hostapi.StateHealthy, LlamaSwap: hostapi.StateHealthy},
		Models: &hostapi.Models{Models: []hostapi.Model{
			{ID: "gemma4-12b", Name: "Gemma 4 12B", Aliases: []string{"gemma"}, Status: hostapi.ModelReady, Ready: true, InferenceBaseURL: url},
			{ID: "qwen-split", Status: hostapi.ModelStopped, InferenceBaseURL: url},
		}},
		Lanes: &hostapi.Lanes{
			Lanes: []hostapi.Lane{{GPU: hostapi.GPURef{ID: "gpu0", Name: "RTX 3060"}, Models: []hostapi.LaneModel{{ID: "gemma4-12b", Backend: "Vulkan", GPUIDs: []string{"gpu0"}}}}},
			Split: []hostapi.LaneModel{{ID: "qwen-split", Backend: "CUDA", GPUIDs: []string{"gpu0", "gpu9"}}},
		},
	}
}

func TestRemoteCatalogOnline(t *testing.T) {
	saved := SavedHost{ID: "h1", Label: "GPU-Host"}
	part, cache := remoteCatalog(saved, remoteSnap("http://192.168.50.40:8080/v1"), nil, catalogNow)
	if part.Host.State != CatalogHostOnline || part.Host.InferenceBaseURL != "http://192.168.50.40:8080/v1" || !part.Host.CachedAt.IsZero() {
		t.Fatalf("host = %+v", part.Host)
	}
	if cache == nil || len(cache.Models.Models) != 2 || cache.Lanes == nil {
		t.Fatalf("cache = %+v", cache)
	}
	g := part.Models[0]
	if g.ID != "gemma4-12b" || g.Status != "ready" || !g.Available || g.Backend != "Vulkan" || strings.Join(g.GPUs, ",") != "RTX 3060" ||
		g.HostLabel != "GPU-Host" || g.InferenceBaseURL != "http://192.168.50.40:8080/v1" || g.Aliases[0] != "gemma" {
		t.Fatalf("gemma = %+v", g)
	}
	q := part.Models[1]
	if q.Backend != "CUDA" || strings.Join(q.GPUs, ",") != "RTX 3060,gpu9" || !q.Available || q.Status != "stopped" {
		t.Fatalf("split = %+v", q)
	}
}

func TestRemoteCatalogUnreachableKeepsCachedModels(t *testing.T) {
	saved := SavedHost{ID: "h1", Label: "GPU-Host"}
	_, cache := remoteCatalog(saved, remoteSnap("http://192.168.50.40:8080/v1"), nil, catalogNow.Add(-time.Hour))
	down := &RemoteSnapshot{HostID: "h1", Error: "ssh: connect to host timed out", ErrorKind: RemoteErrUnreachable}
	part, next := remoteCatalog(saved, down, cache, catalogNow)
	if next != cache {
		t.Fatal("a failed read replaced the cache")
	}
	if part.Host.State != CatalogHostOffline || !strings.Contains(part.Host.Error, "timed out") || !part.Host.CachedAt.Equal(catalogNow.Add(-time.Hour)) {
		t.Fatalf("host = %+v", part.Host)
	}
	if len(part.Models) != 2 {
		t.Fatalf("models = %+v", part.Models)
	}
	for _, m := range part.Models {
		if m.Status != "unavailable" || m.Available {
			t.Fatalf("model not marked unavailable: %+v", m)
		}
	}
	// Backend/GPU survive from the cached lanes.
	if part.Models[0].Backend != "Vulkan" {
		t.Fatalf("cached lanes lost: %+v", part.Models[0])
	}

	// Still connecting, no cache: listed host with no models.
	part, _ = remoteCatalog(saved, nil, nil, catalogNow)
	if part.Host.State != CatalogHostConnecting || len(part.Models) != 0 {
		t.Fatalf("connecting = %+v", part)
	}
	// Pairing problems are their own state.
	part, _ = remoteCatalog(SavedHost{ID: "h2", Label: "x", Problem: "pair again"}, nil, cache, catalogNow)
	if part.Host.State != CatalogHostPairing || part.Models[0].Status != "unavailable" {
		t.Fatalf("pairing = %+v", part)
	}
}

func TestRemoteCatalogLabel(t *testing.T) {
	// The live name wins, then the cached one, then the saved label.
	saved := SavedHost{ID: "h1", Label: "gpu-host-ssh", SSHHost: "gpu-host-ssh"}
	snap := remoteSnap("http://192.168.50.40:8080/v1")
	snap.Info = &hostapi.Info{DisplayName: "GPU-Host" + string([]byte{0x1b})}
	part, cache := remoteCatalog(saved, snap, nil, catalogNow)
	if part.Host.Label != "GPU-Host" || part.Models[0].HostLabel != "GPU-Host" {
		t.Fatalf("label = %q", part.Host.Label)
	}
	part, _ = remoteCatalog(saved, &RemoteSnapshot{Error: "down"}, cache, catalogNow)
	if part.Host.Label != "GPU-Host" {
		t.Fatalf("cached label = %q", part.Host.Label)
	}
	part, _ = remoteCatalog(saved, nil, nil, catalogNow)
	if part.Host.Label != "gpu-host-ssh" {
		t.Fatalf("ssh label = %q", part.Host.Label)
	}
}

func TestRemoteCatalogLlamaSwapDown(t *testing.T) {
	snap := remoteSnap("http://192.168.50.40:8080/v1")
	snap.Health.LlamaSwap = hostapi.StateStopped
	part, _ := remoteCatalog(SavedHost{ID: "h1", Label: "PC"}, snap, nil, catalogNow)
	if part.Host.State != CatalogHostSwapDown || part.Models[0].Available || part.Models[0].Status != "unavailable" {
		t.Fatalf("swap down = %+v", part)
	}
}

func TestRemoteCatalogRefusesBadAdvertisedURL(t *testing.T) {
	for _, url := range []string{"http://203.0.113.9:8080/v1", "http://127.0.0.1:8080/v1", "http://evil.example/v1"} {
		part, _ := remoteCatalog(SavedHost{ID: "h1", Label: "PC"}, remoteSnap(url), nil, catalogNow)
		m := part.Models[0]
		if m.InferenceBaseURL != "" || m.Available || !strings.Contains(m.InferenceURLNote, "won't offer") {
			t.Fatalf("%s accepted: %+v", url, m)
		}
		if part.Host.InferenceBaseURL != "" || part.Host.InferenceURLNote == "" {
			t.Fatalf("%s host = %+v", url, part.Host)
		}
	}
	// No URL: the agent's own reason is kept; with none, an older agent is assumed.
	snap := remoteSnap("")
	snap.Models.Models[0].InferenceURLNote = "No inference URL is configured on this host"
	part, _ := remoteCatalog(SavedHost{ID: "h1", Label: "PC"}, snap, nil, catalogNow)
	if !strings.Contains(part.Models[0].InferenceURLNote, "configured") || !strings.Contains(part.Models[1].InferenceURLNote, "older agent") {
		t.Fatalf("notes = %q / %q", part.Models[0].InferenceURLNote, part.Models[1].InferenceURLNote)
	}
}

func localView() LanesView {
	return LanesView{
		Running:    true,
		LoadErrors: map[string]string{"broken": "exit 1"},
		View: lanes.View{
			Lanes: []lanes.Lane{
				{GPU: gpu.GPU{Index: 0, Name: "RX 7900 XTX"}, Models: []lanes.Model{{ID: "gemma4-12b", Name: "Gemma 4 12B", Backend: "Vulkan", State: "ready"}}},
				{GPU: gpu.GPU{Index: 1, Name: "RTX 4070 Ti SUPER"}, Models: []lanes.Model{{ID: "broken", Backend: "CUDA"}}},
			},
			Split:    []lanes.Model{{ID: "big", Backend: "Vulkan", GPUs: []int{0, 1}, State: "starting"}},
			Unpinned: []lanes.Model{{ID: "aaa-cpu"}},
		},
	}
}

func TestLocalCatalog(t *testing.T) {
	set := Settings{LANShare: true, LANAddress: "192.168.50.50", LANPort: 8091}
	part := localCatalog(localView(), set, LANStatus{Running: true}, catalogNow)
	if part.Host.State != CatalogHostOnline || part.Host.InferenceBaseURL != "http://192.168.50.50:8091/v1" || !part.Host.Local ||
		!strings.Contains(part.Host.InferenceURLNote, "API key") {
		t.Fatalf("host = %+v", part.Host)
	}
	byID := map[string]CatalogModel{}
	for _, m := range part.Models {
		byID[m.ID] = m
	}
	if m := byID["gemma4-12b"]; m.Status != "ready" || !m.Available || m.GPUs[0] != "RX 7900 XTX" || m.HostLabel != "This PC" {
		t.Fatalf("gemma = %+v", m)
	}
	if m := byID["broken"]; m.Status != "failed" {
		t.Fatalf("broken = %+v", m)
	}
	if m := byID["big"]; m.Status != "loading" || strings.Join(m.GPUs, " + ") != "RX 7900 XTX + RTX 4070 Ti SUPER" {
		t.Fatalf("split = %+v", m)
	}
	if m := byID["aaa-cpu"]; len(m.GPUs) != 0 || m.Status != "stopped" {
		t.Fatalf("unpinned = %+v", m)
	}

	// Loopback llama-swap: listed, but no URL and a reason.
	part = localCatalog(localView(), Settings{}, LANStatus{}, catalogNow)
	if part.Host.InferenceBaseURL != "" || !strings.Contains(part.Host.InferenceURLNote, "LAN sharing") || part.Models[0].Available {
		t.Fatalf("loopback = %+v", part.Host)
	}
	// A LAN-sharing address that isn't private is refused.
	part = localCatalog(localView(), Settings{LANShare: true, LANAddress: "203.0.113.5", LANPort: 8091}, LANStatus{Running: true}, catalogNow)
	if part.Host.InferenceBaseURL != "" || !strings.Contains(part.Host.InferenceURLNote, "private IPv4") {
		t.Fatalf("public lan share = %+v", part.Host)
	}
	// Sharing on but the gateway down: URL kept, the note says so.
	part = localCatalog(localView(), set, LANStatus{Error: "bind failed"}, catalogNow)
	if !strings.Contains(part.Host.InferenceURLNote, "not running: bind failed") {
		t.Fatalf("gateway down = %+v", part.Host)
	}
	// llama-swap stopped: models stay, unavailable.
	view := localView()
	view.Running = false
	part = localCatalog(view, set, LANStatus{}, catalogNow)
	if part.Host.State != CatalogHostSwapDown || part.Models[0].Available || part.Models[0].Status != "stopped" {
		t.Fatalf("stopped = %+v", part)
	}
}

func TestMergeCatalogOrder(t *testing.T) {
	local := localCatalog(localView(), Settings{}, LANStatus{}, catalogNow)
	pc, _ := remoteCatalog(SavedHost{ID: "h1", Label: "GPU-Host"}, remoteSnap("http://192.168.50.40:8080/v1"), nil, catalogNow)
	other, _ := remoteCatalog(SavedHost{ID: "h0", Label: "attic"}, nil, nil, catalogNow)
	cat := mergeCatalog([]catalogPart{pc, other, local}, catalogNow)
	var hosts []string
	for _, h := range cat.Hosts {
		hosts = append(hosts, h.Label)
	}
	if strings.Join(hosts, ",") != "This PC,attic,GPU-Host" {
		t.Fatalf("hosts = %v", hosts)
	}
	if cat.Hosts[0].ModelCount != 4 || cat.Hosts[2].ModelCount != 2 {
		t.Fatalf("counts = %+v", cat.Hosts)
	}
	var got []string
	for _, m := range cat.Models {
		got = append(got, m.ID+"@"+m.HostID)
	}
	want := "aaa-cpu@local,big@local,broken@local,gemma4-12b@local,gemma4-12b@h1,qwen-split@h1"
	if strings.Join(got, ",") != want {
		t.Fatalf("order = %s", strings.Join(got, ","))
	}
}

func TestMergeCatalogPeerDuplicateAgentWins(t *testing.T) {
	agent := catalogPart{Host: CatalogHost{ID: "h1", Label: "GPU host", Source: "packstring-agent", InferenceBaseURL: "http://192.168.50.40:8080/v1"}, Models: []CatalogModel{
		{HostID: "h1", ID: "chat", Source: "packstring-agent", InferenceBaseURL: "http://192.168.50.40:8080/v1"},
	}}
	peer := catalogPart{Host: CatalogHost{ID: "peer-1", Label: "llama peer", Source: "llama-swap-peer", InferenceBaseURL: "http://192.168.50.40:8080"}, Models: []CatalogModel{
		{HostID: "peer-1", ID: "chat", Source: "llama-swap-peer", InferenceBaseURL: "http://192.168.50.40:8080/v1"},
		{HostID: "peer-1", ID: "embed", Source: "llama-swap-peer", InferenceBaseURL: "http://192.168.50.40:8080/v1"},
	}}
	cat := mergeCatalog([]catalogPart{peer, agent}, catalogNow)
	if len(cat.Models) != 2 {
		t.Fatalf("models = %+v", cat.Models)
	}
	for _, model := range cat.Models {
		if model.ID == "chat" && model.Source != "packstring-agent" {
			t.Fatalf("agent row did not win: %+v", model)
		}
	}
}

func TestLocalPeerCatalogUsesConfiguredProxyAndQualifiedModels(t *testing.T) {
	got := localPeerCatalog(
		[]configstore.PeerSummary{{ID: "desk", Proxy: "http://192.168.50.40:8080"}},
		[]swapclient.Peer{{ID: "desk", Models: 1, Catalog: &swapclient.PeerCatalog{Available: true, FetchedAt: catalogNow}}},
		[]swapclient.Model{{ID: "desk/chat", Name: "Chat"}, {ID: "local", Name: "Local"}},
		catalogNow,
	)
	if len(got) != 1 || got[0].Host.State != CatalogHostOnline || got[0].Host.ModelCount != 1 || got[0].Host.PeerLastFetchedAt.IsZero() {
		t.Fatalf("peer host = %+v", got)
	}
	if len(got[0].Models) != 1 || got[0].Models[0].ID != "chat" || got[0].Models[0].TargetID != "desk/chat" || got[0].Models[0].InferenceBaseURL != "http://192.168.50.40:8080/v1" {
		t.Fatalf("peer models = %+v", got[0].Models)
	}
}

func TestCatalogServiceGet(t *testing.T) {
	base := t.TempDir()
	for _, id := range []string{"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"} {
		dir := filepath.Join(base, "hosts", id)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{adminClientKeyFile, adminClientCertFile, adminClientCAFile, adminClientPinFile} {
			_ = os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600)
		}
		_ = os.WriteFile(filepath.Join(dir, "ssh-host"), []byte("host-"+id[:1]), 0o600)
	}
	remote := &RemoteHostsService{baseDir: func() (string, error) { return base, nil }}
	s := &CatalogService{remote: remote, now: func() time.Time { return catalogNow }, wait: time.Second,
		caches: map[string]*remoteCache{}, inflight: map[string]*remoteRead{}}
	s.local = localView
	up := true
	slow := make(chan struct{})
	s.snapshot = func(id string) (RemoteSnapshot, error) {
		if id[0] == 'b' {
			<-slow
			return RemoteSnapshot{}, errors.New("never")
		}
		if !up {
			return RemoteSnapshot{HostID: id, Error: "unreachable", ErrorKind: RemoteErrUnreachable}, nil
		}
		return *remoteSnap("http://192.168.50.40:8080/v1"), nil
	}
	defer close(slow)
	cat, err := s.Get()
	if err != nil {
		t.Fatal(err)
	}
	if len(cat.Hosts) != 3 || cat.Hosts[1].State != CatalogHostOnline || cat.Hosts[2].State != CatalogHostConnecting {
		t.Fatalf("hosts = %+v", cat.Hosts)
	}
	if _, err := os.Stat(filepath.Join(base, "hosts", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", catalogCacheFile)); err != nil {
		t.Fatalf("cache not saved: %v", err)
	}

	// A fresh service (app restarted) with the host down still lists its models.
	up = false
	s2 := &CatalogService{remote: remote, now: func() time.Time { return catalogNow }, wait: time.Second,
		caches: map[string]*remoteCache{}, inflight: map[string]*remoteRead{}, local: localView, snapshot: s.snapshot}
	cat, err = s2.Get()
	if err != nil {
		t.Fatal(err)
	}
	if cat.Hosts[1].State != CatalogHostOffline || cat.Hosts[1].ModelCount != 2 || cat.Hosts[1].CachedAt.IsZero() {
		t.Fatalf("offline host = %+v", cat.Hosts[1])
	}
}
