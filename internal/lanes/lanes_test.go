package lanes

import (
	"reflect"
	"testing"

	"github.com/packstring/packstring/internal/configstore"
	"github.com/packstring/packstring/internal/devices"
	"github.com/packstring/packstring/internal/gpu"
)

func TestSplit(t *testing.T) {
	got := Split("C:\\llama\\llama-server.exe\n  # a comment\n  -m \"D:\\my models\\a.gguf\" --device 'Vulkan0,Vulkan2'\r\n  --port ${PORT}\n")
	want := []string{`C:\llama\llama-server.exe`, "-m", `D:\my models\a.gguf`, "--device", "Vulkan0,Vulkan2", "--port", "${PORT}"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Split = %q\nwant    %q", got, want)
	}
}

func TestExpand(t *testing.T) {
	global := map[string]string{"server": `${dir}\llama-server.exe`, "dir": `C:\llama`}
	model := map[string]string{"dev": "Vulkan2"}
	got := Expand("${server} --device ${dev} --port ${PORT} --alias ${MODEL_ID} ${nope}", "qwen", model, global)
	want := `C:\llama\llama-server.exe --device Vulkan2 --port ${PORT} --alias qwen ${nope}`
	if got != want {
		t.Errorf("Expand = %q", got)
	}
}

func TestParse(t *testing.T) {
	c := Parse(`C:\b\llama-server.exe --model=D:\m.gguf -dev Vulkan0,Vulkan2 -sm layer -ts 60,40 -c 8192 -b 2048 -ub 512 -ngl 99 -ncmoe 3 -t 16 -np 2 --temp 0.7 --top-p=0.9 --repeat-penalty 1.1 --cache-type-v q8_0`)
	if !c.LlamaServer || c.Model != `D:\m.gguf` || !reflect.DeepEqual(c.Devices, []string{"Vulkan0", "Vulkan2"}) || c.SplitMode != "layer" || c.TensorSplit != "60,40" {
		t.Errorf("Parse = %+v", c)
	}
	if c.KVV != "q8_0" {
		t.Errorf("Parse cache value type = %q", c.KVV)
	}
	if c.Ctx != 8192 || c.Batch != 2048 || c.UBatch != 512 || c.GPULayers != 99 || c.CPUMoE != 3 || c.Threads != 16 || c.Parallel != 2 || c.Temp != 0.7 || c.TopP != 0.9 || c.RepeatPenalty != 1.1 {
		t.Errorf("Parse tuning = %+v", c)
	}
	if k := Parse(`C:\k\koboldcpp.exe --model x.gguf --usecuda 0`); k.LlamaServer || k.Model != "" {
		t.Errorf("koboldcpp parsed as llama-server: %+v", k)
	}
}

// The dev machine: 4070 Ti S, 7900 XTX, iGPU (DXGI order), and a Vulkan
// build that numbers them 7900 XTX = 0, iGPU = 1, 4070 = 2.
func devInput(models ...configstore.ModelSummary) Input {
	gpus := []gpu.GPU{
		{Index: 0, Name: "NVIDIA GeForce RTX 4070 Ti SUPER", Vendor: "nvidia", TotalMiB: 16048},
		{Index: 1, Name: "AMD Radeon RX 7900 XTX", Vendor: "amd", TotalMiB: 24560},
		{Index: 2, Name: "AMD Radeon(TM) Graphics", Vendor: "amd", TotalMiB: 512, Integrated: true},
	}
	ds := devices.Parse("  Vulkan0: AMD Radeon RX 7900 XTX (24560 MiB, 1 MiB free)\n  Vulkan1: AMD Radeon(TM) Graphics (48526 MiB, 1 MiB free)\n  Vulkan2: NVIDIA GeForce RTX 4070 Ti SUPER (16061 MiB, 1 MiB free)")
	return Input{
		Models:       models,
		GlobalMacros: map[string]string{"vk": `C:\llama\vulkan\llama-server.exe`},
		GPUs:         gpus,
		Devices:      map[string][]devices.Mapped{`C:\llama\vulkan\llama-server.exe`: devices.Match(gpus, ds)},
		Running:      map[string]string{"chat": "ready"},
	}
}

func ids(ms []Model) []string {
	var out []string
	for _, m := range ms {
		out = append(out, m.ID)
	}
	return out
}

