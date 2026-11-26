// Package devices maps llama.cpp device names (Vulkan0, CUDA0, ROCm0, SYCL0...) to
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

// Mismatch is a saved placement whose device name now resolves to another
// physical adapter.
type Mismatch struct {
	Device   string
	Current  gpu.GPU
	Expected gpu.Identity
}

// Compare checks saved device identities against the current --list-devices
// mapping. It is pure so reorder regressions can be tested with captured lists.
func Compare(gpus []gpu.GPU, mapped []Mapped, remembered map[string]gpu.Identity) []Mismatch {
	byIndex := make(map[int]gpu.GPU, len(gpus))
	for _, g := range gpus {
		byIndex[g.Index] = g
	}
	var out []Mismatch
	for _, d := range mapped {
		expected, ok := remembered[d.Name]
		if !ok || d.GPU < 0 {
			continue
		}
		current, ok := byIndex[d.GPU]
		if !ok || gpu.SameIdentity(gpu.IdentityOf(current), expected) {
			continue
		}
		out = append(out, Mismatch{Device: d.Name, Current: current, Expected: expected})
	}
	return out
}

// DeviceForIdentity returns the current llama.cpp name for a saved adapter.
func DeviceForIdentity(gpus []gpu.GPU, mapped []Mapped, expected gpu.Identity) (string, bool) {
	byIndex := make(map[int]gpu.GPU, len(gpus))
	for _, g := range gpus {
		byIndex[g.Index] = g
	}
	for _, d := range mapped {
		if g, ok := byIndex[d.GPU]; ok && gpu.SameIdentity(gpu.IdentityOf(g), expected) {
			return d.Name, true
		}
	}
	return "", false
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
	out, err := ListOutput(ctx, binary, env)
	return Parse(out), err
}

// ListOutput runs `binary --list-devices` and returns its raw output. Keeping
// this separate lets the service probe run in session 0 while the GUI parses
// the same llama.cpp output format.
func ListOutput(ctx context.Context, binary string, env []string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "--list-devices")
	if len(env) > 0 {
		cmd.Env = append(os.Environ(), env...)
	}
	hideWindow(cmd)
	out, err := cmd.CombinedOutput()
	if err != nil && len(Parse(string(out))) == 0 {
		var ee *exec.ExitError
		if errors.As(err, &ee) && uint32(ee.ExitCode()) == 0xC0000135 {
			return string(out), fmt.Errorf("a DLL it needs is missing (e.g. the CUDA runtime)")
		}
		return string(out), fmt.Errorf("--list-devices: %w", err)
	}
	return string(out), nil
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

// ListFunc is a device probe, normally either the GUI process or the service.
type ListFunc func(context.Context, string, []string) ([]Device, error)

type cacheEntry struct {
	mod  time.Time
	size int64
	ds   []Device
	err  error
	at   time.Time // when the binary was asked
}

// List returns the devices binary reports, from cache when possible (until
// the binary changes).
func (c *Cache) List(ctx context.Context, binary string, env []string) ([]Device, error) {
	return c.ListWith(ctx, binary, env, "gui", -1, List)
}

// ListFresh is List, but asks the binary again once the cached answer is
// older than maxAge: Windows can reorder adapters while the app runs (#99).
// --list-devices takes 0.3-0.9 s per build (ROCm the slowest), so the lanes
// view, refreshed every 2 s, uses a maxAge of a minute rather than asking
// every time.
func (c *Cache) ListFresh(ctx context.Context, binary string, env []string, maxAge time.Duration) ([]Device, error) {
	return c.ListWith(ctx, binary, env, "gui", maxAge, List)
}

// Refresh always asks the binary again, for user actions (Fix, a new
// placement) that must see the current order.
func (c *Cache) Refresh(ctx context.Context, binary string, env []string) ([]Device, error) {
	return c.ListWith(ctx, binary, env, "gui", 0, List)
}

// ListWith uses source as part of the cache key. A service listing and a GUI
// listing of the same binary must not be mixed: Vulkan numbering is per
// session.
func (c *Cache) ListWith(ctx context.Context, binary string, env []string, source string, maxAge time.Duration, probe ListFunc) ([]Device, error) {
	st, err := os.Stat(binary)
	if err != nil {
		return nil, err
	}
	key := source + "\x00" + binary + "\x00" + strings.Join(env, "\x00")
	c.mu.Lock()
	if e, ok := c.entries[key]; ok && e.mod.Equal(st.ModTime()) && e.size == st.Size() &&
		(maxAge < 0 || (maxAge > 0 && time.Since(e.at) < maxAge)) {
		c.mu.Unlock()
		return e.ds, e.err
	}
	c.mu.Unlock()

	ds, err := probe(ctx, binary, env)
	c.mu.Lock()
	if c.entries == nil {
		c.entries = map[string]cacheEntry{}
	}
	c.entries[key] = cacheEntry{st.ModTime(), st.Size(), ds, err, time.Now()}
	c.mu.Unlock()
	return ds, err
}
