//go:build windows

package gpu

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"syscall"
	"time"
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

// Windows is value-shaped in callers, so keep its shared adapter snapshot here.
var adapterListCache struct {
	sync.RWMutex
	gpus  []GPU
	valid bool
	at    time.Time // when gpus was enumerated
}

// staleAfter limits re-enumeration when an adapter has no counter (a driver
// restart can change its LUID), so a GPU that never reports one can't make
// every sample enumerate again.
const staleAfter = 30 * time.Second

type pdhCounter struct {
	path    string
	query   uintptr
	counter uintptr
}

// Keep one query per path; each Windows value uses the same provider state.
var pdhCounters = struct {
	sync.Mutex
	byPath map[string]*pdhCounter
}{byPath: map[string]*pdhCounter{}}

const (
	vtblRelease       = 2
	vtblEnumAdapters1 = 12 // IUnknown(3) + IDXGIObject(4) + IDXGIFactory(5)
	vtblGetDesc1      = 10 // IUnknown(3) + IDXGIObject(4) + IDXGIAdapter(3)

	dxgiAdapterFlagSoftware = 2

	pdhFmtLarge   = 0x00000400
	pdhMoreData   = 0x800007D2
	pdhNoInstance = 0x800007D1 // PDH_CSTATUS_NO_INSTANCE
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
			SharedMiB:  int(d.SharedSystemMemory >> 20),
			Integrated: LikelyIntegrated(VendorFromPCI(d.VendorID), int(d.DedicatedVideoMemory>>20), int(d.SharedSystemMemory>>20)),
		})
	}
	// ADL has the PCI bus number that DXGI's public adapter description omits.
	// It is only an additional join key; a missing ADL DLL must not hide DXGI.
	if amd, err := adlAdapters(); err == nil {
		for i := range gpus {
			for _, a := range amd {
				if gpus[i].Vendor == "amd" && sameGPUName(gpus[i].Name, a.name) {
					gpus[i].PCIBus = a.bus
					break
				}
			}
		}
	}
	adapterListCache.Lock()
	adapterListCache.gpus = append([]GPU(nil), gpus...)
	adapterListCache.valid = true
	adapterListCache.at = time.Now()
	adapterListCache.Unlock()
	return gpus, nil
}

func luidString(l luid) string {
	return fmt.Sprintf("luid_0x%08x_0x%08x", uint32(l.High), l.Low)
}

// Sample reads dedicated VRAM usage per adapter from the performance counters.
func (w Windows) Sample() ([]Sample, error) {
	adapterListCache.RLock()
	valid, at := adapterListCache.valid, adapterListCache.at
	gpus := append([]GPU(nil), adapterListCache.gpus...)
	adapterListCache.RUnlock()
	if !valid {
		var err error
		if gpus, err = w.List(); err != nil {
			return nil, err
		}
		at = time.Now()
	}
	// The counters need the Perflib name strings, which some accounts can't
	// read (the service's virtual account unless it's in Performance Monitor
	// Users). Carry on with the vendor APIs rather than returning nothing.
	usage, usageErr := adapterDedicatedUsage()
	if usageErr == nil && missingCounter(gpus, usage) && time.Since(at) > staleAfter {
		if fresh, err := w.List(); err == nil {
			gpus = fresh
		}
	}
	engineUtil, _ := adapterEngineUtilization()
	out := make([]Sample, 0, len(gpus))
	for _, g := range gpus {
		util, utilOK := engineUtil[g.LUID]
		s := Sample{Index: g.Index, Name: g.Name, LUID: g.LUID, PCIBus: g.PCIBus, UtilPct: util, UtilAvailable: utilOK}
		if usageErr == nil {
			used := int(usage[g.LUID] >> 20)
			s.UsedMiB, s.FreeMiB, s.MemoryAvailable = used, max(g.TotalMiB-used, 0), true
		}
		out = append(out, s)
	}
	// Vendor APIs provide the values that Windows counters do not, asked only
	// when such a GPU is present (no nvidia-smi process every 2 s on an
	// all-AMD PC). Errors here mean that a driver or utility is unavailable,
	// not that the whole sample is.
	hasAMD, hasNvidia := false, false
	for _, g := range gpus {
		hasAMD = hasAMD || g.Vendor == "amd"
		hasNvidia = hasNvidia || g.Vendor == "nvidia"
	}
	if hasAMD {
		rows, _ := adlSamples()
		mergeVendorSamples(out, rows)
	}
	if hasNvidia {
		rows, _ := (NvidiaSMI{}).Sample()
		mergeVendorSamples(out, rows)
	}
	if usageErr != nil {
		return out, &PartialSampleError{Err: fmt.Errorf("GPU memory counters: %w", usageErr)}
	}
	return out, nil
}

