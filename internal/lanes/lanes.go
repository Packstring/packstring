package lanes

import (
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/packstring/packstring/internal/capacity"
	"github.com/packstring/packstring/internal/configstore"
	"github.com/packstring/packstring/internal/devices"
	"github.com/packstring/packstring/internal/gpu"
)

// Model is one model as the lanes view shows it.
type Model struct {
	ID                 string          `json:"id"`
	Name               string          `json:"name"`
	Cmd                Cmd             `json:"cmd"`
	Backend            string          `json:"backend"` // e.g. "Vulkan", "CUDA"; "" if unknown
	GPUs               []int           `json:"gpus"`    // gpu.GPU.Index per device, in --device order, unique
	State              string          `json:"state"`   // llama-swap state: "" (stopped), starting, ready, stopping...
	FileMiB            int             `json:"fileMiB"` // .gguf size on disk (all shards); 0 if unknown
	Notes              []string        `json:"notes"`   // why it's unpinned, or mapping doubts
	DeviceWarnings     []DeviceWarning `json:"deviceWarnings"`
	Line               int             `json:"line"`
	LoadStage          string          `json:"loadStage"`
	LoadStageStartedAt time.Time       `json:"loadStageStartedAt"`
	LoadStartedAt      time.Time       `json:"loadStartedAt"`
	EstimatedMiB       int             `json:"estimatedMiB"`
	MeasuredMiB        int             `json:"measuredMiB"`
}

// DeviceWarning is shown when a remembered --device name now selects another
// physical GPU. Fixing it is deliberately a separate config preview action.
type DeviceWarning struct {
	Device       string `json:"device"`
	CurrentName  string `json:"currentName"`
	ExpectedName string `json:"expectedName"`
	Message      string `json:"message"`
}

// Lane is one GPU and the models pinned to it.
type Lane struct {
	GPU         gpu.GPU          `json:"gpu"`
	Devices     []devices.Mapped `json:"devices"` // llama.cpp names for this GPU, across the builds in use
	Models      []Model          `json:"models"`
	Others      []Other          `json:"others"` // VRAM used by other apps (LM Studio, the desktop...)
	PoolMiB     int              `json:"poolMiB"`
	PlannedMiB  int              `json:"plannedMiB"`
	RealFreeMiB int              `json:"realFreeMiB"` // what models can have while other apps keep their VRAM
	OtherWarn   bool             `json:"otherWarn"`   // the pool lets llama-swap plan more than that
}

// View is the whole lanes screen.
type View struct {
	Lanes    []Lane  `json:"lanes"`
	Split    []Model `json:"split"`    // on two or more GPUs
	Unpinned []Model `json:"unpinned"` // GPU unknown
}

// Input is everything Build needs; the caller gathers it (files, processes,
// HTTP), so Build itself is pure and testable.
type Input struct {
	Models       []configstore.ModelSummary
	GlobalMacros map[string]string
	GPUs         []gpu.GPU
	// Devices maps a llama-server binary path to its matched devices.
	Devices map[string][]devices.Mapped
	// DeviceErrors maps a binary path to why --list-devices failed.
	DeviceErrors    map[string]string
	Running         map[string]string // model id -> llama-swap state
	FileMiB         func(path string) int
	Others          map[int][]Other                    // gpu index -> other apps' VRAM (see Others)
	Pools           map[string]int                     // pool name -> MiB; missing pools use the default
	Headroom        map[int]int                        // per-GPU reserve; missing uses the default
	AllowIntegrated map[int]bool                       // explicit per-GPU iGPU opt-in
	Remembered      map[string]map[string]gpu.Identity // model ID -> device -> adapter
}

