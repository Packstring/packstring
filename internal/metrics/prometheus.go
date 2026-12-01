// Package metrics parses the text exposition format used by Prometheus.
// It intentionally has no dependency on a Prometheus client library.
package metrics

import (
	"bufio"
	"fmt"
	"strconv"
	"strings"
)

type Sample struct {
	Name      string
	Labels    map[string]string
	Value     float64
	Timestamp int64
}

// v278 GPU gauges used here are:
// llamaswap_gpu_{temperature_celsius,vram_temperature_celsius,util_percent,
// memory_used_bytes,memory_total_bytes,fan_speed_percent,power_draw_watts,
// memory_util_percent}. The gpu label is a PCI address or UUID; id and name
// are retained for display when the host exposes them.
const (
	GPUTemperature     = "llamaswap_gpu_temperature_celsius"
	GPUVRAMTemperature = "llamaswap_gpu_vram_temperature_celsius"
	GPUUtil            = "llamaswap_gpu_util_percent"
	GPUMemoryUsed      = "llamaswap_gpu_memory_used_bytes"
	GPUMemoryTotal     = "llamaswap_gpu_memory_total_bytes"
	GPUFan             = "llamaswap_gpu_fan_speed_percent"
	GPUPower           = "llamaswap_gpu_power_draw_watts"
	GPUMemoryUtil      = "llamaswap_gpu_memory_util_percent"
)

