package capacity

import "testing"

// The case from the #4 hardware test: LM Studio held ~15 GB of the 24 GB card.
func TestForModelsAndBlocked(t *testing.T) {
	const total, other = 24560, 14830
	if got := ForModels(total, other); got != 8194 {
		t.Errorf("ForModels = %d, want 8194", got)
	}
	if ForModels(4000, 9000) != 0 {
		t.Error("ForModels should not go negative")
	}
	for need, want := range map[int]bool{
		0:     false, // unknown size
		8000:  false, // fits beside LM Studio
		12000: true,  // only LM Studio is in the way
		30000: false, // too big for the card anyway
	} {
		if got := BlockedByOthers(need, total, other); got != want {
			t.Errorf("BlockedByOthers(%d) = %v, want %v", need, got, want)
		}
	}
}

func TestPoolOverstated(t *testing.T) {
	cases := []struct {
		name                        string
		total, pool, other, planned int
		want                        bool
	}{
		{"LM Studio crowds a 9 GB plan", 24560, 23500, 14830, 9000, true},
		{"small plan fits beside it", 24560, 23500, 14830, 6000, false},
		{"desktop only", 24560, 23500, 600, 23000, false},
		{"plan bigger than pool is capped", 16376, 15352, 5000, 40000, true},
		{"nothing planned", 24560, 23500, 14830, 0, false},
	}
	for _, c := range cases {
		if got := PoolOverstated(c.total, c.pool, c.other, c.planned); got != c.want {
			t.Errorf("%s: PoolOverstated = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestSignificant(t *testing.T) {
	for _, c := range []struct {
		total, other int
		want         bool
	}{{24560, 600, false}, {24560, 2100, true}, {8192, 900, true}, {8192, 700, false}} {
		if got := Significant(c.total, c.other); got != c.want {
			t.Errorf("Significant(%d, %d) = %v, want %v", c.total, c.other, got, c.want)
		}
	}
}
