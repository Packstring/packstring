package power

import (
	"math"
	"path/filepath"
	"testing"

	"github.com/packstring/packstring/internal/gpu"
)

func TestClampWatts(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		value, min, max, want float64
	}{
		{"below", 40, 60, 300, 60},
		{"above", 400, 60, 300, 300},
		{"inside", 120, 60, 300, 120},
		{"nan", math.NaN(), 60, 300, 60},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ClampWatts(tc.value, tc.min, tc.max); got != tc.want {
				t.Fatalf("ClampWatts() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSweepStepsClampAndDeduplicate(t *testing.T) {
	got := SweepSteps(100, 80, 100)
	want := []float64{100, 90, 80}
	if len(got) != len(want) {
		t.Fatalf("steps = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("steps = %v, want %v", got, want)
		}
	}
}

func TestPickSuggestedCap(t *testing.T) {
	got, ok := PickSuggestedCap([]SweepResult{
		{Watts: 80, Generation: 96, TokPerWatt: 1.17},
		{Watts: 100, Generation: 100, TokPerWatt: 1, Stock: true},
		{Watts: 90, Generation: 98, TokPerWatt: 1.08},
		{Watts: 70, Generation: 80, TokPerWatt: 1.14},
	})
	if !ok || got.Watts != 80 {
		t.Fatalf("suggestion = %+v, %v", got, ok)
	}
}

type fakeBackend struct {
	device Device
	set    float64
	reset  int
}

func (f *fakeBackend) Devices() ([]Device, error) { return []Device{f.device}, nil }
func (f *fakeBackend) SetLimit(_ gpu.Identity, watts float64) (Device, error) {
	f.set = watts
	f.device.CurrentW = watts
	return f.device, nil
}
func (f *fakeBackend) RestoreDefault(_ gpu.Identity) (Device, error) {
	f.reset++
	f.device.CurrentW = f.device.DefaultW
	return f.device, nil
}
func (f *fakeBackend) Energy(gpu.Identity) (uint64, error)          { return 0, nil }
func (f *fakeBackend) SetLockedClocks(gpu.Identity, int, int) error { return nil }
func (f *fakeBackend) ResetLockedClocks(gpu.Identity) error         { return nil }

func TestAppliedRecordRoundTripAndCrashRecovery(t *testing.T) {
	id := gpu.Identity{Name: "NVIDIA Test", UUID: "GPU-test"}
	path := filepath.Join(t.TempDir(), "power.json")
	store, err := OpenAppliedStore(path)
	if err != nil {
		t.Fatal(err)
	}
	fake := &fakeBackend{device: Device{Identity: id, Vendor: "nvidia", CurrentW: 250, DefaultW: 250, MinW: 100, MaxW: 300}}
	m := NewManager(fake, store)
	if _, err := m.Apply(SetRequest{Identity: id, Watts: 40}); err != nil {
		t.Fatal(err)
	}
	if fake.set != 100 || len(store.Records()) != 1 {
		t.Fatalf("applied = %v, records = %+v", fake.set, store.Records())
	}
	reloaded, err := OpenAppliedStore(path)
	if err != nil || len(reloaded.Records()) != 1 {
		t.Fatalf("reloaded records = %+v, %v", reloaded.Records(), err)
	}
	if err := NewManager(fake, reloaded).Recover(); err != nil {
		t.Fatal(err)
	}
	if fake.reset != 1 || len(reloaded.Records()) != 0 {
		t.Fatalf("recovery reset=%d records=%+v", fake.reset, reloaded.Records())
	}
}

func TestWatchdogRestoresWhenDriverReturnsToStock(t *testing.T) {
	id := gpu.Identity{Name: "NVIDIA Test", UUID: "GPU-watchdog"}
	store, err := OpenAppliedStore(filepath.Join(t.TempDir(), "power.json"))
	if err != nil {
		t.Fatal(err)
	}
	fake := &fakeBackend{device: Device{Identity: id, Vendor: "nvidia", CurrentW: 250, DefaultW: 250, MinW: 100, MaxW: 300}}
	m := NewManager(fake, store)
	if _, err := m.Apply(SetRequest{Identity: id, Watts: 200}); err != nil {
		t.Fatal(err)
	}
	fake.device.CurrentW = fake.device.DefaultW // the driver reset silently restored stock
	if err := m.Watchdog(); err != nil {
		t.Fatal(err)
	}
	if fake.reset != 1 || len(store.Records()) != 0 {
		t.Fatalf("watchdog reset=%d records=%+v", fake.reset, store.Records())
	}
}

func TestIdentityMatchingDoesNotUseIndex(t *testing.T) {
	a := gpu.Identity{Name: "NVIDIA Test", UUID: "GPU-a"}
	b := gpu.Identity{Name: "NVIDIA Test", UUID: "GPU-b"}
	if gpu.SameIdentity(a, b) {
		t.Fatal("different stable identities matched")
	}
}

func TestChooseProfile(t *testing.T) {
	if ChooseProfile("chat") != ProfileEfficient || ChooseProfile("agent") != ProfileMax || ChooseProfile("unknown") != ProfileMax {
		t.Fatal("unexpected profile defaults")
	}
}

func TestSecondApplyKeepsFirstStock(t *testing.T) {
	// AMD sysfs reports no driver default, so DefaultW is 0 and only the
	// current cap is known; the second apply must not record the first cap.
	id := gpu.Identity{Name: "AMD Test", PCI: "0000:03:00.0"}
	store, err := OpenAppliedStore(filepath.Join(t.TempDir(), "power.json"))
	if err != nil {
		t.Fatal(err)
	}
	fake := &fakeBackend{device: Device{Identity: id, Vendor: "amd", CurrentW: 300, MinW: 100, MaxW: 350}}
	m := NewManager(fake, store)
	for _, watts := range []float64{250, 200} {
		if _, err := m.Apply(SetRequest{Identity: id, Watts: watts}); err != nil {
			t.Fatal(err)
		}
	}
	rows := store.Records()
	if len(rows) != 1 || rows[0].StockW != 300 || rows[0].AppliedW != 200 {
		t.Fatalf("records = %+v, want stock 300 applied 200", rows)
	}
}

func TestMatchDeviceRefusesIdenticalCards(t *testing.T) {
	a := Device{Identity: gpu.Identity{Name: "NVIDIA RTX", UUID: "GPU-a"}}
	b := Device{Identity: gpu.Identity{Name: "NVIDIA RTX", UUID: "GPU-b"}}
	cases := []struct {
		name string
		id   gpu.Identity
		want string
		ok   bool
	}{
		{"uuid picks one", gpu.Identity{Name: "NVIDIA RTX", UUID: "GPU-b"}, "GPU-b", true},
		{"name only is ambiguous", gpu.Identity{Name: "NVIDIA RTX"}, "", false},
		{"absent", gpu.Identity{Name: "Other"}, "", false},
	}
	for _, tc := range cases {
		got, err := MatchDevice([]Device{a, b}, tc.id)
		if (err == nil) != tc.ok || got.Identity.UUID != tc.want {
			t.Errorf("%s: got %+v, %v", tc.name, got.Identity, err)
		}
	}
}
