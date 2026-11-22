// Package devices maps llama.cpp device names (Vulkan0, CUDA0, ROCm0...) to
// physical GPUs.
//
// Device numbering is per backend and per build, and it does not follow the
// Windows adapter order: a Vulkan build on a 7900 XTX + iGPU + 4070 machine
// reports Vulkan0 = 7900 XTX, Vulkan1 = iGPU, Vulkan2 = 4070. So each
// llama-server binary is asked with `--list-devices`, and its answers are
// matched to adapters by name, then by VRAM size (docs/MVP-SPEC.md §6.4).
package devices

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/packstring/packstring/internal/gpu"
)

// Device is one entry of `llama-server --list-devices`.
type Device struct {
	Name        string `json:"name"`        // e.g. "Vulkan2"
	Backend     string `json:"backend"`     // e.g. "Vulkan" (the name without its number)
	Description string `json:"description"` // e.g. "NVIDIA GeForce RTX 4070 Ti SUPER"
	TotalMiB    int    `json:"totalMiB"`
	FreeMiB     int    `json:"freeMiB"`
}

// Mapped is a device plus the GPU it runs on.
type Mapped struct {
	Device
	GPU int `json:"gpu"` // gpu.GPU.Index; -1 when no adapter matched
	// Sure is false when the match was a guess (e.g. two identical cards,
	// matched in order). The UI should ask the user to confirm.
	Sure bool `json:"sure"`
}

// "  Vulkan0: AMD Radeon RX 7900 XTX (24560 MiB, 23748 MiB free)"
var lineRE = regexp.MustCompile(`^\s+([A-Za-z][A-Za-z_-]*?)(\d+):\s+(.*?)\s+\((\d+) MiB, (\d+) MiB free\)\s*$`)

// Parse reads `--list-devices` output. Lines it doesn't recognise (backend
// load messages, warnings) are skipped.
func Parse(out string) []Device {
	var ds []Device
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		m := lineRE.FindStringSubmatch(sc.Text())
		if m == nil {
			continue
		}
		total, _ := strconv.Atoi(m[4])
		free, _ := strconv.Atoi(m[5])
		ds = append(ds, Device{
			Name: m[1] + m[2], Backend: m[1], Description: m[3], TotalMiB: total, FreeMiB: free,
		})
	}
	return ds
}

// List runs `binary --list-devices`. env (KEY=VALUE, already expanded) is
// added to this process's environment, e.g. a PATH with the CUDA DLLs.
func List(ctx context.Context, binary string, env []string) ([]Device, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "--list-devices")
	if len(env) > 0 {
		cmd.Env = append(os.Environ(), env...)
	}
	hideWindow(cmd)
	out, err := cmd.CombinedOutput()
	ds := Parse(string(out))
	if err != nil && len(ds) == 0 {
		var ee *exec.ExitError
		if errors.As(err, &ee) && uint32(ee.ExitCode()) == 0xC0000135 {
			return nil, fmt.Errorf("a DLL it needs is missing (e.g. the CUDA runtime)")
		}
		return nil, fmt.Errorf("--list-devices: %w", err)
	}
	return ds, nil
}

var nonAlnum = regexp.MustCompile(`[^a-z0-9]+`)

// norm makes adapter names comparable: "AMD Radeon(TM) Graphics" and
// "AMD Radeon Graphics" both become "amd radeon graphics".
func norm(s string) string {
	s = strings.ToLower(s)
	for _, junk := range []string{"(tm)", "(r)", "™", "®"} {
		s = strings.ReplaceAll(s, junk, " ")
	}
	return strings.TrimSpace(nonAlnum.ReplaceAllString(s, " "))
}

// score rates how well a device description names an adapter: 3 exact,
// 2 one contains the other, 0 no match.
func score(desc, name string) int {
	a, b := norm(desc), norm(name)
	switch {
	case a == "" || b == "":
		return 0
	case a == b:
		return 3
	case strings.Contains(a, b) || strings.Contains(b, a):
		return 2
	}
	return 0
}

// Match pairs each device with an adapter. Within one backend, each adapter
// is used at most once. When several adapters match a device equally well
// (identical cards), they are assigned in order and marked not Sure.
//
// VRAM size is only a tie-breaker: an iGPU's "VRAM" in llama.cpp is shared
// system memory (48 GiB on the dev machine), while DXGI reports 512 MiB.
func Match(gpus []gpu.GPU, ds []Device) []Mapped {
	out := make([]Mapped, len(ds))
	used := map[string]map[int]bool{} // backend -> adapter index -> taken
	for i, d := range ds {
		out[i] = Mapped{Device: d, GPU: -1}
		if used[d.Backend] == nil {
			used[d.Backend] = map[int]bool{}
		}
		type cand struct {
			idx, score, vramDiff int
		}
		var cs []cand
		for _, g := range gpus {
			if s := score(d.Description, g.Name); s > 0 {
				diff := g.TotalMiB - d.TotalMiB
				if diff < 0 {
					diff = -diff
				}
				cs = append(cs, cand{g.Index, s, diff})
			}
		}
		sort.SliceStable(cs, func(a, b int) bool {
			if cs[a].score != cs[b].score {
				return cs[a].score > cs[b].score
			}
			return cs[a].vramDiff < cs[b].vramDiff
		})
		free := cs[:0:0]
		for _, c := range cs {
			if !used[d.Backend][c.idx] {
				free = append(free, c)
			}
		}
		if len(free) == 0 {
			continue
		}
		best := free[0]
		out[i].GPU = best.idx
		used[d.Backend][best.idx] = true
		// Sure only if no other adapter (taken or not) matched as well:
		// identical cards stay "not sure" even after the first is assigned.
		out[i].Sure = true
		for _, c := range cs {
			if c.idx != best.idx && c.score == best.score {
				out[i].Sure = false
			}
		}
	}
	return out
}

// Cache remembers --list-devices per binary, re-running it only when the
// binary file changes. (Free VRAM in the cached entries goes stale; use the
// gpu package for live numbers.)
type Cache struct {
	mu      sync.Mutex
	entries map[string]cacheEntry
}

type cacheEntry struct {
	mod  time.Time
	size int64
	ds   []Device
	err  error
}

// List returns the devices binary reports, from cache when possible.
func (c *Cache) List(ctx context.Context, binary string, env []string) ([]Device, error) {
	st, err := os.Stat(binary)
	if err != nil {
		return nil, err
	}
	key := binary + "\x00" + strings.Join(env, "\x00")
	c.mu.Lock()
	if e, ok := c.entries[key]; ok && e.mod.Equal(st.ModTime()) && e.size == st.Size() {
		c.mu.Unlock()
		return e.ds, e.err
	}
	c.mu.Unlock()

	ds, err := List(ctx, binary, env)
	c.mu.Lock()
	if c.entries == nil {
		c.entries = map[string]cacheEntry{}
	}
	c.entries[key] = cacheEntry{st.ModTime(), st.Size(), ds, err}
	c.mu.Unlock()
	return ds, err
}
