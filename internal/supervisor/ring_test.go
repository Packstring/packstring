package supervisor

import "testing"

// A zero-size ring holds nothing; last must not divide by its zero length.
func TestRingZeroSize(t *testing.T) {
	r := newRing(0)
	for _, n := range []int{-1, 0, 5} {
		if got := r.last(n); len(got) != 0 {
			t.Errorf("last(%d) on a zero-size ring = %v, want nothing", n, got)
		}
	}
}