// Parse accepts comments, HELP/TYPE metadata, escaped label values, and an
// optional timestamp. Unknown metric names are retained for forward use.
func Parse(text string) ([]Sample, error) {
	sc := bufio.NewScanner(strings.NewReader(text))
	sc.Buffer(make([]byte, 4096), 4<<20)
	var out []Sample
	for line := 1; sc.Scan(); line++ {
		raw := strings.TrimSpace(sc.Text())
		if raw == "" || strings.HasPrefix(raw, "#") {
			continue
		}
		s, err := parseLine(raw)
		if err != nil {
			return nil, fmt.Errorf("prometheus line %d: %w", line, err)
		}
		out = append(out, s)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func parseLine(line string) (Sample, error) {
	nameEnd := strings.IndexAny(line, " \t{")
	if nameEnd <= 0 {
		return Sample{}, fmt.Errorf("missing metric name")
	}
	s := Sample{Name: line[:nameEnd], Labels: map[string]string{}}
	if strings.ContainsAny(s.Name, "\r\n") {
		return Sample{}, fmt.Errorf("invalid metric name")
	}
	rest := strings.TrimSpace(line[nameEnd:])
	if strings.HasPrefix(rest, "{") {
		end, labels, err := parseLabelSet(rest)
		if err != nil {
			return Sample{}, err
		}
		s.Labels = labels
		rest = strings.TrimSpace(rest[end:])
	}
	fields := strings.Fields(rest)
	if len(fields) == 0 || len(fields) > 2 {
		return Sample{}, fmt.Errorf("missing or extra sample fields")
	}
	value, err := strconv.ParseFloat(fields[0], 64)
	if err != nil {
		return Sample{}, fmt.Errorf("value %q: %w", fields[0], err)
	}
	s.Value = value
	if len(fields) == 2 {
		s.Timestamp, err = strconv.ParseInt(fields[1], 10, 64)
		if err != nil {
			return Sample{}, fmt.Errorf("timestamp %q: %w", fields[1], err)
		}
	}
	return s, nil
}

func parseLabelSet(text string) (int, map[string]string, error) {
	if text[0] != '{' {
		return 0, nil, fmt.Errorf("label set does not start with {")
	}
	labels := map[string]string{}
	i := 1
	for {
		for i < len(text) && (text[i] == ' ' || text[i] == '\t' || text[i] == ',') {
			i++
		}
		if i >= len(text) {
			return 0, nil, fmt.Errorf("unterminated label set")
		}
		if text[i] == '}' {
			return i + 1, labels, nil
		}
		start := i
		for i < len(text) && text[i] != '=' && text[i] != '}' && text[i] != ',' && text[i] != ' ' && text[i] != '\t' {
			i++
		}
		if start == i || i >= len(text) || text[i] != '=' {
			return 0, nil, fmt.Errorf("invalid label name")
		}
		key := text[start:i]
		i++
		if i >= len(text) || text[i] != '"' {
			return 0, nil, fmt.Errorf("label %q is not quoted", key)
		}
		i++
		var value strings.Builder
		closed := false
		for i < len(text) {
			if text[i] == '"' {
				i++
				closed = true
				break
			}
			if text[i] != '\\' {
				value.WriteByte(text[i])
				i++
				continue
			}
			i++
			if i >= len(text) {
				break
			}
			switch text[i] {
			case 'n':
				value.WriteByte('\n')
			case '\\', '"':
				value.WriteByte(text[i])
			default:
				value.WriteByte(text[i])
			}
			i++
		}
		if !closed {
			return 0, nil, fmt.Errorf("unterminated label %q", key)
		}
		labels[key] = value.String()
	}
}

type GPU struct {
	ID               string  `json:"id"`
	Name             string  `json:"name"`
	TemperatureC     float64 `json:"temperatureC"`
	VRAMTemperatureC float64 `json:"vramTemperatureC"`
	UtilPercent      float64 `json:"utilPercent"`
	MemoryUsed       float64 `json:"memoryUsedBytes"`
	MemoryTotal      float64 `json:"memoryTotalBytes"`
	FanPercent       float64 `json:"fanPercent"`
	PowerWatts       float64 `json:"powerWatts"`
	MemoryUtil       float64 `json:"memoryUtilPercent"`
	TemperatureOK    bool    `json:"temperatureAvailable"`
	VRAMTempOK       bool    `json:"vramTemperatureAvailable"`
	UtilOK           bool    `json:"utilAvailable"`
	MemoryUsedOK     bool    `json:"memoryUsedAvailable"`
	MemoryTotalOK    bool    `json:"memoryTotalAvailable"`
	FanOK            bool    `json:"fanAvailable"`
	PowerOK          bool    `json:"powerAvailable"`
	MemoryUtilOK     bool    `json:"memoryUtilAvailable"`
}

// ByGPU keeps llama-swap's gauges separate from Packstring's adapter samples.
// v278 labels use PCI/UUID identities that are not guaranteed to be present in
// every Windows adapter provider, so callers should not merge by name/index.
func ByGPU(samples []Sample) []GPU {
	byID := map[string]*GPU{}
	var order []string
	for _, sample := range samples {
		if !isGPUName(sample.Name) {
			continue
		}
		id := sample.Labels["gpu"]
		if id == "" {
			id = sample.Labels["uuid"]
		}
		if id == "" {
			id = sample.Labels["pci"]
		}
		if id == "" {
			id = sample.Labels["id"]
		}
		if id == "" {
			continue
		}
		g := byID[id]
		if g == nil {
			g = &GPU{ID: id, Name: sample.Labels["name"]}
			byID[id] = g
			order = append(order, id)
		}
		switch sample.Name {
		case GPUTemperature:
			g.TemperatureC, g.TemperatureOK = sample.Value, true
		case GPUVRAMTemperature:
			g.VRAMTemperatureC, g.VRAMTempOK = sample.Value, true
		case GPUUtil:
			g.UtilPercent, g.UtilOK = sample.Value, true
		case GPUMemoryUsed:
			g.MemoryUsed, g.MemoryUsedOK = sample.Value, true
		case GPUMemoryTotal:
			g.MemoryTotal, g.MemoryTotalOK = sample.Value, true
		case GPUFan:
			g.FanPercent, g.FanOK = sample.Value, true
		case GPUPower:
			g.PowerWatts, g.PowerOK = sample.Value, true
		case GPUMemoryUtil:
			g.MemoryUtil, g.MemoryUtilOK = sample.Value, true
		}
	}
	out := make([]GPU, 0, len(order))
	for _, id := range order {
		out = append(out, *byID[id])
	}
	return out
}

func isGPUName(name string) bool {
	return strings.HasPrefix(name, "llamaswap_gpu_")
}
