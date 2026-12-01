//go:build !linux && !windows

package power

import (
	"errors"
	"github.com/packstring/packstring/internal/gpu"
)

type Other struct{}

func NewDefault() Backend { return Other{} }
func (Other) Devices() ([]Device, error) {
	return nil, errors.New("power control is not supported on this OS")
}
func (Other) SetLimit(gpu.Identity, float64) (Device, error) {
	return Device{}, errors.New("power control is not supported on this OS")
}
func (Other) RestoreDefault(gpu.Identity) (Device, error) {
	return Device{}, errors.New("power control is not supported on this OS")
}
func (Other) Energy(gpu.Identity) (uint64, error) {
	return 0, errors.New("energy counter is not supported on this OS")
}
func (Other) SetLockedClocks(gpu.Identity, int, int) error {
	return errors.New("locked clocks are not supported on this OS")
}
func (Other) ResetLockedClocks(gpu.Identity) error { return nil }
