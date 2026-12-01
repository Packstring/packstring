package gpu

import "testing"

func TestIdentityKeyIgnoresVolatileFields(t *testing.T) {
	a := GPU{Index: 0, LUID: "old", Name: "AMD Radeon(TM) Graphics", TotalMiB: 512}
	b := GPU{Index: 2, LUID: "new", Name: "AMD Radeon Graphics", TotalMiB: 512}
	if IdentityKey(IdentityOf(a)) != IdentityKey(IdentityOf(b)) {
		t.Fatal("identity key changed with adapter order or LUID")
	}
}

func TestLikelyIntegrated(t *testing.T) {
	for _, tc := range []struct {
		name              string
		dedicated, shared int
		want              bool
	}{
		{"shared memory adapter", 512, 48 * 1024, true},
		{"no dedicated memory", 0, 32 * 1024, true},
		{"discrete card", 16 * 1024, 0, false},
		{"small non-AMD dedicated without shared budget", 1024, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			vendor := "amd"
			if tc.name == "small non-AMD dedicated without shared budget" {
				vendor = "other"
			}
			if got := LikelyIntegrated(vendor, tc.dedicated, tc.shared); got != tc.want {
				t.Fatalf("LikelyIntegrated(%d, %d) = %v, want %v", tc.dedicated, tc.shared, got, tc.want)
			}
		})
	}
}
