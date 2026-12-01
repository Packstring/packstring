package main

import (
	"fmt"
	"path/filepath"
	"reflect"
	"sync"
	"testing"

	"github.com/packstring/packstring/internal/gpu"
)

// Concurrent changes to different settings must all survive. With the old
// get-modify-set, a download adding its folder could undo a text-size change
// made at the same moment.
func TestSettingsConcurrentUpdates(t *testing.T) {
	st := &settingsStore{path: filepath.Join(t.TempDir(), "settings.json"), s: defaultSettings()}
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			if _, err := st.update(func(s *Settings) { s.ModelDirs = append(s.ModelDirs, fmt.Sprintf(`D:\m%d`, i)) }); err != nil {
				t.Error(err)
			}
		}()
		go func() {
			defer wg.Done()
			if _, err := st.update(func(s *Settings) { s.Zoom = 1.2 }); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	got := st.get()
	if len(got.ModelDirs) != 20 || got.Zoom != 1.2 {
		t.Errorf("lost updates: %d folders (want 20), zoom %v", len(got.ModelDirs), got.Zoom)
	}
	// And it's what's on disk: a fresh load reads the same.
	again := &settingsStore{path: st.path}
	if err := again.load(); err != nil {
		t.Fatal(err)
	}
	if len(again.get().ModelDirs) != 20 {
		t.Errorf("on disk: %d folders", len(again.get().ModelDirs))
	}
}

func TestDefaultSettingsLoadReadmeImages(t *testing.T) {
	if defaultSettings().HideReadmeImages {
		t.Fatal("default settings should load README images")
	}
}

func TestDefaultSettingsRestoreLastModels(t *testing.T) {
	if !defaultSettings().RestoreLastModels {
		t.Fatal("service should restore last models by default")
	}
}

func TestGamingSettingsPersistModelList(t *testing.T) {
	st := &settingsStore{path: filepath.Join(t.TempDir(), "settings.json"), s: defaultSettings()}
	if _, err := st.update(func(s *Settings) { s.GamingMode = true; s.GamingModels = []string{"chat", "coder"} }); err != nil {
		t.Fatal(err)
	}
	again := &settingsStore{path: st.path}
	if err := again.load(); err != nil {
		t.Fatal(err)
	}
	got := again.get()
	if !got.GamingMode || len(got.GamingModels) != 2 || got.GamingModels[1] != "coder" {
		t.Fatalf("gaming settings = %+v", got)
	}
}

func TestBenchmarkSelectionSettingPersists(t *testing.T) {
	if !defaultSettings().UseBenchmarkSelection {
		t.Fatal("benchmark selection should be enabled by default")
	}
	st := &settingsStore{path: filepath.Join(t.TempDir(), "settings.json"), s: defaultSettings()}
	if _, err := st.update(func(s *Settings) { s.UseBenchmarkSelection = false }); err != nil {
		t.Fatal(err)
	}
	again := &settingsStore{path: st.path}
	if err := again.load(); err != nil {
		t.Fatal(err)
	}
	if again.get().UseBenchmarkSelection {
		t.Fatal("disabled benchmark selection was not persisted")
	}
}

func TestDeviceIdentitiesPersistByModelAndDeviceName(t *testing.T) {
	st := &settingsStore{path: filepath.Join(t.TempDir(), "settings.json"), s: defaultSettings()}
	want := gpu.Identity{Name: "NVIDIA GeForce RTX 4070 Ti SUPER", UUID: "GPU-4070"}
	if _, err := st.update(func(s *Settings) {
		s.DeviceIdentities = map[string]map[string]gpu.Identity{"chat": {"Vulkan2": want}}
	}); err != nil {
		t.Fatal(err)
	}
	again := &settingsStore{path: st.path}
	if err := again.load(); err != nil {
		t.Fatal(err)
	}
	if got := again.get().DeviceIdentities["chat"]["Vulkan2"]; got != want {
		t.Fatalf("identity = %+v, want %+v", got, want)
	}
}

func TestModelBuildPinPersistsAndKeepsLastGood(t *testing.T) {
	st := &settingsStore{path: filepath.Join(t.TempDir(), "settings.json"), s: defaultSettings()}
	want := ModelBuildPin{BuildPath: `C:\Packstring\builds\b12721-cuda-13.5\llama-server.exe`, BuildNumber: "12721", BuildFlavor: "cuda-13.5", LastGoodPath: `C:\Packstring\builds\b12721-cuda-12.4\llama-server.exe`, LastGoodBuildNumber: "12721", LastGoodBuildFlavor: "cuda-12.4"}
	if _, err := st.update(func(s *Settings) { s.ModelBuildPins = map[string]ModelBuildPin{"chat": want} }); err != nil {
		t.Fatal(err)
	}
	again := &settingsStore{path: st.path}
	if err := again.load(); err != nil {
		t.Fatal(err)
	}
	if got := again.get().ModelBuildPins["chat"]; got != want {
		t.Fatalf("pin = %+v, want %+v", got, want)
	}
}

