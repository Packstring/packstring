//go:build windows

package gpu

import (
	"fmt"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// AMD telemetry through ADL (atiadlxx.dll, installed with the Adrenalin
// driver). Plain C API, called with syscall; no cgo. Layouts are from the ADL
// SDK's adl_structures.h (GPUOpen-LibrariesAndSDKs/display-library). C int is
// 32-bit on Windows, hence int32; ADL_MAX_PATH is 256.

type adlSingleSensorData struct { // adl_structures.h: ADLSingleSensorData
	supported int32 // int supported
	value     int32 // int value
}

type adlPMLogDataOutput struct { // adl_structures.h: ADLPMLogDataOutput
	size    int32                                   // int size (bytes, 2052)
	sensors [adlPMLogMaxSensors]adlSingleSensorData // sensors[ADL_PMLOG_MAX_SENSORS]
}

// adl_structures.h: AdapterInfo, with the fields under
// "#if defined (_WIN32) || defined (_WIN64)". sizeof == 1572.
type adlAdapterInfo struct {
	size           int32     // iSize
	adapterIndex   int32     // iAdapterIndex
	udid           [256]byte // strUDID[ADL_MAX_PATH]
	busNumber      int32     // iBusNumber
	deviceNumber   int32     // iDeviceNumber
	functionNumber int32     // iFunctionNumber
	vendorID       int32     // iVendorID
	adapterName    [256]byte // strAdapterName[ADL_MAX_PATH]
	displayName    [256]byte // strDisplayName[ADL_MAX_PATH]
	present        int32     // iPresent
	exist          int32     // iExist (Windows only)
	driverPath     [256]byte // strDriverPath[ADL_MAX_PATH]
	driverPathExt  [256]byte // strDriverPathExt[ADL_MAX_PATH]
	pnpString      [256]byte // strPNPString[ADL_MAX_PATH]
	osDisplayIndex int32     // iOSDisplayIndex
}

var (
	adlDLL            = windows.NewLazySystemDLL("atiadlxx.dll")
	adlCreate         = adlDLL.NewProc("ADL2_Main_Control_Create")
	adlDestroy        = adlDLL.NewProc("ADL2_Main_Control_Destroy")
	adlAdapterCount   = adlDLL.NewProc("ADL2_Adapter_NumberOfAdapters_Get")
	adlAdapterInfoGet = adlDLL.NewProc("ADL2_Adapter_AdapterInfo_Get")
	adlPMLog          = adlDLL.NewProc("ADL2_New_QueryPMLogData_Get")

	adlAllocationMu sync.Mutex
	adlAllocations  = map[uintptr][]byte{}

	// One ADL context for the process: creating one per sample is slow and
	// each create can call the allocator below.
	adlMu      sync.Mutex
	adlContext uintptr
	adlErr     error
	adlOnce    bool
)

// ADL's allocator callback (ADL_MAIN_MALLOC_CALLBACK, void* (*)(int)) has to
// return memory that stays valid after it returns. Retaining it until process
// exit is safer than freeing memory the driver may still reference; on the
// 7900 XTX machine ADL made no allocations at all for these calls. The
// argument is a C int, so only the low 32 bits of the register are defined.
var adlAllocCallback = syscall.NewCallback(func(size uintptr) uintptr {
	n := int32(uint32(size))
	if n <= 0 || n > 64<<20 {
		return 0
	}
	buf := make([]byte, n)
	ptr := uintptr(unsafe.Pointer(&buf[0]))
	adlAllocationMu.Lock()
	adlAllocations[ptr] = buf
	adlAllocationMu.Unlock()
	return ptr
})

type adlAdapter struct {
	index int
	name  string
	bus   int
}

func adlResult(name string, result uintptr) error {
	if int32(result) != 0 {
		return fmt.Errorf("%s: ADL error %d", name, int32(result))
	}
	return nil
}

// withADL runs fn with the shared ADL context, creating it on first use. A
// missing DLL (no AMD driver) or a failed create is remembered and returned
// as "not available" every time after, without retrying the load.
func withADL(fn func(uintptr) error) error {
	adlMu.Lock()
	defer adlMu.Unlock()
	if !adlOnce {
		adlOnce = true
		if err := adlDLL.Load(); err != nil {
			adlErr = fmt.Errorf("ADL unavailable: %w", err)
		} else {
			var ctx uintptr
			r, _, _ := adlCreate.Call(adlAllocCallback, 1, uintptr(unsafe.Pointer(&ctx)))
			if err := adlResult("ADL2_Main_Control_Create", r); err != nil {
				adlErr = err
			} else {
				adlContext = ctx
			}
		}
	}
	if adlErr != nil {
		return adlErr
	}
	return fn(adlContext)
}

// closeADL destroys the shared context (on shutdown).
func closeADL() {
	adlMu.Lock()
	defer adlMu.Unlock()
	if adlContext != 0 {
		adlDestroy.Call(adlContext)
		adlContext = 0
	}
	adlOnce, adlErr = false, nil
}

func adlAdapters() ([]adlAdapter, error) {
	var out []adlAdapter
	err := withADL(func(ctx uintptr) error {
		var err error
		out, err = adlAdaptersIn(ctx)
		return err
	})
	return out, err
}

// adlAdaptersIn lists one ADL adapter per physical GPU. ADL reports several
// adapter indexes per GPU (one per display output: 14 on the 3-GPU machine,
// NVIDIA's included) and ADL2_Adapter_Active_Get says 0 for a GPU with no
// desktop on it (the compute 7900 XTX), so it is not used as a filter; the
// first index per PCI bus is kept. Non-AMD entries are dropped by vendor.
func adlAdaptersIn(ctx uintptr) ([]adlAdapter, error) {
	var count int32
	r, _, _ := adlAdapterCount.Call(ctx, uintptr(unsafe.Pointer(&count)))
	if err := adlResult("ADL2_Adapter_NumberOfAdapters_Get", r); err != nil {
		return nil, err
	}
	if count <= 0 {
		return nil, nil
	}
	if count > 1024 {
		return nil, fmt.Errorf("ADL adapter count is unreasonable: %d", count)
	}
	infos := make([]adlAdapterInfo, int(count))
	for i := range infos {
		infos[i].size = int32(unsafe.Sizeof(infos[i]))
	}
	r, _, _ = adlAdapterInfoGet.Call(ctx, uintptr(unsafe.Pointer(&infos[0])), uintptr(len(infos))*unsafe.Sizeof(infos[0]))
	if err := adlResult("ADL2_Adapter_AdapterInfo_Get", r); err != nil {
		return nil, err
	}
	return dedupeADLAdapters(infos), nil
}

func dedupeADLAdapters(infos []adlAdapterInfo) []adlAdapter {
	seen := map[int32]bool{}
	var out []adlAdapter
	for _, info := range infos {
		if info.adapterIndex < 0 || seen[info.busNumber] || !isAMDUDID(adlCString(info.udid[:])) {
			continue
		}
		name := adlCString(info.adapterName[:])
		if name == "" {
			continue
		}
		seen[info.busNumber] = true
		out = append(out, adlAdapter{index: int(info.adapterIndex), name: name, bus: int(info.busNumber)})
	}
	return out
}

// isAMDUDID: the UDID is the PnP id, e.g. "PCI_VEN_1002&DEV_744C&...". ADL's
// iVendorID isn't the PCI vendor (it reads 0x3ea for AMD, 0xa for NVIDIA).
func isAMDUDID(udid string) bool {
	return strings.Contains(strings.ToUpper(udid), "VEN_1002")
}

func adlSamples() ([]Sample, error) {
	var out []Sample
	err := withADL(func(ctx uintptr) error {
		adapters, err := adlAdaptersIn(ctx)
		if err != nil {
			return err
		}
		for _, adapter := range adapters {
			var raw adlPMLogDataOutput
			r, _, _ := adlPMLog.Call(ctx, uintptr(adapter.index), uintptr(unsafe.Pointer(&raw)))
			if r != 0 {
				continue // one unsupported adapter must not hide the others
			}
			var sensors adlSensorArray
			for i, sensor := range raw.sensors {
				sensors[i] = adlSensor{supported: sensor.supported != 0, value: sensor.value}
			}
			v := parseADLSensors(sensors)
			out = append(out, Sample{Name: adapter.name, PCIBus: adapter.bus, TempC: v.tempC, HotspotC: v.hotspotC,
				TempAvailable: v.tempAvailable || v.hotspotAvailable, PowerW: v.powerW, PowerAvailable: v.powerAvailable,
				GPUClockMHz: v.gpuClockMHz, MemoryClockMHz: v.memoryClockMHz, ClocksAvailable: v.clocksAvailable,
				UtilPct: v.utilPct, UtilAvailable: v.utilAvailable})
		}
		return nil
	})
	return out, err
}

func adlCString(b []byte) string {
	if i := strings.IndexByte(string(b), 0); i >= 0 {
		b = b[:i]
	}
	return strings.TrimSpace(string(b))
}
