package main

import "testing"

func TestClampZoom(t *testing.T) {
	for in, want := range map[float64]float64{0: 1, -1: 1, 1.04: 1, 1.26: 1.3, 0.1: 0.5, 5: 2} {
		if got := clampZoom(in); got < want-1e-9 || got > want+1e-9 {
			t.Errorf("clampZoom(%v) = %v, want %v", in, got, want)
		}
	}
}
