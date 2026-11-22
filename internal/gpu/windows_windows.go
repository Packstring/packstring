//go:build windows

package gpu

import (
	"errors"
	"fmt"
	"strings"
	"syscall"
	"unsafe"
)

// Windows is a vendor-neutral provider: DXGI for the adapter list and the
// "GPU Adapter Memory" performance counters for live dedicated-VRAM usage.
type Windows struct{}

func (Windows) Name() string { return "windows" }

var (
	dxgi                  = syscall.NewLazyDLL("dxgi.dll")
	procCreateDXGIFactory = dxgi.NewProc("CreateDXGIFactory1")

	pdh                              = syscall.NewLazyDLL("pdh.dll")
	procPdhOpenQuery                 = pdh.NewProc("PdhOpenQueryW")
	procPdhAddEnglishCounter         = pdh.NewProc("PdhAddEnglishCounterW")
	procPdhCollectQueryData          = pdh.NewProc("PdhCollectQueryData")
	procPdhGetFormattedArray         = pdh.NewProc("PdhGetFormattedCounterArrayW")
	procPdhCloseQuery                = pdh.NewProc("PdhCloseQuery")
	iidIDXGIFactory1                 = syscall.GUID{Data1: 0x770aae78, Data2: 0xf26f, Data3: 0x4dba, Data4: [8]byte{0xa8, 0x29, 0x25, 0x3c, 0x83, 0xd1, 0xb3, 0x87}}
	errDXGINotFound          uintptr = 0x887A0002
)

const (
	vtblRelease       = 2
	vtblEnumAdapters1 = 12 // IUnknown(3) + IDXGIObject(4) + IDXGIFactory(5)
	vtblGetDesc1      = 10 // IUnknown(3) + IDXGIObject(4) + IDXGIAdapter(3)

	dxgiAdapterFlagSoftware = 2

	pdhFmtLarge   = 0x00000400
	pdhMoreData   = 0x800007D2
	integratedMax = 2 << 30 // adapters with < 2 GiB dedicated VRAM are treated as iGPUs
)

type luid struct {
	Low  uint32
	High int32
}

type adapterDesc1 struct {
	Description           [128]uint16
	VendorID              uint32
	DeviceID              uint32
	SubSysID              uint32
	Revision              uint32
	DedicatedVideoMemory  uintptr
	DedicatedSystemMemory uintptr
	SharedSystemMemory    uintptr
	AdapterLuid           luid
	Flags                 uint32
}

// comObject is the memory layout of any COM interface pointer: a pointer to its vtable.
type comObject struct{ vtbl *[32]uintptr }

func comCall(obj *comObject, index int, args ...uintptr) uintptr {
	r, _, _ := syscall.SyscallN(obj.vtbl[index], append([]uintptr{uintptr(unsafe.Pointer(obj))}, args...)...)
	return r
}

// List enumerates hardware adapters via DXGI (software adapters are skipped).
func (Windows) List() ([]GPU, error) {
	var factory *comObject
	if hr, _, _ := procCreateDXGIFactory.Call(uintptr(unsafe.Pointer(&iidIDXGIFactory1)), uintptr(unsafe.Pointer(&factory))); hr != 0 {
		return nil, fmt.Errorf("CreateDXGIFactory1: 0x%08x", hr)
	}
	defer comCall(factory, vtblRelease)

	// Adapters that Windows tracks in the perf counters. Used below to drop
	// phantom duplicates (seen over RDP: the same card listed twice, with the
	// second LUID unknown to the counters).
	live, _ := adapterDedicatedUsage()
	type hwKey struct{ vendor, device, subsys, rev uint32 }
	seenHW := map[hwKey]bool{}

	var gpus []GPU
	for i := uintptr(0); ; i++ {
		var adapter *comObject
		hr := comCall(factory, vtblEnumAdapters1, i, uintptr(unsafe.Pointer(&adapter)))
		if hr == errDXGINotFound {
			break
		}
		if hr != 0 {
			return gpus, fmt.Errorf("EnumAdapters1: 0x%08x", hr)
		}
		var d adapterDesc1
		hr = comCall(adapter, vtblGetDesc1, uintptr(unsafe.Pointer(&d)))
		comCall(adapter, vtblRelease)
		if hr != 0 || d.Flags&dxgiAdapterFlagSoftware != 0 {
			continue
		}
		k := hwKey{d.VendorID, d.DeviceID, d.SubSysID, d.Revision}
		_, tracked := live[luidString(d.AdapterLuid)]
		if seenHW[k] && live != nil && !tracked {
			continue
		}
		seenHW[k] = true
		gpus = append(gpus, GPU{
			Index:      len(gpus),
			Name:       syscall.UTF16ToString(d.Description[:]),
			Vendor:     VendorFromPCI(d.VendorID),
			LUID:       luidString(d.AdapterLuid),
			TotalMiB:   int(d.DedicatedVideoMemory >> 20),
			Integrated: uint64(d.DedicatedVideoMemory) < integratedMax,
		})
	}
	return gpus, nil
}

func luidString(l luid) string {
	return fmt.Sprintf("luid_0x%08x_0x%08x", uint32(l.High), l.Low)
}

