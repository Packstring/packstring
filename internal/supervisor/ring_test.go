package supervisor

import (
	"strings"
	"testing"
)

// A zero-size ring holds nothing; last must not divide by its zero length.
func TestRingZeroSize(t *testing.T) {
	r := newRing(0)
	for _, n := range []int{-1, 0, 5} {
		if got := r.last(n); len(got) != 0 {
			t.Errorf("last(%d) on a zero-size ring = %v, want nothing", n, got)
		}
	}
}

func TestRingLast(t *testing.T) {
	r := newRing(5)
	for _, line := range []string{"a", "b", "c"} {
		r.add(line)
	}
	for n, want := range map[int]string{0: "abc", 2: "bc", 5: "abc", 9: "abc"} {
		if got := strings.Join(r.last(n), ""); got != want {
			t.Errorf("last(%d) before wrap = %q, want %q", n, got, want)
		}
	}

	for _, line := range []string{"d", "e", "f"} {
		r.add(line)
	}
	for n, want := range map[int]string{0: "bcdef", 2: "ef", 5: "bcdef", 9: "bcdef"} {
		if got := strings.Join(r.last(n), ""); got != want {
			t.Errorf("last(%d) after wrap = %q, want %q", n, got, want)
		}
	}
}
