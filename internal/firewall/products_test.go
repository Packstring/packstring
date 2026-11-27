package firewall

import "testing"

func TestProductEnabled(t *testing.T) {
	cases := map[uint32]bool{
		0x041000: true,  // on, definitions up to date (seen for ESET)
		0x041010: true,  // on, out of date
		0x040000: false, // off
		0x060100: false, // snoozed
		0x000000: false,
	}
	for state, want := range cases {
		if got := productEnabled(state); got != want {
			t.Errorf("productEnabled(%#x) = %v, want %v", state, got, want)
		}
	}
}
