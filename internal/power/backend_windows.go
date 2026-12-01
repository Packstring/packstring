//go:build windows

package power

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unsafe"

	"github.com/packstring/packstring/internal/gpu"
	"golang.org/x/sys/windows"
)

// windowsNVML is deliberately tiny: only documented functions needed for
// limits, energy and optional locked clocks are loaded lazily.
type windowsNVML struct {
	dll  *windows.LazyDLL
	init sync.Once
	err  error
}

func NewDefault() Backend { return &windowsNVML{} }

type nvmlDevice uintptr

func (n *windowsNVML) load() error {
	n.init.Do(func() {
		paths := []string{"nvml.dll"}
		if programFiles := os.Getenv("ProgramFiles"); programFiles != "" {
			paths = append([]string{filepath.Join(programFiles, "NVIDIA Corporation", "NVSMI", "nvml.dll")}, paths...)
		}
		if systemRoot := os.Getenv("SystemRoot"); systemRoot != "" {
			paths = append([]string{filepath.Join(systemRoot, "System32", "nvml.dll")}, paths...)
		}
		for _, path := range paths {
			dll := windows.NewLazyDLL(path)
			if err := dll.Load(); err == nil {
				n.dll = dll
				if code := nvmlCall(n.proc("nvmlInit_v2")); code != 0 {
					n.err = nvmlError(code)
				}
				return
			}
		}
		n.err = errors.New("nvml.dll was not found in NVSMI or System32")
	})
	return n.err
}

func (n *windowsNVML) proc(name string) *windows.LazyProc { return n.dll.NewProc(name) }

func nvmlError(code uintptr) error {
	if code == 0 {
		return nil
	}
	return fmt.Errorf("NVML error %d", code)
}

func (n *windowsNVML) handles() ([]nvmlDevice, error) {
	if err := n.load(); err != nil {
		return nil, err
	}
	var count uint32
	if err := nvmlError(nvmlCall(n.proc("nvmlDeviceGetCount_v2"), uintptr(unsafe.Pointer(&count)))); err != nil {
		return nil, err
	}
	out := make([]nvmlDevice, 0, count)
	for i := uint32(0); i < count; i++ {
		var handle nvmlDevice
		if err := nvmlError(nvmlCall(n.proc("nvmlDeviceGetHandleByIndex_v2"), uintptr(i), uintptr(unsafe.Pointer(&handle)))); err != nil {
			return nil, err
		}
		out = append(out, handle)
	}
	return out, nil
}

func (n *windowsNVML) deviceIdentity(handle nvmlDevice) (gpu.Identity, error) {
	var name, uuid [96]byte
	if err := nvmlError(nvmlCall(n.proc("nvmlDeviceGetName"), uintptr(handle), uintptr(unsafe.Pointer(&name[0])), uintptr(len(name)))); err != nil {
		return gpu.Identity{}, err
	}
	if err := nvmlError(nvmlCall(n.proc("nvmlDeviceGetUUID"), uintptr(handle), uintptr(unsafe.Pointer(&uuid[0])), uintptr(len(uuid)))); err != nil {
		return gpu.Identity{}, err
	}
	return gpu.Identity{Name: cString(name[:]), UUID: cString(uuid[:])}, nil
}

func (n *windowsNVML) read(handle nvmlDevice) (Device, error) {
	id, err := n.deviceIdentity(handle)
	if err != nil {
		return Device{}, err
	}
	var current, minW, maxW, defaultW uint32
	if err := nvmlError(nvmlCall(n.proc("nvmlDeviceGetPowerManagementLimit"), uintptr(handle), uintptr(unsafe.Pointer(&current)))); err != nil {
		return Device{}, err
	}
	if err := nvmlError(nvmlCall(n.proc("nvmlDeviceGetPowerManagementLimitConstraints"), uintptr(handle), uintptr(unsafe.Pointer(&minW)), uintptr(unsafe.Pointer(&maxW)))); err != nil {
		return Device{}, err
	}
	if err := nvmlError(nvmlCall(n.proc("nvmlDeviceGetPowerManagementDefaultLimit"), uintptr(handle), uintptr(unsafe.Pointer(&defaultW)))); err != nil {
		return Device{}, err
	}
	return Device{Identity: id, Vendor: "nvidia", CurrentW: float64(current) / 1000, DefaultW: float64(defaultW) / 1000,
		MinW: float64(minW) / 1000, MaxW: float64(maxW) / 1000, EnergyAvailable: true, ClocksAvailable: true}, nil
}

func (n *windowsNVML) Devices() ([]Device, error) {
	handles, err := n.handles()
	if err != nil {
		return nil, err
	}
	out := make([]Device, 0, len(handles))
	for _, handle := range handles {
		row, readErr := n.read(handle)
		if readErr != nil {
			return nil, readErr
		}
		out = append(out, row)
	}
	SortDevices(out)
	return out, nil
}

func (n *windowsNVML) find(id gpu.Identity) (nvmlDevice, Device, error) {
	handles, err := n.handles()
	if err != nil {
		return 0, Device{}, err
	}
	for _, handle := range handles {
		row, readErr := n.read(handle)
		if readErr == nil && gpu.SameIdentity(row.Identity, id) {
			return handle, row, nil
		}
	}
	return 0, Device{}, fmt.Errorf("GPU %q is not present", id.Name)
}

func (n *windowsNVML) SetLimit(id gpu.Identity, watts float64) (Device, error) {
	handle, row, err := n.find(id)
	if err != nil {
		return Device{}, err
	}
	watts = ClampWatts(watts, row.MinW, row.MaxW)
	if err := nvmlError(nvmlCall(n.proc("nvmlDeviceSetPowerManagementLimit"), uintptr(handle), uintptr(watts*1000))); err != nil {
		return Device{}, err
	}
	row.CurrentW = watts
	return row, nil
}

func (n *windowsNVML) RestoreDefault(id gpu.Identity) (Device, error) {
	_, row, err := n.find(id)
	if err != nil {
		return Device{}, err
	}
	return n.SetLimit(row.Identity, row.DefaultW)
}

func (n *windowsNVML) Energy(id gpu.Identity) (uint64, error) {
	handle, _, err := n.find(id)
	if err != nil {
		return 0, err
	}
	var millijoules uint64
	if err := nvmlError(nvmlCall(n.proc("nvmlDeviceGetTotalEnergyConsumption"), uintptr(handle), uintptr(unsafe.Pointer(&millijoules)))); err != nil {
		return 0, err
	}
	return millijoules, nil
}

func (n *windowsNVML) SetLockedClocks(id gpu.Identity, minMHz, maxMHz int) error {
	handle, _, err := n.find(id)
	if err != nil {
		return err
	}
	if minMHz < 0 || maxMHz < minMHz {
		return errors.New("locked clock range is invalid")
	}
	return nvmlError(nvmlCall(n.proc("nvmlDeviceSetGpuLockedClocks"), uintptr(handle), uintptr(minMHz), uintptr(maxMHz)))
}

func (n *windowsNVML) ResetLockedClocks(id gpu.Identity) error {
	handle, _, err := n.find(id)
	if err != nil {
		return err
	}
	return nvmlError(nvmlCall(n.proc("nvmlDeviceResetGpuLockedClocks"), uintptr(handle)))
}

func nvmlCall(proc *windows.LazyProc, args ...uintptr) uintptr {
	r, _, _ := proc.Call(args...)
	return r
}

func cString(b []byte) string {
	if i := strings.IndexByte(string(b), 0); i >= 0 {
		return strings.TrimSpace(string(b[:i]))
	}
	return strings.TrimSpace(string(b))
}