// Sample reads dedicated VRAM usage per adapter from the performance counters.
func (w Windows) Sample() ([]Sample, error) {
	gpus, err := w.List()
	if err != nil {
		return nil, err
	}
	usage, err := adapterDedicatedUsage()
	if err != nil {
		return nil, err
	}
	out := make([]Sample, 0, len(gpus))
	for _, g := range gpus {
		used := int(usage[g.LUID] >> 20)
		out = append(out, Sample{Index: g.Index, UsedMiB: used, FreeMiB: max(g.TotalMiB-used, 0)})
	}
	return out, nil
}

// adapterDedicatedUsage returns bytes in use per adapter LUID prefix, summed over physical parts.
func adapterDedicatedUsage() (map[string]int64, error) {
	items, err := counterArray(`\GPU Adapter Memory(*)\Dedicated Usage`)
	if err != nil {
		return nil, err
	}
	usage := map[string]int64{}
	for _, it := range items {
		name := strings.ToLower(it.name) // counters print LUID hex in upper case
		if i := strings.Index(name, "_phys_"); i > 0 {
			name = name[:i]
		}
		usage[name] += it.value
	}
	return usage, nil
}

// Processes reads dedicated VRAM per process and adapter from the
// "GPU Process Memory" counters (instances look like
// "pid_47664_luid_0x00000000_0x0001A4A6_phys_0").
func (Windows) Processes() ([]ProcessUsage, error) {
	items, err := counterArray(`\GPU Process Memory(*)\Dedicated Usage`)
	if err != nil {
		return nil, err
	}
	type key struct {
		pid  int
		luid string
	}
	sum := map[key]int64{}
	for _, it := range items {
		name := strings.ToLower(it.name)
		rest, ok := strings.CutPrefix(name, "pid_")
		if !ok {
			continue
		}
		pidStr, luidPart, ok := strings.Cut(rest, "_")
		if !ok {
			continue
		}
		var pid int
		if _, err := fmt.Sscan(pidStr, &pid); err != nil {
			continue
		}
		if i := strings.Index(luidPart, "_phys_"); i > 0 {
			luidPart = luidPart[:i]
		}
		sum[key{pid, luidPart}] += it.value
	}
	out := make([]ProcessUsage, 0, len(sum))
	for k, v := range sum {
		if v > 0 {
			out = append(out, ProcessUsage{PID: k.pid, LUID: k.luid, UsedMiB: int(v >> 20)})
		}
	}
	return out, nil
}

type counterItem struct {
	name  string
	value int64
}

// counterArray reads every instance of a wildcard PDH counter once.
func counterArray(counterPath string) ([]counterItem, error) {
	var query uintptr
	if r, _, _ := procPdhOpenQuery.Call(0, 0, uintptr(unsafe.Pointer(&query))); r != 0 {
		return nil, fmt.Errorf("PdhOpenQuery: 0x%08x", r)
	}
	defer procPdhCloseQuery.Call(query)

	path, _ := syscall.UTF16PtrFromString(counterPath)
	var counter uintptr
	if r, _, _ := procPdhAddEnglishCounter.Call(query, uintptr(unsafe.Pointer(path)), 0, uintptr(unsafe.Pointer(&counter))); r != 0 {
		return nil, fmt.Errorf("PdhAddEnglishCounter: 0x%08x", r)
	}
	if r, _, _ := procPdhCollectQueryData.Call(query); r != 0 {
		return nil, fmt.Errorf("PdhCollectQueryData: 0x%08x", r)
	}

	type item struct {
		Name    *uint16
		CStatus uint32
		_       uint32
		Value   int64
	}
	var size, count uint32
	r, _, _ := procPdhGetFormattedArray.Call(counter, pdhFmtLarge, uintptr(unsafe.Pointer(&size)), uintptr(unsafe.Pointer(&count)), 0)
	if r != pdhMoreData {
		return nil, fmt.Errorf("PdhGetFormattedCounterArray (size): 0x%08x", r)
	}
	if size == 0 {
		return nil, errors.New("no instances of " + counterPath)
	}
	buf := make([]byte, size)
	r, _, _ = procPdhGetFormattedArray.Call(counter, pdhFmtLarge, uintptr(unsafe.Pointer(&size)), uintptr(unsafe.Pointer(&count)), uintptr(unsafe.Pointer(&buf[0])))
	if r != 0 {
		return nil, fmt.Errorf("PdhGetFormattedCounterArray: 0x%08x", r)
	}

	items := unsafe.Slice((*item)(unsafe.Pointer(&buf[0])), count)
	out := make([]counterItem, 0, len(items))
	for _, it := range items {
		out = append(out, counterItem{utf16PtrToString(it.Name), it.Value})
	}
	return out, nil
}

func utf16PtrToString(p *uint16) string {
	if p == nil {
		return ""
	}
	var s []uint16
	for ptr := unsafe.Pointer(p); ; ptr = unsafe.Add(ptr, 2) {
		c := *(*uint16)(ptr)
		if c == 0 {
			break
		}
		s = append(s, c)
	}
	return syscall.UTF16ToString(s)
}