func TestExploreFiltersPersist(t *testing.T) {
	st := &settingsStore{path: filepath.Join(t.TempDir(), "settings.json"), s: defaultSettings()}
	if _, err := st.update(func(s *Settings) {
		s.ExploreTask = "automatic-speech-recognition"
		s.ExploreMoeOnly = true
	}); err != nil {
		t.Fatal(err)
	}
	again := &settingsStore{path: st.path}
	if err := again.load(); err != nil {
		t.Fatal(err)
	}
	got := again.get()
	if got.ExploreTask != "automatic-speech-recognition" || !got.ExploreMoeOnly {
		t.Errorf("explore filters = %q, %v", got.ExploreTask, got.ExploreMoeOnly)
	}
}

func TestListenOrDefaultKeepsLlamaSwapOnLoopback(t *testing.T) {
	if got := listenOrDefault(Settings{Listen: "0.0.0.0:8080"}); got != "127.0.0.1:8080" {
		t.Fatalf("wildcard listen = %q", got)
	}
	if got := listenOrDefault(Settings{Listen: "192.168.1.10:8080"}); got != "127.0.0.1:8080" {
		t.Fatalf("LAN listen = %q", got)
	}
	if got := listenOrDefault(Settings{Listen: "127.0.0.1:9090"}); got != "127.0.0.1:9090" {
		t.Fatalf("custom loopback listen = %q", got)
	}
}

func TestProfilesSaveReplaceListDelete(t *testing.T) {
	st := &settingsStore{path: filepath.Join(t.TempDir(), "settings.json"), s: defaultSettings()}
	svc := NewProfilesService(st, nil, nil, nil)
	if err := svc.Save(Profile{Name: " Dev ", ModelIDs: []string{"coder", "coder", "review"}, Note: "coding"}); err != nil {
		t.Fatal(err)
	}
	if err := svc.Save(Profile{Name: "dev", ModelIDs: []string{"review"}, Note: "updated"}); err != nil {
		t.Fatal(err)
	}
	want := []Profile{{Name: "dev", ModelIDs: []string{"review"}, Note: "updated"}}
	if got := svc.List(); !reflect.DeepEqual(got, want) {
		t.Fatalf("profiles = %+v, want %+v", got, want)
	}
	if err := svc.Delete("DEV"); err != nil {
		t.Fatal(err)
	}
	if got := svc.List(); len(got) != 0 {
		t.Fatalf("profiles after delete = %+v", got)
	}
}

// update must not write into maps a get() caller still holds.
func TestSettingsUpdateCopiesDeviceIdentities(t *testing.T) {
	st := &settingsStore{path: filepath.Join(t.TempDir(), "settings.json")}
	if _, err := st.update(func(s *Settings) {
		s.DeviceIdentities = map[string]map[string]gpu.Identity{"m": {"Vulkan0": {Name: "AMD Radeon RX 7900 XTX"}}}
	}); err != nil {
		t.Fatal(err)
	}
	held := st.get().DeviceIdentities
	if _, err := st.update(func(s *Settings) {
		s.DeviceIdentities["m"]["Vulkan1"] = gpu.Identity{Name: "NVIDIA GeForce RTX 4070 Ti SUPER"}
		s.DeviceIdentities["n"] = map[string]gpu.Identity{}
	}); err != nil {
		t.Fatal(err)
	}
	if len(held) != 1 || len(held["m"]) != 1 {
		t.Fatalf("held snapshot changed: %v", held)
	}
	if got := st.get().DeviceIdentities; len(got) != 2 || len(got["m"]) != 2 {
		t.Fatalf("update lost: %v", got)
	}
}

func TestGPUPreferencesPersistByStableIdentity(t *testing.T) {
	st := &settingsStore{path: filepath.Join(t.TempDir(), "settings.json"), s: defaultSettings()}
	g := gpu.GPU{Index: 0, LUID: "volatile", Name: "AMD Radeon RX 7900 XTX", PCI: "0000:03:00.0", TotalMiB: 24560}
	if _, err := st.update(func(s *Settings) {
		s.GPUPreferences = map[string]GPUPreference{gpu.IdentityKey(gpu.IdentityOf(g)): {HeadroomMiB: 2048}}
	}); err != nil {
		t.Fatal(err)
	}
	again := &settingsStore{path: st.path}
	if err := again.load(); err != nil {
		t.Fatal(err)
	}
	if got := again.gpuPreference(gpu.GPU{Index: 4, LUID: "new", Name: g.Name, PCI: g.PCI}); got.HeadroomMiB != 2048 {
		t.Fatalf("preference = %+v, want 2048 MiB", got)
	}
	if got := again.gpuPreference(gpu.GPU{Name: "AMD Radeon RX 7900 XTX"}); got.HeadroomMiB != 1536 {
		t.Fatalf("a missing PCI identity should use defaults, got %+v", got)
	}
}
