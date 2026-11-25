//go:build windows

package gpu

import "testing"

// Smoke test against the real machine: lists adapters and samples VRAM.
// It only checks the calls succeed; the output is logged for humans (go test -v).
func TestWindowsProviderSmoke(t *testing.T) {
	gpus, err := Windows{}.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(gpus) == 0 {
		t.Skip("no hardware adapters (CI VM?)")
	}
	for _, g := range gpus {
		t.Logf("%d %-35s %-6s %6d MiB integrated=%v %s", g.Index, g.Name, g.Vendor, g.TotalMiB, g.Integrated, g.LUID)
	}
	samples, err := Windows{}.Sample()
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range samples {
		t.Logf("%d used=%d MiB free=%d MiB", s.Index, s.UsedMiB, s.FreeMiB)
	}
}

// Two identical NVIDIA cards: DXGI has no PCI bus for them, so they match
// nvidia-smi rows by name, and each must get its own row.
func TestMergeVendorSamplesIdenticalCards(t *testing.T) {
	dst := []Sample{{Index: 0, Name: "NVIDIA GeForce RTX 4070 Ti SUPER"}, {Index: 1, Name: "NVIDIA GeForce RTX 4070 Ti SUPER"}}
	smi := []Sample{
		{Name: "NVIDIA GeForce RTX 4070 Ti SUPER", PCIBus: 1, TempC: 40, TempAvailable: true},
		{Name: "NVIDIA GeForce RTX 4070 Ti SUPER", PCIBus: 2, TempC: 61, TempAvailable: true},
	}
	mergeVendorSamples(dst, smi)
	if dst[0].TempC != 40 || dst[1].TempC != 61 {
		t.Fatalf("temps = %d, %d; want 40, 61", dst[0].TempC, dst[1].TempC)
	}
}

func TestSameGPUNameIgnoresVendorWords(t *testing.T) {
	for _, c := range [][2]string{
		{"AMD Radeon RX 7900 XTX", "Radeon RX 7900 XTX"},
		{"AMD Radeon(TM) Graphics", "AMD Radeon Graphics"},
		{"NVIDIA GeForce RTX 4070 Ti SUPER", "GeForce RTX 4070 Ti SUPER"},
	} {
		if !sameGPUName(c[0], c[1]) {
			t.Errorf("%q and %q should match", c[0], c[1])
		}
	}
	if sameGPUName("AMD Radeon RX 7900 XTX", "AMD Radeon RX 7900 XT") {
		t.Error("7900 XTX and 7900 XT must not match")
	}
}
