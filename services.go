package main

import (
	"github.com/llamaswap-gui/llamaswap-gui/internal/gpu"
	"github.com/llamaswap-gui/llamaswap-gui/internal/placement"
)

// GPUService exposes GPU discovery and live VRAM to the frontend.
type GPUService struct {
	provider gpu.Provider
}

func (s *GPUService) p() gpu.Provider {
	if s.provider == nil {
		s.provider = gpu.Windows{}
	}
	return s.provider
}

// List returns the installed GPUs (any vendor).
func (s *GPUService) List() ([]gpu.GPU, error) { return s.p().List() }

// Sample returns current VRAM usage per GPU.
func (s *GPUService) Sample() ([]gpu.Sample, error) { return s.p().Sample() }

// PlacementService turns a placement into the llama-swap cmd/env it implies.
type PlacementService struct{}

// Preview is what the placement panel calls on every edit: it never fails,
// it reports problems as issues instead.
type Preview struct {
	Generated placement.Generated `json:"generated"`
	Issues    []placement.Issue   `json:"issues"`
}

func (PlacementService) Preview(p placement.Placement) Preview {
	out := Preview{Issues: p.Validate()}
	if g, err := p.Generate(); err == nil {
		out.Generated = g
	}
	return out
}
