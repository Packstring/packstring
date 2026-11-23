package gpu

import (
	"context"
	"encoding/csv"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"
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
	rows, err := n.run("index,name,uuid,memory.total")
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
			Index: atoi(r[0]), Name: r[1], UUID: r[2], TotalMiB: atoi(r[3]), Vendor: "nvidia",
		})
	}
	return gpus, nil
}

// Sample returns current memory and utilisation readings.
func (n NvidiaSMI) Sample() ([]Sample, error) {
	rows, err := n.run("index,memory.used,memory.free,utilization.gpu,temperature.gpu,power.draw")
	if err != nil {
		return nil, err
	}
	return parseSample(rows)
}

func parseSample(rows [][]string) ([]Sample, error) {
	var out []Sample
	for _, r := range rows {
		if len(r) < 6 {
			return nil, fmt.Errorf("unexpected nvidia-smi row: %v", r)
		}
		p, _ := strconv.ParseFloat(strings.TrimSpace(r[5]), 64) // "[N/A]" -> 0
		out = append(out, Sample{
			Index: atoi(r[0]), UsedMiB: atoi(r[1]), FreeMiB: atoi(r[2]),
			UtilPct: atoi(r[3]), TempC: atoi(r[4]), PowerW: p,
		})
	}
	return out, nil
}

func atoi(s string) int {
	v, _ := strconv.Atoi(strings.TrimSpace(s))
	return v
}