func adapterEngineUtilization() (map[string]int, error) {
	items, err := counterArray(`\GPU Engine(*)\Utilization Percentage`)
	if err != nil {
		return nil, err
	}
	// Engines can overlap. The busiest engine is a stable, bounded indication
	// of adapter load and avoids reporting impossible values above 100 percent.
	out := map[string]int{}
	for _, item := range items {
		luid, ok := parseCounterLUID(item.name)
		if !ok {
			continue
		}
		value := clampPct(int(item.value))
		if value > out[luid] {
			out[luid] = value
		}
	}
	return out, nil
}

func sameGPUName(a, b string) bool {
	return normalizeGPUName(a) == normalizeGPUName(b)
}

// normalizeGPUName makes names from DXGI, ADL and nvidia-smi comparable:
// trademark marks go, and so do the vendor words one API includes and
// another may not ("AMD Radeon RX 7900 XTX" / "Radeon RX 7900 XTX"). Whole
// words only, so no model name is cut into.
func normalizeGPUName(name string) string {
	name = strings.ToLower(name)
	for _, token := range []string{"(tm)", "(r)", "®", "™", ","} {
		name = strings.ReplaceAll(name, token, " ")
	}
	words := strings.Fields(name)
	out := words[:0]
	for _, w := range words {
		switch w {
		case "amd", "nvidia", "intel", "graphics":
			continue
		}
		out = append(out, w)
	}
	return strings.Join(out, " ")
}

// mergeVendorSamples copies vendor readings onto the matching GPUs. Each
// vendor row is used once: two identical NVIDIA cards (no PCI bus on the
// DXGI side, so matched by name) must each get their own row, in order.
func mergeVendorSamples(dst []Sample, vendor []Sample) {
	used := make([]bool, len(vendor))
	for i := range dst {
		for j, src := range vendor {
			if used[j] || !vendorMatches(dst[i], src) {
				continue
			}
			used[j] = true
			if src.UtilAvailable {
				dst[i].UtilPct, dst[i].UtilAvailable = src.UtilPct, true
			}
			if src.TempAvailable {
				dst[i].TempC, dst[i].HotspotC, dst[i].TempAvailable = src.TempC, src.HotspotC, true
			}
			if src.PowerAvailable {
				dst[i].PowerW, dst[i].PowerAvailable = src.PowerW, true
			}
			if src.ClocksAvailable {
				dst[i].GPUClockMHz, dst[i].MemoryClockMHz, dst[i].ClocksAvailable = src.GPUClockMHz, src.MemoryClockMHz, true
			}
			break
		}
	}
}

func vendorMatches(g Sample, v Sample) bool {
	if g.PCIBus > 0 && v.PCIBus > 0 {
		if g.PCIBus != v.PCIBus {
			return false
		}
		return v.Name == "" || g.Name == "" || sameGPUName(g.Name, v.Name)
	}
	return g.Name != "" && v.Name != "" && sameGPUName(g.Name, v.Name)
}

