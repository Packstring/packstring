package gpu

import (
	"context"
	"encoding/csv"
	"fmt"
	"math"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/packstring/packstring/internal/procs"
)

// NvidiaSMI reads GPU data by running nvidia-smi.
type NvidiaSMI struct {
	Path    string        // defaults to "nvidia-smi"
	Timeout time.Duration // defaults to 5s
}

func (n NvidiaSMI) Name() string { return "nvidia" }

func (n NvidiaSMI) run(query string) ([][]string, error) {
	path := n.Path
	if path == "" {
		path = "nvidia-smi"
	}
	timeout := n.Timeout
	if timeout == 0 {
		timeout = 5 * time.Second
	}
	// nvidia-smi can hang when the driver is in a bad state; without a
	// deadline that would stall GPU sampling (and the lanes view) for good.
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "--query-gpu="+query, "--format=csv,noheader,nounits")
	cmd.WaitDelay = time.Second // don't wait on pipes a killed process left open
	procs.HideWindow(cmd)       // sampled every couple of seconds: no console flash
	out, err := cmd.Output()
	if ctx.Err() == context.DeadlineExceeded {
		return nil, fmt.Errorf("nvidia-smi didn't answer within %s", timeout)
	}
	if err != nil {
		return nil, fmt.Errorf("nvidia-smi: %w", err)
	}
	return parseCSV(string(out))
}

func parseCSV(s string) ([][]string, error) {
	r := csv.NewReader(strings.NewReader(s))
	r.TrimLeadingSpace = true
	return r.ReadAll()
}

// List returns the installed NVIDIA GPUs.
func (n NvidiaSMI) List() ([]GPU, error) {
	rows, err := n.run("index,name,uuid,memory.total,pci.bus_id")
	if err != nil {
		return nil, err
	}
	return parseList(rows)
}

func parseList(rows [][]string) ([]GPU, error) {
	var gpus []GPU
	for _, r := range rows {
		if len(r) < 4 {
			return nil, fmt.Errorf("unexpected nvidia-smi row: %v", r)
		}
		gpus = append(gpus, GPU{
			Index: atoi(r[0]), Name: r[1], UUID: r[2], TotalMiB: atoi(r[3]), Vendor: "nvidia", PCIBus: pciBus(r[4:]),
		})
	}
	return gpus, nil
}

// Sample returns current memory and utilisation readings.
func (n NvidiaSMI) Sample() ([]Sample, error) {
	rows, err := n.run("index,name,memory.used,memory.free,utilization.gpu,temperature.gpu,power.draw,clocks.current.graphics,clocks.current.memory,pci.bus_id")
	if err != nil {
		return nil, err
	}
	return parseSample(rows)
}

func parseSample(rows [][]string) ([]Sample, error) {
	var out []Sample
	for _, r := range rows {
		// Keep accepting the six-column shape used by older fake nvidia-smi
		// fixtures; newer drivers provide name, clocks, and PCI bus as well.
		if len(r) < 6 {
			return nil, fmt.Errorf("unexpected nvidia-smi row: %v", r)
		}
		util, utilOK := atoiAvailable(r[3])
		temp, tempOK := atoiAvailable(r[4])
		p, powerOK := floatAvailable(r[5])
		s := Sample{Index: atoi(r[0]), UsedMiB: atoi(r[1]), FreeMiB: atoi(r[2]), UtilPct: util,
			UtilAvailable: utilOK, TempC: temp, TempAvailable: tempOK, PowerW: p, PowerAvailable: powerOK}
		if len(r) >= 10 {
			s.Name = r[1]
			// With the extended query, memory fields start at columns 2 and 3.
			used, usedOK := atoiAvailable(r[2])
			free, freeOK := atoiAvailable(r[3])
			s.UsedMiB, s.FreeMiB, s.MemoryAvailable = used, free, usedOK && freeOK
			s.UtilPct, s.UtilAvailable = atoiAvailable(r[4])
			s.TempC, s.TempAvailable = atoiAvailable(r[5])
			s.PowerW, s.PowerAvailable = floatAvailable(r[6])
			s.GPUClockMHz, _ = atoiAvailable(r[7])
			s.MemoryClockMHz, _ = atoiAvailable(r[8])
			s.ClocksAvailable = s.GPUClockMHz > 0 || s.MemoryClockMHz > 0
			s.PCIBus = pciBus(r[9:])
		}
		out = append(out, s)
	}
	return out, nil
}

// atoiAvailable accepts decimals: driver 59x prints temperature.gpu as
// "35.41" (seen on the 4070 Ti SUPER), which Atoi would reject.
func atoiAvailable(s string) (int, bool) {
	v, ok := floatAvailable(s)
	if !ok {
		return 0, false
	}
	return int(math.Round(v)), true
}

func floatAvailable(s string) (float64, bool) {
	s = strings.TrimSpace(s)
	if s == "" || strings.EqualFold(s, "[N/A]") || strings.EqualFold(s, "N/A") {
		return 0, false
	}
	v, err := strconv.ParseFloat(s, 64)
	return v, err == nil
}

func pciBus(rows []string) int {
	if len(rows) == 0 {
		return 0
	}
	s := strings.TrimSpace(rows[0])
	// nvidia-smi prints DOMAIN:BUS:DEVICE.FUNCTION, e.g. 00000000:01:00.0.
	colon := strings.IndexByte(s, ':')
	if colon < 0 {
		return 0
	}
	busEnd := strings.IndexByte(s[colon+1:], ':')
	if busEnd < 0 {
		return 0
	}
	busEnd += colon + 1
	v, err := strconv.ParseUint(s[colon+1:busEnd], 16, 8)
	if err != nil {
		return 0
	}
	return int(v)
}

func atoi(s string) int {
	v, _ := strconv.Atoi(strings.TrimSpace(s))
	return v
}
