package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/packstring/packstring/internal/bench"
	"github.com/packstring/packstring/internal/gpu"
	"github.com/packstring/packstring/internal/power"
)

// PowerSweep runs the existing short llama-bench once at stock and four
// lower caps. It is deliberately a separate, explicit action: no profile is
// applied just because this method is available.
func (s *BenchService) PowerSweep(modelPath string, gpuIndex int, buildPath, preset string) error {
	if s == nil || s.store == nil {
		return errors.New("benchmark results file is unavailable")
	}
	if s.power == nil {
		return errors.New("power sweep is unavailable")
	}
	target, physical, err := s.sweepTarget(gpuIndex, buildPath)
	if err != nil {
		return err
	}
	view, err := s.power.View()
	if err != nil || !view.Available {
		if view.Note != "" {
			return errors.New(view.Note)
		}
		return errors.New("power sweep needs the Windows service")
	}
	var pd power.Device
	found := false
	for _, candidate := range view.Snapshot.Devices {
		if gpu.SameIdentity(candidate.Identity, gpu.IdentityOf(physical)) {
			pd, found = candidate, true
			break
		}
	}
	if !found || pd.DefaultW <= 0 {
		return fmt.Errorf("power limits are unavailable for %s", physical.Name)
	}
	settings, err := bench.SettingsForPreset(preset)
	if err != nil {
		return err
	}
	if strings.TrimSpace(modelPath) == "" {
		return errors.New("model path is empty")
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.mu.Lock()
	if s.running {
		s.mu.Unlock()
		cancel()
		return errors.New("a benchmark is already running")
	}
	s.running, s.cancel, s.pid = true, cancel, 0
	s.mu.Unlock()
	go s.runPowerSweep(ctx, cancel, modelPath, physical, target, pd, settings, preset)
	return nil
}

func (s *BenchService) runPowerSweep(ctx context.Context, cancel context.CancelFunc, modelPath string, physical gpu.GPU, target benchTarget, pd power.Device, settings bench.Settings, preset string) {
	defer cancel()
	defer s.finish()
	restored := false
	defer func() {
		if !restored {
			_ = s.power.Restore(pd.Identity)
		}
	}()
	steps := power.SweepSteps(pd.DefaultW, pd.MinW, pd.MaxW)
	var stock float64
	completed := 0
	for i, watts := range steps {
		if ctx.Err() != nil {
			s.emit(BenchProgress{ModelPath: modelPath, State: "cancelled", Completed: i, Total: len(steps), Message: "Power sweep cancelled"})
			return
		}
		if _, err := s.power.Apply(power.SetRequest{Identity: pd.Identity, Watts: watts}); err != nil {
			s.emit(BenchProgress{ModelPath: modelPath, State: "failed", Completed: i, Total: len(steps), Error: err.Error(), Message: "Power sweep failed"})
			return
		}
		before, energyErr := s.power.Energy(pd.Identity)
		r, stderr, runErr := s.runOne(ctx, modelPath, target, preset, settings, physical, fileSize(modelPath))
		after, afterErr := s.power.Energy(pd.Identity)
		if runErr != nil {
			message := runErr.Error()
			if stderr != "" {
				message += ": " + stderr
			}
			s.emit(BenchProgress{ModelPath: modelPath, State: "failed", Completed: i, Total: len(steps), Error: message, Message: "Power sweep failed"})
			return
		}
		r.PowerLimitW = watts
		r.PowerPercent = watts / pd.DefaultW * 100
		r.PowerStock = i == 0
		if energyErr == nil && afterErr == nil && after >= before {
			r.EnergyMiliJ = after - before
			tokens := float64(settings.Generation * settings.Repetitions)
			if r.EnergyMiliJ > 0 {
				r.TokPerWatt = tokens / (float64(r.EnergyMiliJ) / 1000)
			}
		} else if watts > 0 {
			// A backend without an energy counter still gives a useful, clearly
			// approximate score from the measured generation power.
			r.TokPerWatt = r.GenerationTokS / watts
		}
		if i == 0 {
			stock = r.GenerationTokS
		}
		if err := s.store.Record(r); err != nil {
			s.emit(BenchProgress{ModelPath: modelPath, State: "failed", Completed: i, Total: len(steps), Error: err.Error(), Message: "Power sweep failed"})
			return
		}
		completed = i + 1
		s.emit(BenchProgress{ModelPath: modelPath, State: "running", BuildPath: target.view.Path, BuildLabel: target.view.Label, Completed: i + 1, Total: len(steps), Result: &r,
			Message: fmt.Sprintf("%.0f W: %.1f tok/s, %.3f tok/W", watts, r.GenerationTokS, r.TokPerWatt)})
		if i > 0 && stock > 0 && r.GenerationTokS < stock*0.85 {
			break
		}
	}
	if err := s.power.Restore(pd.Identity); err != nil {
		s.emit(BenchProgress{ModelPath: modelPath, State: "failed", Error: "stock power restore failed: " + err.Error(), Message: "Power sweep failed"})
		return
	}
	restored = true
	s.emit(BenchProgress{ModelPath: modelPath, State: "finished", Completed: completed, Total: len(steps), Message: "Power sweep complete; stock limits restored"})
}

func fileSize(path string) int64 {
	st, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return st.Size()
}

func (s *BenchService) PowerResults(modelPath string) []bench.Record {
	rows := s.Results(modelPath)
	out := make([]bench.Record, 0, len(rows))
	for _, row := range rows {
		if row.PowerLimitW > 0 {
			out = append(out, row)
		}
	}
	return out
}

func (s *BenchService) SuggestedPower(modelPath string) (power.SweepResult, bool) {
	rows := s.PowerResults(modelPath)
	results := make([]power.SweepResult, 0, len(rows))
	for _, row := range rows {
		results = append(results, power.SweepResult{Watts: row.PowerLimitW, Percent: row.PowerPercent, Generation: row.GenerationTokS, TokPerWatt: row.TokPerWatt, EnergyMiliJ: int64(row.EnergyMiliJ), Stock: row.PowerStock})
	}
	return power.PickSuggestedCap(results)
}
