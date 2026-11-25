// Package lanes groups llama-swap's models by the GPU they run on: the
// "GPU lanes" home view (docs/MVP-SPEC.md §7). A model pinned to one GPU
// with --device sits in that GPU's lane; a model on several GPUs is a split
// model; anything else is unpinned.
package lanes

import (
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// Cmd is what Packstring reads from a model's cmd. Only llama-server flags
// are understood; for other servers just Binary and Args are set.
type Cmd struct {
	Binary      string   `json:"binary"`
	Args        []string `json:"args"`
	Model       string   `json:"model"`       // -m / --model
	Devices     []string `json:"devices"`     // --device / -dev, comma-separated
	SplitMode   string   `json:"splitMode"`   // -sm / --split-mode
	TensorSplit string   `json:"tensorSplit"` // -ts / --tensor-split, as written
	Ctx         int      `json:"ctx"`         // -c / --ctx-size; 0 = llama.cpp's default
	KV          string   `json:"kv"`          // -ctk / --cache-type-k
	KVV         string   `json:"kvV"`         // -ctv / --cache-type-v
	FlashAttn   string   `json:"flashAttn"`   // -fa / --flash-attn
	CPUMoE      int      `json:"cpuMoe"`      // -ncmoe / --n-cpu-moe
	MMProj      string   `json:"mmproj"`      // --mmproj / -mm
	LlamaServer bool     `json:"llamaServer"` // binary looks like llama-server
}

var macroRE = regexp.MustCompile(`\$\{([A-Za-z0-9_-]+)\}`)

// Expand substitutes ${name} macros: model macros first, then global ones,
// repeatedly so macros can use macros. ${MODEL_ID} becomes id; ${PORT} and
// unknown names are left as they are (llama-swap fills PORT at start).
func Expand(s, id string, model, global map[string]string) string {
	for range 8 {
		changed := false
		s = macroRE.ReplaceAllStringFunc(s, func(m string) string {
			name := m[2 : len(m)-1]
			if v, ok := model[name]; ok {
				changed = true
				return v
			}
			if v, ok := global[name]; ok {
				changed = true
				return v
			}
			if name == "MODEL_ID" {
				changed = true
				return id
			}
			return m
		})
		if !changed {
			break
		}
	}
	return s
}

// Split breaks a cmd into arguments the way llama-swap does on Windows:
// whitespace separates, single or double quotes group, backslashes are
// literal (C:\path), and lines starting with # are comments.
func Split(cmd string) []string {
	var lines []string
	for _, l := range strings.Split(strings.ReplaceAll(cmd, "\r\n", "\n"), "\n") {
		if t := strings.TrimSpace(l); t != "" && !strings.HasPrefix(t, "#") {
			lines = append(lines, l)
		}
	}
	s := strings.Join(lines, " ")

	var args []string
	var cur strings.Builder
	inArg := false
	var quote rune
	for _, r := range s {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '"' || r == '\'':
			quote, inArg = r, true
		case r == ' ' || r == '\t' || r == '\n':
			if inArg {
				args = append(args, cur.String())
				cur.Reset()
				inArg = false
			}
		default:
			cur.WriteRune(r)
			inArg = true
		}
	}
	if inArg {
		args = append(args, cur.String())
	}
	return args
}

// Parse reads a (macro-expanded) cmd.
func Parse(cmd string) Cmd {
	args := Split(cmd)
	if len(args) == 0 {
		return Cmd{}
	}
	c := Cmd{Binary: args[0], Args: args[1:]}
	base := strings.ToLower(filepath.Base(strings.ReplaceAll(c.Binary, `\`, "/")))
	c.LlamaServer = strings.HasPrefix(base, "llama-server")
	if !c.LlamaServer {
		return c
	}
	for i := 0; i < len(c.Args); i++ {
		a := c.Args[i]
		flag, val, hasEq := strings.Cut(a, "=")
		next := func() string {
			if hasEq {
				return val
			}
			if i+1 < len(c.Args) {
				i++
				return c.Args[i]
			}
			return ""
		}
		switch flag {
		case "-m", "--model":
			c.Model = next()
		case "-dev", "--device":
			c.Devices = nil
			for _, d := range strings.Split(next(), ",") {
				if d = strings.TrimSpace(d); d != "" {
					c.Devices = append(c.Devices, d)
				}
			}
		case "-sm", "--split-mode":
			c.SplitMode = next()
		case "-ts", "--tensor-split":
			c.TensorSplit = next()
		case "-c", "--ctx-size":
			c.Ctx, _ = strconv.Atoi(next())
		case "-ctk", "--cache-type-k":
			c.KV = next()
		case "-ctv", "--cache-type-v":
			c.KVV = next()
		case "-fa", "--flash-attn":
			// Older llama.cpp took -fa with no value.
			c.FlashAttn = "on"
			if hasEq {
				c.FlashAttn = val
			} else if i+1 < len(c.Args) {
				switch strings.ToLower(c.Args[i+1]) {
				case "on", "off", "auto", "true", "false", "1", "0":
					i++
					c.FlashAttn = c.Args[i]
				}
			}
		case "-ncmoe", "--n-cpu-moe":
			c.CPUMoE, _ = strconv.Atoi(next())
		case "--mmproj", "-mm":
			c.MMProj = next()
		}
	}
	return c
}
