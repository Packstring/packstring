//go:build !windows

package gpu

import "errors"

// Windows is only available on Windows; this stub keeps other platforms building.
type Windows struct{}

func (Windows) Name() string { return "windows" }
func (Windows) List() ([]GPU, error) {
	return nil, errors.New("windows provider not supported on this OS")
}
func (Windows) Sample() ([]Sample, error) {
	return nil, errors.New("windows provider not supported on this OS")
}
func (Windows) Processes() ([]ProcessUsage, error) {
	return nil, errors.New("windows provider not supported on this OS")
}
func (Windows) Close() error { return nil }
