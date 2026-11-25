package main

import (
	"sync"

	"github.com/packstring/packstring/internal/gpu"
)

// GPUService exposes GPU discovery and live VRAM to the frontend.
type GPUService struct {
	provider gpu.Provider
	mu       sync.Mutex
	history  *gpu.HistoryStore
}

func (s *GPUService) p() gpu.Provider {
	if s.provider == nil {
		s.provider = gpu.Windows{}
	}
	return s.provider
}

// List returns the installed GPUs (any vendor).
func (s *GPUService) List() ([]gpu.GPU, error) { return s.p().List() }

// Sample returns current VRAM and telemetry, with a short history per GPU.
func (s *GPUService) Sample() ([]gpu.Sample, error) {
	samples, err := s.p().Sample()
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	if s.history == nil {
		s.history = gpu.NewHistoryStore()
	}
	history := s.history
	s.mu.Unlock()
	return history.Add(samples), nil
}

// ServiceShutdown releases the Windows provider's persistent counter handles.
func (s *GPUService) ServiceShutdown() error {
	if c, ok := s.p().(interface{ Close() error }); ok {
		return c.Close()
	}
	return nil
}