// Build sorts the models into lanes.
func Build(in Input) View {
	var v View
	laneOf := map[int]int{} // gpu index -> position in v.Lanes
	planned := PlannedMiB(in.Models, in.GPUs)
	addLane := func(g gpu.GPU) {
		laneOf[g.Index] = len(v.Lanes)
		pool := in.Pools[PoolName(in.GPUs, g)]
		headroom := in.Headroom[g.Index]
		if headroom <= 0 {
			headroom = capacity.HeadroomMiB
		}
		if pool <= 0 {
			pool = g.TotalMiB - headroom
		}
		var other int
		for _, o := range in.Others[g.Index] {
			other += o.UsedMiB
		}
		v.Lanes = append(v.Lanes, Lane{
			GPU: g, Others: in.Others[g.Index], PoolMiB: pool, PlannedMiB: planned[g.Index],
			RealFreeMiB: capacity.ForModelsWithHeadroom(g.TotalMiB, other, headroom),
			OtherWarn:   capacity.PoolOverstatedWithHeadroom(g.TotalMiB, pool, other, planned[g.Index], headroom),
		})
	}
	for _, g := range in.GPUs {
		if !g.Integrated || in.AllowIntegrated[g.Index] {
			addLane(g)
		}
	}
	byIndex := map[int]gpu.GPU{}
	for _, g := range in.GPUs {
		byIndex[g.Index] = g
	}
	fileMiB := in.FileMiB
	if fileMiB == nil {
		fileMiB = func(string) int { return 0 }
	}

	for _, s := range in.Models {
		cmd := Parse(Expand(s.Cmd, s.ID, s.Macros, in.GlobalMacros))
		m := Model{ID: s.ID, Name: s.Name, Cmd: cmd, State: in.Running[s.ID], Line: s.Line}
		if cmd.Model != "" {
			m.FileMiB = fileMiB(cmd.Model)
		}
		switch {
		case !cmd.LlamaServer:
			m.Notes = append(m.Notes, "not llama-server, so Packstring can't tell which GPU it uses")
		case len(cmd.Devices) == 0:
			m.Notes = append(m.Notes, "no --device: llama.cpp may use every GPU it sees, iGPU included")
		case in.DeviceErrors[cmd.Binary] != "":
			m.Notes = append(m.Notes, "couldn't list devices: "+in.DeviceErrors[cmd.Binary])
		default:
			resolve(&m, in.Devices[cmd.Binary])
		}
		for _, mismatch := range devices.Compare(in.GPUs, in.Devices[cmd.Binary], in.Remembered[s.ID]) {
			m.DeviceWarnings = append(m.DeviceWarnings, DeviceWarning{
				Device: mismatch.Device, CurrentName: mismatch.Current.Name,
				ExpectedName: mismatch.Expected.Name,
				Message:      mismatch.Device + " is now the " + mismatch.Current.Name + "; this model was placed on the " + mismatch.Expected.Name,
			})
		}

		switch {
		case len(m.GPUs) == 1:
			g := m.GPUs[0]
			if adapter, ok := byIndex[g]; ok && adapter.Integrated && !in.AllowIntegrated[g] {
				m.Notes = append(m.Notes, "integrated GPU is disabled for placement")
				v.Unpinned = append(v.Unpinned, m)
				continue
			}
			if _, ok := laneOf[g]; !ok { // pinned to the iGPU: give it a lane
				addLane(byIndex[g])
			}
			v.Lanes[laneOf[g]].Models = append(v.Lanes[laneOf[g]].Models, m)
		case len(m.GPUs) > 1:
			v.Split = append(v.Split, m)
		default:
			v.Unpinned = append(v.Unpinned, m)
		}
	}

	// Map after models too: a model pinned to the iGPU can add its lane late.
	seen := map[string]bool{}
	for _, ms := range in.Devices {
		for _, m := range ms {
			key := m.Name + "\x00" + m.Description
			if m.GPU < 0 || seen[key] {
				continue
			}
			seen[key] = true
			if _, ok := laneOf[m.GPU]; ok {
				l := &v.Lanes[laneOf[m.GPU]]
				l.Devices = append(l.Devices, m)
			}
		}
	}
	return v
}

// PlannedMiB sums the capacity reservations for each GPU's pool. A split
// model contributes to every pool it names, as it can occupy both cards.
func PlannedMiB(models []configstore.ModelSummary, all []gpu.GPU) map[int]int {
	out := map[int]int{}
	for _, g := range all {
		pool := PoolName(all, g)
		for _, m := range models {
			out[g.Index] += m.Capacities[pool]
		}
	}
	return out
}

// resolve fills m.GPUs and m.Backend from the model's --device list.
func resolve(m *Model, ds []devices.Mapped) {
	byName := map[string]devices.Mapped{}
	for _, d := range ds {
		byName[d.Name] = d
	}
	backends := map[string]bool{}
	have := map[int]bool{}
	var gpus []int
	unknown := false
	for _, name := range m.Cmd.Devices {
		d, ok := byName[name]
		switch {
		case !ok:
			m.Notes = append(m.Notes, name+" isn't a device of "+filepath.Base(m.Cmd.Binary))
			unknown = true
			continue
		case d.GPU < 0:
			m.Notes = append(m.Notes, name+" ("+d.Description+") isn't a local GPU Packstring knows")
			unknown = true
			continue
		case !d.Sure:
			m.Notes = append(m.Notes, name+" matched to a GPU by order (identical cards): confirm it's the right one")
		}
		backends[d.Backend] = true
		if !have[d.GPU] {
			have[d.GPU] = true
			gpus = append(gpus, d.GPU)
		}
	}
	if unknown {
		// Part of the placement is unknown: keep it out of the lanes, where
		// it would look fully accounted for.
		return
	}
	m.GPUs = gpus
	for b := range backends {
		if m.Backend == "" {
			m.Backend = b
		} else if m.Backend != b {
			m.Backend = "mixed"
		}
	}
}

var shardRE = regexp.MustCompile(`-(\d{5})-of-(\d{5})\.gguf$`)

// FileMiB is the size of a .gguf on disk, adding up every shard of a split
// model (name-00001-of-00003.gguf). 0 if the file can't be read.
func FileMiB(path string) int {
	if m := shardRE.FindStringSubmatchIndex(path); m != nil {
		prefix := path[:m[0]]
		of := path[m[4]:m[5]]
		matches, _ := filepath.Glob(prefix + "-*-of-" + of + ".gguf")
		var total int64
		for _, p := range matches {
			if st, err := os.Stat(p); err == nil {
				total += st.Size()
			}
		}
		return int(total >> 20)
	}
	st, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return int(st.Size() >> 20)
}
