package hostagent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/packstring/packstring/internal/gpu"
	"github.com/packstring/packstring/internal/hostapi"
	"github.com/packstring/packstring/internal/lanes"
	"github.com/packstring/packstring/internal/logstore"
	"github.com/packstring/packstring/internal/supervisor"
)

type fakeGPU struct {
	list    []gpu.GPU
	samples []gpu.Sample
}

func (f fakeGPU) Name() string                  { return "fake" }
func (f fakeGPU) List() ([]gpu.GPU, error)      { return f.list, nil }
func (f fakeGPU) Sample() ([]gpu.Sample, error) { return f.samples, nil }

type fakeSupervisor struct{ status supervisor.Status }

func (f fakeSupervisor) Start(context.Context) error      { return nil }
func (f fakeSupervisor) Stop(context.Context) error       { return nil }
func (f fakeSupervisor) Restart(context.Context) error    { return nil }
func (f fakeSupervisor) Status() supervisor.Status        { return f.status }
func (f fakeSupervisor) Logs(int) []string                { return nil }
func (f fakeSupervisor) OnChange(func(supervisor.Status)) {}

func TestAgentBuildsHeadlessSnapshots(t *testing.T) {
	at := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	provider := fakeGPU{
		list:    []gpu.GPU{{Index: 7, Name: "AMD Radeon RX 7900 XTX", Vendor: "amd", TotalMiB: 24560}},
		samples: []gpu.Sample{{Name: "AMD Radeon RX 7900 XTX", UsedMiB: 100, FreeMiB: 24000}},
	}
	store := logstore.New(filepath.Join(t.TempDir(), "logs"))
	// Close before TempDir cleanup: Windows can't remove an open file.
	t.Cleanup(store.Close)
	store.Add(logstore.Entry{Source: logstore.Upstream, Level: logstore.Info, Text: `llama-server --api-key secret --model model.gguf`})
	config := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(config, []byte("models:\n  model:\n    name: Test model\n    cmd: llama-server --model model.gguf\n    aliases: [alias]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	agent, err := New(Options{
		HostIDPath: filepath.Join(t.TempDir(), "host-id"), AgentVersion: "test", ConfigPath: config,
		GPU: provider, Logs: store, Supervisor: fakeSupervisor{status: supervisor.Status{State: supervisor.Running}},
		InferenceBaseURL: "http://127.0.0.1:8081/v1", Now: func() time.Time { return at },
		Running: func() map[string]string { return map[string]string{"model": "ready"} },
		Lanes: func() (lanes.View, error) {
			return lanes.View{Lanes: []lanes.Lane{{GPU: provider.list[0], Models: []lanes.Model{{ID: "model", GPUs: []int{7}, State: "ready"}}}}}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	info, err := agent.Info()
	if err != nil || info.HostID == "" {
		t.Fatalf("info = %+v, %v", info, err)
	}
	health, err := agent.Health()
	if err != nil || health.LlamaSwap != hostapi.StateHealthy || health.Gateway != hostapi.StateUnknown {
		t.Fatalf("health = %+v, %v", health, err)
	}
	gpus, err := agent.GPUs()
	if err != nil || len(gpus.GPUs) != 1 || gpus.GPUs[0].ID != "name:amd radeon rx 7900 xtx" || !gpus.GPUs[0].Available {
		t.Fatalf("gpus = %+v, %v", gpus, err)
	}
	lanesSnapshot, err := agent.Lanes()
	if err != nil || len(lanesSnapshot.Lanes) != 1 || lanesSnapshot.Lanes[0].Models[0].GPUIDs[0] != gpus.GPUs[0].ID {
		t.Fatalf("lanes = %+v, %v", lanesSnapshot, err)
	}
	models, err := agent.Models()
	if err != nil || len(models.Models) != 1 || models.Models[0].Status != hostapi.ModelReady || !models.Models[0].Ready || models.Models[0].InferenceBaseURL == "" {
		t.Fatalf("models = %+v, %v", models, err)
	}
	logs, err := agent.Logs()
	if err != nil || len(logs.Entries) != 1 || logs.Entries[0].Text != "llama-server --api-key <redacted> --model model.gguf" {
		t.Fatalf("logs = %+v, %v", logs, err)
	}
	if !(info.SnapshotGeneration < health.SnapshotGeneration && health.SnapshotGeneration < gpus.SnapshotGeneration) {
		t.Fatalf("snapshot generations are not monotonic: %d, %d, %d", info.SnapshotGeneration, health.SnapshotGeneration, gpus.SnapshotGeneration)
	}
}

func TestMatchSampleGivesIdenticalCardsOneSampleEach(t *testing.T) {
	samples := []gpu.Sample{{Name: "Same Card", UsedMiB: 1}, {Name: "Same Card", UsedMiB: 2}}
	used := map[int]bool{}
	first, ok1 := matchSample(gpu.GPU{Name: "Same Card"}, samples, used)
	second, ok2 := matchSample(gpu.GPU{Name: "Same Card"}, samples, used)
	if !ok1 || !ok2 || first.UsedMiB != 1 || second.UsedMiB != 2 {
		t.Fatalf("samples = %+v %v, %+v %v", first, ok1, second, ok2)
	}
	if _, ok := matchSample(gpu.GPU{Name: "Same Card"}, samples, used); ok {
		t.Fatal("a third card must not reuse a taken sample")
	}
}

type sampleFailGPU struct{ gpu.Provider }

func (sampleFailGPU) List() ([]gpu.GPU, error) {
	return []gpu.GPU{{Index: 0, Name: "Card", Vendor: "amd", TotalMiB: 1024}}, nil
}
func (sampleFailGPU) Sample() ([]gpu.Sample, error) { return nil, errors.New("counters unavailable") }

func TestGPUsKeepsAdaptersWhenSamplingFails(t *testing.T) {
	agent, err := New(Options{HostIDPath: filepath.Join(t.TempDir(), "host-id"), GPU: sampleFailGPU{}})
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := agent.GPUs()
	if err != nil {
		t.Fatalf("a sample failure must not fail the snapshot: %v", err)
	}
	if len(snapshot.GPUs) != 1 || snapshot.GPUs[0].Available || snapshot.SampleError != "counters unavailable" {
		t.Fatalf("snapshot = %+v", snapshot)
	}
}

type partialGPU struct{ sampleFailGPU }

func (partialGPU) Sample() ([]gpu.Sample, error) {
	return []gpu.Sample{{Index: 0, Name: "Card", TempC: 55, TempAvailable: true}},
		&gpu.PartialSampleError{Err: errors.New("GPU memory counters: denied")}
}

func TestGPUsUsesPartialVendorSamples(t *testing.T) {
	agent, err := New(Options{HostIDPath: filepath.Join(t.TempDir(), "host-id"), GPU: partialGPU{}})
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := agent.GPUs()
	if err != nil {
		t.Fatal(err)
	}
	g := snapshot.GPUs[0]
	if !g.Available || !g.Sample.TempAvailable || g.Sample.TempC != 55 || g.Sample.MemoryAvailable || snapshot.SampleError == "" {
		t.Fatalf("snapshot = %+v", snapshot)
	}
}

func TestUnreachableLlamaSwapIsStoppedButAgentRemainsValid(t *testing.T) {
	agent, err := New(Options{HostIDPath: filepath.Join(t.TempDir(), "host-id"), Supervisor: HTTPStatusSource{Base: "http://127.0.0.1:1"}})
	if err != nil {
		t.Fatal(err)
	}
	health, err := agent.Health()
	if err != nil || health.LlamaSwap != hostapi.StateStopped || health.Agent != hostapi.StateHealthy {
		t.Fatalf("health = %+v, %v", health, err)
	}
	lanesSnapshot, err := agent.Lanes()
	if err != nil || len(lanesSnapshot.Lanes) != 0 || len(lanesSnapshot.Split) != 0 || len(lanesSnapshot.Unpinned) != 0 {
		t.Fatalf("empty lanes = %+v, %v", lanesSnapshot, err)
	}
	models, err := agent.Models()
	if err != nil || len(models.Models) != 0 {
		t.Fatalf("empty models = %+v, %v", models, err)
	}
}
