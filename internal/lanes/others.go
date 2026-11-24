package lanes

import (
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/packstring/packstring/internal/gpu"
	"github.com/packstring/packstring/internal/procs"
)

// Other is VRAM on a GPU that llama-swap didn't put there: another app's
// model (LM Studio, Ollama...), or the desktop and ordinary apps.
type Other struct {
	App     string `json:"app"`    // e.g. "LM Studio", "Ollama", "Other apps" (the desktop and everything unnamed)
	Model   string `json:"model"`  // model file name, when the command line shows it
	Detail  string `json:"detail"` // e.g. the process names in a group
	PIDs    []int  `json:"pids"`
	UsedMiB int    `json:"usedMiB"`
}

// PoolName is the capacity-router pool for a GPU, from its name without the
// vendor ("AMD Radeon RX 7900 XTX" -> "radeon-rx-7900-xtx"). Identical cards
// get their index appended so each has its own pool.
func PoolName(all []gpu.GPU, g gpu.GPU) string {
	slug := func(s string) string {
		s = strings.ToLower(s)
		for _, v := range []string{"(tm)", "(r)", "nvidia", "amd", "intel"} {
			s = strings.ReplaceAll(s, v, " ")
		}
		var b strings.Builder
		dash := false
		for _, r := range s {
			if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
				b.WriteRune(r)
				dash = false
			} else if !dash && b.Len() > 0 {
				b.WriteByte('-')
				dash = true
			}
		}
		out := strings.TrimRight(b.String(), "-")
		if out == "" {
			out = "gpu"
		}
		return out
	}
	name := slug(g.Name)
	for _, o := range all {
		if o.Index != g.Index && slug(o.Name) == name {
			return name + "-" + strconv.Itoa(g.Index)
		}
	}
	return name
}

// Servers whose VRAM is a loaded model; anything else is grouped as
// "desktop and other apps".
var serverPrefixes = []string{"llama-", "ollama", "koboldcpp", "lms", "vllm", "python", "whisper", "comfy", "lemonade"}

// Apps recognised by an ancestor's exe name, for a friendlier label than
// "llama-server.exe".
var appNames = map[string]string{
	"lm studio.exe":  "LM Studio",
	"ollama.exe":     "Ollama",
	"ollama app.exe": "Ollama",
	"jan.exe":        "Jan",
	"msty.exe":       "Msty",
	"lemonade.exe":   "Lemonade",
}

func isServer(exe string) bool {
	e := strings.ToLower(exe)
	for _, p := range serverPrefixes {
		if strings.HasPrefix(e, p) {
			return true
		}
	}
	return false
}

// appFor labels a server process by the app that started it.
func appFor(all map[int]procs.Proc, pid int) string {
	p := all[pid]
	cur := pid
	for range 16 {
		q, ok := all[cur]
		if !ok {
			break
		}
		low := strings.ToLower(q.Exe)
		if name, ok := appNames[low]; ok {
			return name
		}
		if strings.HasPrefix(low, "llama-swap") && cur != pid {
			return "another llama-swap"
		}
		if q.Parent == 0 || q.Parent == cur {
			break
		}
		cur = q.Parent
	}
	return strings.TrimSuffix(p.Exe, filepath.Ext(p.Exe))
}

// modelArg finds -m / --model in a command line.
func modelArg(cmdline string) string {
	args := Split(cmdline)
	for i, a := range args {
		flag, val, eq := strings.Cut(a, "=")
		if flag == "-m" || flag == "--model" {
			if eq {
				return val
			}
			if i+1 < len(args) {
				return args[i+1]
			}
		}
	}
	return ""
}

// Others works out who else is using one GPU. usage is that GPU's
// per-process VRAM; ownRoot is llama-swap's PID (its children are lane
// models, so they're left out). cmdline may be nil.
func Others(usage []gpu.ProcessUsage, all map[int]procs.Proc, ownRoot int, cmdline func(int) string) []Other {
	var out []Other
	desktop := Other{App: "Other apps"}
	type named struct {
		exe string
		mib int
	}
	var small []named
	for _, u := range usage {
		if u.UsedMiB <= 0 || procs.IsDescendant(all, u.PID, ownRoot) {
			continue
		}
		p := all[u.PID]
		if isServer(p.Exe) && u.UsedMiB >= 256 {
			o := Other{App: appFor(all, u.PID), PIDs: []int{u.PID}, UsedMiB: u.UsedMiB, Detail: p.Exe}
			if cmdline != nil {
				if m := modelArg(cmdline(u.PID)); m != "" {
					o.Model = filepath.Base(strings.ReplaceAll(m, `\`, "/"))
				}
			}
			out = append(out, o)
			continue
		}
		desktop.PIDs = append(desktop.PIDs, u.PID)
		desktop.UsedMiB += u.UsedMiB
		exe := p.Exe
		if exe == "" {
			exe = "exited process"
		}
		small = append(small, named{exe, u.UsedMiB})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UsedMiB > out[j].UsedMiB })
	if desktop.UsedMiB >= 64 { // smaller rounds to "0.0 GiB": not worth a line
		// Name the biggest few, merging duplicates (dwm.exe appears per session).
		byExe := map[string]int{}
		for _, s := range small {
			byExe[strings.TrimSuffix(s.exe, filepath.Ext(s.exe))] += s.mib
		}
		names := make([]string, 0, len(byExe))
		for n := range byExe {
			names = append(names, n)
		}
		sort.Slice(names, func(i, j int) bool { return byExe[names[i]] > byExe[names[j]] })
		if len(names) > 4 {
			names = append(names[:4], "…")
		}
		desktop.Detail = strings.Join(names, ", ")
		out = append(out, desktop)
	}
	return out
}