func missingCounter(gpus []GPU, usage map[string]int64) bool {
	for _, g := range gpus {
		if _, ok := usage[g.LUID]; !ok {
			return true
		}
	}
	return false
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
	if errors.Is(err, errNoInstances) {
		return []ProcessUsage{}, nil // no process is using a GPU
	}
	if err != nil {
		return nil, err
	}
	type key struct {
		pid  int
		luid string
	}
	sum := map[key]int64{}
	for _, it := range items {
		pid, luidPart, ok := parseProcessCounterName(it.name)
		if !ok {
			continue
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

// errNoInstances means a wildcard counter matched nothing right now.
var errNoInstances = errors.New("no instances")

type counterItem struct {
	name  string
	value int64
}

// counterArray reads every instance of a wildcard PDH counter once.
func counterArray(counterPath string) ([]counterItem, error) {
	pdhCounters.Lock()
	defer pdhCounters.Unlock()

	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		counter := pdhCounters.byPath[counterPath]
		if counter == nil {
			var err error
			counter, err = newPDHCounter(counterPath)
			if err != nil {
				lastErr = err
				continue
			}
			pdhCounters.byPath[counterPath] = counter
		}
		items, err := counter.read()
		if err == nil {
			return items, nil
		}
		if errors.Is(err, errNoInstances) {
			// Nothing to report (no GPU processes, say): the query is fine,
			// so keep it open rather than rebuilding it on every poll.
			return nil, fmt.Errorf("%w of %s", err, counterPath)
		}
		lastErr = err
		counter.close()
		delete(pdhCounters.byPath, counterPath)
	}
	return nil, lastErr
}

func newPDHCounter(counterPath string) (*pdhCounter, error) {
	var query uintptr
	if r, _, _ := procPdhOpenQuery.Call(0, 0, uintptr(unsafe.Pointer(&query))); r != 0 {
		return nil, fmt.Errorf("PdhOpenQuery: 0x%08x", r)
	}
	c := &pdhCounter{path: counterPath, query: query}
	path, _ := syscall.UTF16PtrFromString(counterPath)
	if r, _, _ := procPdhAddEnglishCounter.Call(query, uintptr(unsafe.Pointer(path)), 0, uintptr(unsafe.Pointer(&c.counter))); r != 0 {
		c.close()
		return nil, fmt.Errorf("PdhAddEnglishCounter: 0x%08x", r)
	}
	return c, nil
}

func (c *pdhCounter) close() {
	if c.query != 0 {
		procPdhCloseQuery.Call(c.query)
		c.query = 0
		c.counter = 0
	}
}

// Each collect refreshes wildcard instances; a new process needs no new query.
func (c *pdhCounter) read() ([]counterItem, error) {
	if r, _, _ := procPdhCollectQueryData.Call(c.query); r != 0 {
		return nil, fmt.Errorf("PdhCollectQueryData: 0x%08x", r)
	}

	type item struct {
		Name    *uint16
		CStatus uint32
		_       uint32
		Value   int64
	}
	var size, count uint32
	r, _, _ := procPdhGetFormattedArray.Call(c.counter, pdhFmtLarge, uintptr(unsafe.Pointer(&size)), uintptr(unsafe.Pointer(&count)), 0)
	if r == pdhNoInstance {
		return nil, errNoInstances
	}
	if r != pdhMoreData {
		return nil, fmt.Errorf("PdhGetFormattedCounterArray (size): 0x%08x", r)
	}
	if size == 0 {
		return nil, errNoInstances
	}
	buf := make([]byte, size)
	r, _, _ = procPdhGetFormattedArray.Call(c.counter, pdhFmtLarge, uintptr(unsafe.Pointer(&size)), uintptr(unsafe.Pointer(&count)), uintptr(unsafe.Pointer(&buf[0])))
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

// Close releases the long-lived PDH handles when the GPU service shuts down.
func (Windows) Close() error {
	pdhCounters.Lock()
	defer pdhCounters.Unlock()
	for path, counter := range pdhCounters.byPath {
		counter.close()
		delete(pdhCounters.byPath, path)
	}
	closeADL()
	return nil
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
