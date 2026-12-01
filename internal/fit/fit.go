// Package fit contains the pure per-GPU VRAM headroom decision.
//
// Callers provide the estimate and live memory state. This keeps placement
// decisions deterministic and makes the same check usable by the tuner.
package fit

import (
	"fmt"

	"github.com/packstring/packstring/internal/calibration"
	"github.com/packstring/packstring/internal/gpu"
)

const (
	Fits    = "fits"
	Tight   = "tight"
	WontFit = "wont-fit"

	// DefaultHeadroomMiB is the reserve for a discrete GPU before a vision
	// projector's additional reserve is applied.
	DefaultHeadroomMiB = 1536
	VisionExtraMiB     = 512
)

// Target is one physical adapter. FreeMiB is memory available after other
// applications have been accounted for, before Packstring's reserve.
type Target struct {
	GPU             int
	Identity        gpu.Identity
	Name            string
	FreeMiB         int
	HeadroomMiB     int
	Integrated      bool
	AllowIntegrated bool
	Known           bool
}

// Input is all changing state needed by Check. EstimateMiB is in target order,
// so split ratios describe the same order without using an adapter index.
// Context is carried through for UI/tuner diagnostics; the estimator has
// already applied it when it produced EstimateMiB.
type Input struct {
	EstimateMiB []int
	Context     int
	Split       []int
	Vision      bool
	Correction  calibration.Correction
	Targets     []Target
}

type GPUResult struct {
	GPU          int          `json:"gpu"`
	Identity     gpu.Identity `json:"identity"`
	Name         string       `json:"name"`
	NeededMiB    int          `json:"neededMiB"`
	AvailableMiB int          `json:"availableMiB"`
	HeadroomMiB  int          `json:"headroomMiB"`
	MarginMiB    int          `json:"marginMiB"`
	Verdict      string       `json:"verdict"`
	Source       string       `json:"source"`
	Reason       string       `json:"reason"`
}

type Result struct {
	Context int         `json:"context"`
	Overall string      `json:"overall"`
	Source  string      `json:"source"`
	GPUs    []GPUResult `json:"gpus"`
	Error   string      `json:"error"`
}

// Check returns a verdict for every target and an overall verdict. A caller
// should pass an explicit HeadroomMiB for every target; this is intentionally
// not read from settings so the auto-tuner can supply its own reserve.
func Check(in Input) Result {
	out := Result{Context: in.Context, Source: source(in.Correction)}
	if len(in.Targets) == 0 {
		out.Error = "no GPU target"
		return out
	}
	if len(in.EstimateMiB) != len(in.Targets) {
		out.Error = fmt.Sprintf("estimate has %d GPU entries for %d targets", len(in.EstimateMiB), len(in.Targets))
		out.Overall = WontFit
		return out
	}
	if len(in.Split) > 0 && len(in.Split) != len(in.Targets) {
		out.Error = "split ratio count does not match GPU target count"
		out.Overall = WontFit
		return out
	}
	if len(in.Split) > 1 {
		total := 0
		for _, ratio := range in.Split {
			if ratio <= 0 {
				out.Error = "split ratios must be positive"
				out.Overall = WontFit
				return out
			}
			total += ratio
		}
		if total != 100 {
			out.Error = "split ratios must add up to 100"
			out.Overall = WontFit
			return out
		}
	}

	out.Overall = Fits
	for i, target := range in.Targets {
		headroom := max(target.HeadroomMiB, 0)
		if headroom == 0 {
			headroom = DefaultHeadroomMiB
		}
		if in.Vision {
			headroom += VisionExtraMiB
		}
		need := calibration.ApplyMiB(max(in.EstimateMiB[i], 0), in.Correction)
		margin := target.FreeMiB - headroom - need
		row := GPUResult{GPU: target.GPU, Identity: target.Identity, Name: target.Name,
			NeededMiB: need, AvailableMiB: max(target.FreeMiB, 0), HeadroomMiB: headroom,
			MarginMiB: margin, Verdict: Fits, Source: out.Source}
		switch {
		case target.Integrated && !target.AllowIntegrated:
			row.Verdict = WontFit
			row.Reason = "integrated GPU is disabled for placement"
		case !target.Known:
			row.Verdict = Tight
			row.Reason = "live VRAM is unavailable; check again before loading"
		case margin >= 0:
			row.Verdict = Fits
		case margin >= -2*headroom:
			row.Verdict = Tight
			if left := target.FreeMiB - need; left >= 0 {
				row.Reason = fmt.Sprintf("leaves %d MiB free, less than the %d MiB headroom", left, headroom)
			} else {
				row.Reason = fmt.Sprintf("needs %d MiB more than is free now", -left)
			}
		default:
			row.Verdict = WontFit
		}
		out.GPUs = append(out.GPUs, row)
		if row.Verdict == WontFit {
			out.Overall = WontFit
		} else if row.Verdict == Tight && out.Overall == Fits {
			out.Overall = Tight
		}
	}
	return out
}

func source(c calibration.Correction) string {
	if c.Count >= 3 {
		return "calibrated"
	}
	return "estimated"
}
