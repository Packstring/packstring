// Package lanes groups llama-swap's models by the GPU they run on: the
// "GPU lanes" home view (docs/MVP-SPEC.md §7). A model pinned to one GPU
// with --device sits in that GPU's lane; a model on several GPUs is a split
// model; anything else is unpinned.
package lanes

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// Cmd is what Packstring reads from a model's cmd. Only llama-server flags
// are understood; for other servers just Binary and Args are set.
type Cmd struct {
	Binary           string   `json:"binary"`
	Args             []string `json:"args"`
	Model            string   `json:"model"`            // -m / --model
	Devices          []string `json:"devices"`          // --device / -dev, comma-separated
	SplitMode        string   `json:"splitMode"`        // -sm / --split-mode
	TensorSplit      string   `json:"tensorSplit"`      // -ts / --tensor-split, as written
	MainGPU          int      `json:"mainGPU"`          // -mg / --main-gpu; index into Devices
	OverrideTensor   []string `json:"overrideTensor"`   // -ot / --override-tensor rules
	Ctx              int      `json:"ctx"`              // -c / --ctx-size; 0 = llama.cpp's default
	Batch            int      `json:"batch"`            // -b / --batch-size
	UBatch           int      `json:"ubatch"`           // -ub / --ubatch-size
	KV               string   `json:"kv"`               // -ctk / --cache-type-k
	KVV              string   `json:"kvV"`              // -ctv / --cache-type-v
	FlashAttn        string   `json:"flashAttn"`        // -fa / --flash-attn
	GPULayers        int      `json:"gpuLayers"`        // -ngl / --n-gpu-layers
	CPUMoE           int      `json:"cpuMoe"`           // -ncmoe / --n-cpu-moe
	Threads          int      `json:"threads"`          // -t / --threads
	CacheRam         int      `json:"cacheRam"`         // --cache-ram, MiB of prompt cache
	Parallel         int      `json:"parallel"`         // -np / --parallel
	Temp             float64  `json:"temp"`             // --temp / --temperature
	TopP             float64  `json:"topP"`             // --top-p
	RepeatPenalty    float64  `json:"repeatPenalty"`    // --repeat-penalty
	MMProj           string   `json:"mmproj"`           // --mmproj / -mm
	ChatTemplate     string   `json:"chatTemplate"`     // --chat-template
	ChatTemplateFile string   `json:"chatTemplateFile"` // --chat-template-file
	Jinja            bool     `json:"jinja"`            // --jinja
	LlamaServer      bool     `json:"llamaServer"`      // binary looks like llama-server
	present          map[string]bool
}

func (c Cmd) HasCacheRam() bool { return c.present["cacheRam"] }

// Tuning is the subset of llama-server settings that can be changed from the
// tune dialog. Strings preserve an omitted value, as well as values such as
// -1 that llama.cpp uses for automatic defaults.
type Tuning struct {
	Ctx              string `json:"ctx"`
	Batch            string `json:"batch"`
	UBatch           string `json:"ubatch"`
	KV               string `json:"kv"`
	KVV              string `json:"kvV"`
	FlashAttn        string `json:"flashAttn"`
	GPULayers        string `json:"gpuLayers"`
	CPUMoE           string `json:"cpuMoe"`
	Threads          string `json:"threads"`
	CacheRam         string `json:"cacheRam"`
	Parallel         string `json:"parallel"`
	Temp             string `json:"temp"`
	TopP             string `json:"topP"`
	RepeatPenalty    string `json:"repeatPenalty"`
	ChatTemplate     string `json:"chatTemplate"`
	ChatTemplateFile string `json:"chatTemplateFile"`
	Jinja            bool   `json:"jinja"`
}

// TuningFromCmd turns only explicitly supplied flags into dialog values.
func TuningFromCmd(c Cmd) Tuning {
	set := func(key string, value any) string {
		if !c.present[key] {
			return ""
		}
		return fmt.Sprint(value)
	}
	return Tuning{
		Ctx: set("ctx", c.Ctx), Batch: set("batch", c.Batch), UBatch: set("ubatch", c.UBatch),
		KV: set("kv", c.KV), KVV: set("kvv", c.KVV), FlashAttn: set("flash", c.FlashAttn),
		GPULayers: set("gpuLayers", c.GPULayers), CPUMoE: set("cpuMoe", c.CPUMoE),
		Threads: set("threads", c.Threads), Parallel: set("parallel", c.Parallel),
		CacheRam: set("cacheRam", c.CacheRam),
		Temp:     set("temp", c.Temp), TopP: set("topP", c.TopP), RepeatPenalty: set("repeat", c.RepeatPenalty),
		ChatTemplate: set("chatTemplate", c.ChatTemplate), ChatTemplateFile: set("chatTemplateFile", c.ChatTemplateFile), Jinja: c.present["jinja"],
	}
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
	c := Cmd{Binary: args[0], Args: args[1:], present: map[string]bool{}}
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
		case "-mg", "--main-gpu":
			c.MainGPU, _ = strconv.Atoi(next())
			c.present["mainGPU"] = true
		case "-ot", "--override-tensor":
			c.OverrideTensor = strings.Split(next(), ";")
		case "-c", "--ctx-size":
			c.Ctx, _ = strconv.Atoi(next())
			c.present["ctx"] = true
		case "-b", "--batch-size":
			c.Batch, _ = strconv.Atoi(next())
			c.present["batch"] = true
		case "-ub", "--ubatch-size":
			c.UBatch, _ = strconv.Atoi(next())
			c.present["ubatch"] = true
		case "-ctk", "--cache-type-k":
			c.KV = next()
			c.present["kv"] = true
		case "-ctv", "--cache-type-v":
			c.KVV = next()
			c.present["kvv"] = true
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
			c.present["flash"] = true
		case "-ngl", "--gpu-layers", "--n-gpu-layers":
			c.GPULayers, _ = strconv.Atoi(next())
			c.present["gpuLayers"] = true
		case "-ncmoe", "--n-cpu-moe":
			c.CPUMoE, _ = strconv.Atoi(next())
			c.present["cpuMoe"] = true
		case "-t", "--threads":
			c.Threads, _ = strconv.Atoi(next())
			c.present["threads"] = true
		case "--cache-ram":
			c.CacheRam, _ = strconv.Atoi(next())
			c.present["cacheRam"] = true
		case "-np", "--parallel":
			c.Parallel, _ = strconv.Atoi(next())
			c.present["parallel"] = true
		case "--temp", "--temperature":
			c.Temp, _ = strconv.ParseFloat(next(), 64)
			c.present["temp"] = true
		case "--top-p":
			c.TopP, _ = strconv.ParseFloat(next(), 64)
			c.present["topP"] = true
		case "--repeat-penalty":
			c.RepeatPenalty, _ = strconv.ParseFloat(next(), 64)
			c.present["repeat"] = true
		case "--mmproj", "-mm":
			c.MMProj = next()
		case "--chat-template":
			c.ChatTemplate = next()
			c.present["chatTemplate"] = true
		case "--chat-template-file":
			c.ChatTemplateFile = next()
			c.present["chatTemplateFile"] = true
		case "--jinja":
			c.Jinja = true
			c.present["jinja"] = true
		}
	}
	return c
}
