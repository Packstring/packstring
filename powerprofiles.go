package main

import (
	"github.com/packstring/packstring/internal/gpu"
	"github.com/packstring/packstring/internal/logstore"
	"github.com/packstring/packstring/internal/power"
)

// applyAutomaticPower is deliberately best-effort: a missing service or a
// vendor without a setter must not prevent a model from loading.
func (s *LanesService) applyAutomaticPower(modelID string) {
	if s == nil || s.power == nil || s.settings == nil || !s.settings.get().PowerApplyAutomatically {
		return
	}
	view := s.Get()
	indexes := modelGPUIndexes(view, modelID)
	if len(indexes) == 0 {
		return
	}
	profile := power.ChooseProfile(modelID)
	physical := s.gpuInfo()
	s.powerMu.Lock()
	defer s.powerMu.Unlock()
	for _, index := range indexes {
		for _, g := range physical {
			if g.Index != index {
				continue
			}
			if _, err := s.power.ApplyProfile(gpu.IdentityOf(g), profile); err != nil {
				logEvent(modelID, logstore.Warn, "automatic power profile %s was not applied: %v", profile, err)
			}
		}
	}
}

func (s *LanesService) restoreUnusedAutomaticPower() {
	if s == nil || s.power == nil || s.settings == nil || !s.settings.get().PowerApplyAutomatically {
		return
	}
	view := s.Get()
	needed := map[int]bool{}
	for _, lane := range view.Lanes {
		for _, model := range lane.Models {
			if model.State == "ready" || model.State == "starting" {
				for _, index := range model.GPUs {
					needed[index] = true
				}
			}
		}
	}
	for _, model := range view.Split {
		if model.State == "ready" || model.State == "starting" {
			for _, index := range model.GPUs {
				needed[index] = true
			}
		}
	}
	physical := s.gpuInfo()
	s.powerMu.Lock()
	defer s.powerMu.Unlock()
	for _, g := range physical {
		if needed[g.Index] {
			continue
		}
		if err := s.power.Restore(gpu.IdentityOf(g)); err != nil {
			logEvent("", logstore.Warn, "automatic power restore for %s failed: %v", g.Name, err)
		}
	}
}

func modelGPUIndexes(view LanesView, modelID string) []int {
	var out []int
	for _, lane := range view.Lanes {
		for _, model := range lane.Models {
			if model.ID == modelID {
				out = append(out, model.GPUs...)
			}
		}
	}
	for _, model := range view.Split {
		if model.ID == modelID {
			out = append(out, model.GPUs...)
		}
	}
	return uniqueInts(out)
}

func uniqueInts(values []int) []int {
	seen := make(map[int]bool, len(values))
	out := make([]int, 0, len(values))
	for _, value := range values {
		if !seen[value] {
			seen[value] = true
			out = append(out, value)
		}
	}
	return out
}
