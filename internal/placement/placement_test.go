package placement

import "testing"

// The maintainers' own box: RX 7900 XTX (24 GB) + RTX 4070 Ti SUPER (16 GB)
// using a Vulkan build of llama.cpp.
func TestGenerateMixedVendorVulkan(t *testing.T) {
	p := Placement{
		Binary:      `C:\llama.cpp\vulkan\llama-server.exe`,
		Model:       `D:\models\big.gguf`,
		Devices:     []string{"Vulkan0", "Vulkan1"},
		SplitMode:   SplitLayer,
		TensorSplit: []int{60, 40},
		MainDevice:  "Vulkan0",
		GPULayers:   -1,
		Ctx:         32768,
		KVCacheK:    "q8_0",
		KVCacheV:    "q8_0",
		FlashAttn:   "auto",
		ExtraArgs:   "--jinja",
	}
	g, err := p.Generate()
	if err != nil {
		t.Fatal(err)
	}
	want := `C:\llama.cpp\vulkan\llama-server.exe --port ${PORT} -m D:\models\big.gguf --device Vulkan0,Vulkan1 -ngl 999 -sm layer -ts 60,40 -mg 0 -c 32768 -ctk q8_0 -ctv q8_0 -fa auto --jinja`
	if g.Cmd != want {
		t.Errorf("cmd:\n got %s\nwant %s", g.Cmd, want)
	}
	if len(g.Env) != 0 {
		t.Errorf("env: %v", g.Env)
	}
}

func TestMainDeviceIndexFollowsDeviceOrder(t *testing.T) {
	g, err := Placement{Binary: "b", Model: "m", Devices: []string{"CUDA1", "CUDA0"}, MainDevice: "CUDA0"}.Generate()
	if err != nil {
		t.Fatal(err)
	}
	if want := "b --port ${PORT} -m m --device CUDA1,CUDA0 -ngl 0 -sm layer -mg 1"; g.Cmd != want {
		t.Errorf("got %s", g.Cmd)
	}
}

func TestSingleDeviceOmitsSplitFlags(t *testing.T) {
	g, err := Placement{Binary: "llama-server", Model: "m.gguf", Devices: []string{"CUDA0"}, GPULayers: -1}.Generate()
	if err != nil {
		t.Fatal(err)
	}
	if want := "llama-server --port ${PORT} -m m.gguf --device CUDA0 -ngl 999"; g.Cmd != want {
		t.Errorf("got %s", g.Cmd)
	}
}

func TestQuotesPathsWithSpaces(t *testing.T) {
	g, err := Placement{Binary: `C:\Program Files\llama\llama-server.exe`, Model: "m.gguf", Devices: []string{"Vulkan0"}}.Generate()
	if err != nil {
		t.Fatal(err)
	}
	if want := `"C:\Program Files\llama\llama-server.exe" --port ${PORT} -m m.gguf --device Vulkan0 -ngl 0`; g.Cmd != want {
		t.Errorf("got %s", g.Cmd)
	}
}

func TestMixedBackendsWarns(t *testing.T) {
	issues := Placement{Binary: "b", Model: "m", Devices: []string{"CUDA0", "Vulkan1"}}.Validate()
	if len(issues) != 1 || issues[0].Level != "warning" {
		t.Errorf("got %+v", issues)
	}
}

func TestValidateRejects(t *testing.T) {
	cases := map[string]Placement{
		"tensor+quant KV": {Binary: "b", Model: "m", Devices: []string{"Vulkan0", "Vulkan1"}, SplitMode: SplitTensor, KVCacheK: "q8_0"},
		"split length":    {Binary: "b", Model: "m", Devices: []string{"Vulkan0", "Vulkan1"}, TensorSplit: []int{100}},
		"main device":     {Binary: "b", Model: "m", Devices: []string{"Vulkan0", "Vulkan1"}, MainDevice: "Vulkan3"},
		"duplicate":       {Binary: "b", Model: "m", Devices: []string{"Vulkan0", "Vulkan0"}},
		"no devices":      {Binary: "b", Model: "m"},
		"no binary":       {Model: "m", Devices: []string{"Vulkan0"}},
	}
	for name, p := range cases {
		if _, err := p.Generate(); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
}

func TestBackendAndTensorKVValidation(t *testing.T) {
	for _, kv := range []string{"q8_0", "q4_0"} {
		issues := (Placement{Binary: "b", Model: "m", Devices: []string{"Vulkan0", "Vulkan1"}, SplitMode: SplitTensor, KVCacheK: kv}).Validate()
		if len(issues) != 1 || issues[0].Level != "error" {
			t.Errorf("quantized KV %q issues = %+v", kv, issues)
		}
	}
	if issues := (Placement{Binary: "b", Model: "m", Devices: []string{"Vulkan0", "Vulkan1"}, SplitMode: SplitTensor, KVCacheK: "f16"}).Validate(); len(issues) != 0 {
		t.Errorf("f16 KV unexpectedly rejected: %+v", issues)
	}
}

func TestBackend(t *testing.T) {
	for in, want := range map[string]string{"Vulkan1": "Vulkan", "CUDA0": "CUDA", "ROCm12": "ROCm"} {
		if got := Backend(in); got != want {
			t.Errorf("Backend(%q) = %q, want %q", in, got, want)
		}
	}
}
