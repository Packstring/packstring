//go:build linux

package power

import "testing"

func TestNormalizePCIMatchesSysfs(t *testing.T) {
	cases := map[string]string{
		"00000000:03:00.0":   "0000:03:00.0", // nvidia-smi
		"0000:03:00.0":       "0000:03:00.0", // sysfs
		" 00000000:0A:00.0 ": "0000:0a:00.0",
	}
	for raw, want := range cases {
		if got := normalizePCI(raw); got != want {
			t.Errorf("normalizePCI(%q) = %q, want %q", raw, got, want)
		}
	}
}