func TestBuild(t *testing.T) {
	v := Build(devInput(
		configstore.ModelSummary{ID: "chat", Cmd: "${vk} -m a.gguf --device Vulkan0 --port ${PORT}"},
		configstore.ModelSummary{ID: "code", Cmd: "${vk} -m b.gguf --device Vulkan2 --port ${PORT}"},
		configstore.ModelSummary{ID: "big", Cmd: "${vk} -m c.gguf --device Vulkan0,Vulkan2 -sm layer -ts 60,40"},
		configstore.ModelSummary{ID: "loose", Cmd: "${vk} -m d.gguf"},
		configstore.ModelSummary{ID: "typo", Cmd: "${vk} -m e.gguf --device Vulkan7"},
		configstore.ModelSummary{ID: "kobold", Cmd: `C:\k\koboldcpp.exe --model f.gguf --usevulkan 0`},
		configstore.ModelSummary{ID: "tiny", Cmd: "${vk} -m g.gguf --device Vulkan1"},
	))

	// Lanes: 4070, 7900 XTX, then the iGPU because a model is pinned there.
	if len(v.Lanes) != 3 || v.Lanes[0].GPU.Index != 0 || v.Lanes[1].GPU.Index != 1 || v.Lanes[2].GPU.Index != 2 {
		t.Fatalf("lanes: %+v", v.Lanes)
	}
	if got := ids(v.Lanes[0].Models); !reflect.DeepEqual(got, []string{"code"}) {
		t.Errorf("4070 lane = %v", got)
	}
	if got := ids(v.Lanes[1].Models); !reflect.DeepEqual(got, []string{"chat"}) {
		t.Errorf("7900 lane = %v", got)
	}
	if v.Lanes[1].Models[0].State != "ready" || v.Lanes[1].Models[0].Backend != "Vulkan" {
		t.Errorf("chat = %+v", v.Lanes[1].Models[0])
	}
	if got := ids(v.Lanes[2].Models); !reflect.DeepEqual(got, []string{"tiny"}) {
		t.Errorf("iGPU lane = %v", got)
	}
	if len(v.Lanes[0].Devices) != 1 || v.Lanes[0].Devices[0].Name != "Vulkan2" {
		t.Errorf("4070 lane devices = %+v", v.Lanes[0].Devices)
	}
	if len(v.Lanes[2].Devices) != 1 || v.Lanes[2].Devices[0].Name != "Vulkan1" {
		t.Errorf("iGPU lane devices = %+v", v.Lanes[2].Devices)
	}
	if len(v.Split) != 1 || v.Split[0].ID != "big" || !reflect.DeepEqual(v.Split[0].GPUs, []int{1, 0}) {
		t.Errorf("split = %+v", v.Split)
	}
	if got := ids(v.Unpinned); !reflect.DeepEqual(got, []string{"loose", "typo", "kobold"}) {
		t.Errorf("unpinned = %v", got)
	}
	for _, m := range v.Unpinned {
		if len(m.Notes) == 0 {
			t.Errorf("%s unpinned without a note", m.ID)
		}
	}
}

func TestBuildNoIGPULaneWhenUnused(t *testing.T) {
	v := Build(devInput())
	if len(v.Lanes) != 2 {
		t.Errorf("want 2 lanes (discrete only), got %d", len(v.Lanes))
	}
}

func TestBuildShowsPinnedIntelIntegratedGPU(t *testing.T) {
	gpus := []gpu.GPU{
		{Index: 0, Name: "Intel(R) Arc(TM) A770 Graphics", Vendor: "intel", TotalMiB: 16384},
		{Index: 1, Name: "Intel(R) Graphics", Vendor: "intel", TotalMiB: 512, Integrated: true},
	}
	ds := devices.Parse("  SYCL0: Intel(R) Arc(TM) A770 Graphics (16368 MiB, 15000 MiB free)\n  SYCL1: Intel(R) Graphics (512 MiB, 500 MiB free)")
	v := Build(Input{
		Models:  []configstore.ModelSummary{{ID: "desktop", Cmd: "llama-server.exe -m desktop.gguf --device SYCL1"}},
		GPUs:    gpus,
		Devices: map[string][]devices.Mapped{"llama-server.exe": devices.Match(gpus, ds)},
	})
	if len(v.Lanes) != 2 || v.Lanes[1].GPU.Index != 1 || !v.Lanes[1].GPU.Integrated {
		t.Fatalf("lanes = %+v, want the pinned Intel iGPU", v.Lanes)
	}
	if len(v.Lanes[1].Models) != 1 || v.Lanes[1].Models[0].ID != "desktop" {
		t.Fatalf("Intel iGPU models = %+v", v.Lanes[1].Models)
	}
}

func TestBuildWarnsWhenOtherAppsCrowdPlannedModels(t *testing.T) {
	in := devInput(configstore.ModelSummary{
		ID: "chat", Cmd: "${vk} -m a.gguf --device Vulkan0 --port ${PORT}",
		Capacities: map[string]int{"radeon-rx-7900-xtx": 9000},
	})
	in.Others = map[int][]Other{1: {{App: "LM Studio", UsedMiB: 14830}}}
	in.Pools = map[string]int{"radeon-rx-7900-xtx": 23500}
	v := Build(in)
	if len(v.Lanes) < 2 {
		t.Fatalf("lanes = %+v", v.Lanes)
	}
	l := v.Lanes[1]
	if !l.OtherWarn || l.PlannedMiB != 9000 || l.RealFreeMiB != 8706 || l.PoolMiB != 23500 {
		t.Errorf("lane capacity = %+v", l)
	}
}
