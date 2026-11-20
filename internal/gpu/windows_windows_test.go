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
