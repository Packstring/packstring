package fit

import (
	"testing"

	"github.com/packstring/packstring/internal/calibration"
	"github.com/packstring/packstring/internal/gpu"
)

func target(name string, free, headroom int) Target {
	return Target{GPU: len(name), Identity: gpu.Identity{Name: name}, Name: name, FreeMiB: free, HeadroomMiB: headroom, Known: true}
}

func TestCheckTable(t *testing.T) {
	cases := []struct {
		name    string
		input   Input
		overall string
		rows    []string
		source  string
	}{
		{"fits one GPU", Input{Context: 8192, EstimateMiB: []int{7000}, Targets: []Target{target("7900", 10000, 1536)}}, Fits, []string{Fits}, "estimated"},
		{"tight within two headrooms", Input{EstimateMiB: []int{9000}, Targets: []Target{target("7900", 10000, 1536)}}, Tight, []string{Tight}, "estimated"},
		{"wont fit", Input{EstimateMiB: []int{13000}, Targets: []Target{target("4070", 10000, 1536)}}, WontFit, []string{WontFit}, "estimated"},
		{"split rows", Input{EstimateMiB: []int{9000, 6000}, Split: []int{60, 40}, Targets: []Target{target("7900", 11000, 1536), target("4070", 8000, 1536)}}, Fits, []string{Fits, Fits}, "estimated"},
		{"vision adds reserve", Input{EstimateMiB: []int{8000}, Vision: true, Targets: []Target{target("7900", 9500, 1536)}}, Tight, []string{Tight}, "estimated"},
		{"calibration wins", Input{EstimateMiB: []int{9500}, Correction: calibration.Correction{Factor: 1.1, Count: 3}, Targets: []Target{target("7900", 10500, 1536)}}, Tight, []string{Tight}, "calibrated"},
		{"disabled integrated", Input{EstimateMiB: []int{1000}, Targets: []Target{{GPU: 2, Name: "iGPU", Identity: gpu.Identity{Name: "iGPU"}, FreeMiB: 48000, HeadroomMiB: 1536, Integrated: true, Known: true}}}, WontFit, []string{WontFit}, "estimated"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Check(tc.input)
			if got.Overall != tc.overall || got.Source != tc.source || len(got.GPUs) != len(tc.rows) {
				t.Fatalf("result = %+v, want overall=%q source=%q rows=%v", got, tc.overall, tc.source, tc.rows)
			}
			for i, want := range tc.rows {
				if got.GPUs[i].Verdict != want {
					t.Errorf("GPU %d verdict = %q, want %q", i, got.GPUs[i].Verdict, want)
				}
			}
		})
	}
}

func TestCheckRejectsBadSplit(t *testing.T) {
	r := Check(Input{EstimateMiB: []int{1, 1}, Split: []int{70, 20}, Targets: []Target{target("a", 10, 1), target("b", 10, 1)}})
	if r.Overall != WontFit || r.Error == "" {
		t.Fatalf("bad split result = %+v", r)
	}
}

func TestTightReasonShowsSpaceLeft(t *testing.T) {
	in := Input{EstimateMiB: []int{9000}, Targets: []Target{{GPU: 0, Name: "card", FreeMiB: 10000, HeadroomMiB: 1536, Known: true}}}
	got := Check(in).GPUs[0]
	if got.Verdict != Tight || got.Reason != "leaves 1000 MiB free, less than the 1536 MiB headroom" {
		t.Fatalf("got %s %q", got.Verdict, got.Reason)
	}
	in.EstimateMiB[0] = 11000
	got = Check(in).GPUs[0]
	if got.Verdict != Tight || got.Reason != "needs 1000 MiB more than is free now" {
		t.Fatalf("got %s %q", got.Verdict, got.Reason)
	}
}

func TestCheckRejectsMissingOrMismatchedInputs(t *testing.T) {
	targets := []Target{target("a", 10000, 1536), target("b", 10000, 1536)}
	for _, tc := range []struct {
		name, overall string
		in            Input
	}{
		{name: "no targets", overall: "", in: Input{EstimateMiB: []int{1}}},
		{name: "estimate count", overall: WontFit, in: Input{EstimateMiB: []int{1}, Targets: targets}},
		{name: "split count", overall: WontFit, in: Input{EstimateMiB: []int{1, 1}, Split: []int{100}, Targets: targets}},
		{name: "nonpositive ratio", overall: WontFit, in: Input{EstimateMiB: []int{1, 1}, Split: []int{0, 100}, Targets: targets}},
		{name: "wrong ratio total", overall: WontFit, in: Input{EstimateMiB: []int{1, 1}, Split: []int{60, 30}, Targets: targets}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Check(tc.in)
			if got.Error == "" || got.Overall != tc.overall {
				t.Fatalf("Check = %+v, want input error and overall %q", got, tc.overall)
			}
		})
	}
}

func TestCheckUsesDefaultHeadroomAndUnknownVRAMVerdict(t *testing.T) {
	got := Check(Input{EstimateMiB: []int{1}, Targets: []Target{{GPU: 1, Name: "unknown", FreeMiB: 1, Known: false}}})
	if got.Overall != Tight || len(got.GPUs) != 1 || got.GPUs[0].HeadroomMiB != DefaultHeadroomMiB || got.GPUs[0].Verdict != Tight {
		t.Fatalf("unknown target result = %+v", got)
	}
}
