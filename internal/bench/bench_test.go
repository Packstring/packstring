package bench

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

func TestArgs(t *testing.T) {
	quick, err := Args(`C:\models\model.gguf`, "ROCm0", PresetQuick)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"-m", `C:\models\model.gguf`, "-dev", "ROCm0", "-p", "512", "-n", "128", "-r", "3", "-o", "json"}
	if strings.Join(quick, " ") != strings.Join(want, " ") {
		t.Fatalf("quick args = %v, want %v", quick, want)
	}
	long, err := Args("model.gguf", "Vulkan1", PresetLong)
	if err != nil {
		t.Fatal(err)
	}
	if !containsPair(long, "-d", "8192") {
		t.Fatalf("long args = %v, want depth", long)
	}
	custom, err := ArgsFor("model.gguf", "CUDA0", Settings{Prompt: 1, Generation: 2, Repetitions: 3, FlashAttn: "on", CacheTypeK: "q8_0", CacheTypeV: "q4_0", GPULayers: -1, Batch: 2048, UBatch: 512})
	if err != nil {
		t.Fatal(err)
	}
	for _, pair := range [][2]string{{"-fa", "on"}, {"-ctk", "q8_0"}, {"-ctv", "q4_0"}, {"-ngl", "-1"}, {"-b", "2048"}, {"-ub", "512"}} {
		if !containsPair(custom, pair[0], pair[1]) {
			t.Fatalf("custom args = %v, missing %v", custom, pair)
		}
	}
}

func containsPair(args []string, flag, value string) bool {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag && args[i+1] == value {
			return true
		}
	}
	return false
}

func TestArgsForSweep(t *testing.T) {
	args, err := ArgsForSweep("model.gguf", "CUDA0", SweepSettings{
		Prompt: 512, Generation: 128, Repetitions: 3,
		Batch: []int{512, 1024}, UBatch: []int{256, 512}, FlashAttn: []string{"on", "off"},
		CacheTypeK: []string{"f16", "q8_0"}, CacheTypeV: []string{"f16", "q8_0"}, CPUMoE: []int{2, 3}, Threads: []int{8, 16},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, pair := range [][2]string{{"-b", "512,1024"}, {"-ub", "256,512"}, {"-fa", "on,off"}, {"-ctk", "f16,q8_0"}, {"-ctv", "f16,q8_0"}, {"-ncmoe", "2,3"}, {"-t", "8,16"}} {
		if !containsPair(args, pair[0], pair[1]) {
			t.Fatalf("sweep args = %v, missing %v", args, pair)
		}
	}
	if got := (SweepSettings{Prompt: 1, Generation: 1, Repetitions: 1, Batch: []int{1, 2}, Threads: []int{4, 8}}).Count(); got != 4 {
		t.Fatalf("sweep count = %d, want 4", got)
	}
}

func TestParseSample(t *testing.T) {
	data := []byte(`[
{"build_commit":"225a5345b","build_number":12627,"gpu_info":"NVIDIA GeForce RTX 4070 Ti SUPER","backends":"CUDA","model_filename":"C:\\models\\m.gguf","model_type":"llama 256M Q8_0","model_size":173263104,"n_prompt":64,"n_gen":0,"n_depth":0,"test_time":"2026-11-25T05:29:44Z","avg_ns":5756200,"stddev_ns":0,"avg_ts":11118.446197,"stddev_ts":0.0,"samples_ns":[5756200],"samples_ts":[11118.4]},
{"build_commit":"225a5345b","build_number":12627,"gpu_info":"NVIDIA GeForce RTX 4070 Ti SUPER","backends":"CUDA","devices":"CUDA0","n_prompt":0,"n_gen":16,"n_depth":0,"test_time":"2026-11-25T05:29:44Z","avg_ns":19367200,"stddev_ns":0,"avg_ts":826.139039,"stddev_ts":0.0,"samples_ns":[19367200],"samples_ts":[826.139]}
]`)
	got, err := Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].NPrompt != 64 || got[1].NGen != 16 {
		t.Fatalf("samples = %+v", got)
	}
	if got[0].BuildCommit != "225a5345b" || got[1].AvgTS != 826.139039 {
		t.Fatalf("metadata = %+v", got)
	}
}

func TestParseSweepPairsBySettings(t *testing.T) {
	data := []byte(`[
{"n_batch":512,"n_ubatch":256,"n_threads":8,"n_cpu_moe":3,"flash_attn":true,"type_k":"f16","type_v":"q8_0","n_prompt":512,"n_gen":0,"avg_ts":1200},
{"n_batch":1024,"n_ubatch":256,"n_threads":8,"n_cpu_moe":3,"flash_attn":true,"type_k":"f16","type_v":"q8_0","n_prompt":512,"n_gen":0,"avg_ts":1300},
{"n_batch":512,"n_ubatch":256,"n_threads":8,"n_cpu_moe":3,"flash_attn":true,"type_k":"f16","type_v":"q8_0","n_prompt":0,"n_gen":128,"avg_ts":50},
{"n_batch":1024,"n_ubatch":256,"n_threads":8,"n_cpu_moe":3,"flash_attn":true,"type_k":"f16","type_v":"q8_0","n_prompt":0,"n_gen":128,"avg_ts":55}
]`)
	got, err := ParseSweep(data)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Settings.Batch != 512 || got[1].Settings.Batch != 1024 {
		t.Fatalf("sweep settings = %+v", got)
	}
	if got[0].Settings.FlashAttn != "on" || got[0].Settings.CPUMoE != 3 || got[0].Settings.Threads != 8 || got[0].Generation.AvgTS != 50 {
		t.Fatalf("sweep result = %+v", got[0])
	}
}

func TestStoreRoundTripAndPrune(t *testing.T) {
	path := t.TempDir() + "/bench.json"
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Record(Record{ModelPath: "m.gguf", Devices: "Vulkan0/Vulkan2", SplitRatio: "60.00/40.00"}); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(path)
	if err != nil || len(loaded) != 1 || loaded[0].ModelPath != "m.gguf" || loaded[0].Devices != "Vulkan0/Vulkan2" || loaded[0].SplitRatio != "60.00/40.00" {
		t.Fatalf("loaded = %+v, err=%v", loaded, err)
	}
}

func TestOldRecordHasUnknownFingerprint(t *testing.T) {
	path := t.TempDir() + "/bench.json"
	if err := os.WriteFile(path, []byte(`[{"modelPath":"old.gguf","ppTokS":1,"tgTokS":2}]`), 0o644); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(path)
	if err != nil || len(loaded) != 1 {
		t.Fatalf("loaded = %+v, err=%v", loaded, err)
	}
	if loaded[0].Fingerprint.Known() || loaded[0].Stale || loaded[0].FingerprintState != "" {
		t.Fatalf("old record was not left unknown: %+v", loaded[0])
	}
}

func TestArgsForCPUMoE(t *testing.T) {
	s, _ := SettingsForPreset(PresetQuick)
	s.CPUMoE = 3
	args, err := ArgsFor(`C:\m\Inkling.gguf`, "CUDA0", s)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(args, " ")
	if !strings.Contains(got, "-ncmoe 3") || !strings.HasSuffix(got, "-o json") {
		t.Fatalf("args = %q", got)
	}
	s.CPUMoE = 0
	args, _ = ArgsFor(`C:\m\Inkling.gguf`, "CUDA0", s)
	if strings.Contains(strings.Join(args, " "), "-ncmoe") {
		t.Fatal("-ncmoe passed with 0 CPU layers")
	}
}

func TestArgsForSplit(t *testing.T) {
	s, _ := SettingsForPreset(PresetQuick)
	args, err := ArgsForSplit("model.gguf", []string{"Vulkan0", "Vulkan2"}, []string{"60/40", "50/50"}, s)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"-m", "model.gguf", "-dev", "Vulkan0/Vulkan2", "-sm", "layer", "-ts", "60/40,50/50", "-p", "512", "-n", "128", "-r", "3", "-o", "json"}
	if strings.Join(args, " ") != strings.Join(want, " ") {
		t.Fatalf("split args = %v, want %v", args, want)
	}
}

func TestParseSplit(t *testing.T) {
	data := []byte(`[
{"devices":"Vulkan0/Vulkan2","split_mode":"layer","tensor_split":"60.00/40.00","n_prompt":64,"n_gen":0,"avg_ts":7705.6,"stddev_ts":1.2,"backends":"Vulkan"},
{"devices":"Vulkan0/Vulkan2","split_mode":"layer","tensor_split":"60.00/40.00","n_prompt":0,"n_gen":16,"avg_ts":456.1,"stddev_ts":2.3,"backends":"Vulkan"},
{"devices":"Vulkan0/Vulkan2","split_mode":"layer","tensor_split":"50.00/50.00","n_prompt":64,"n_gen":0,"avg_ts":9416.1,"stddev_ts":1.4,"backends":"Vulkan"},
{"devices":"Vulkan0/Vulkan2","split_mode":"layer","tensor_split":"50.00/50.00","n_prompt":0,"n_gen":16,"avg_ts":453.5,"stddev_ts":2.5,"backends":"Vulkan"}
]`)
	got, err := ParseSplit(data)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].TensorSplit != "60.00/40.00" || got[0].Prompt.AvgTS != 7705.6 || got[1].Generation.AvgTS != 453.5 {
		t.Fatalf("split results = %+v", got)
	}
}

func TestFitsFreeVRAM(t *testing.T) {
	if !FitsFreeVRAM([]int{6000, 4000}, []int{7000, 5000}, 256) {
		t.Fatal("ratio should fit with the safety margin")
	}
	if FitsFreeVRAM([]int{6800, 4000}, []int{7000, 5000}, 256) {
		t.Fatal("ratio should be skipped when one GPU is too close to full")
	}
}

// Real llama-bench b12721 output (4070 Ti SUPER, SmolVLM-256M Q8_0, 2026-11-25) for
// -p 64 -n 16 -r 1 -fa on,off -ctk f16,q8_0 -b 512,1024 -ncmoe 0 -t 8 (fields trimmed).
// flash_attn is numeric (1/0) in this release.
var realSweepJSON = []byte(`[
{"build_commit":"79c69f4b0","build_number":12721,"gpu_info":"NVIDIA GeForce RTX 4070 Ti SUPER","backends":"CUDA","model_type":"llama 256M Q8_0","model_size":173263104,"n_batch":512,"n_ubatch":512,"n_threads":8,"n_cpu_moe":0,"flash_attn":1,"type_k":"f16","type_v":"f16","n_gpu_layers":-1,"n_prompt":64,"n_gen":0,"n_depth":0,"avg_ts":11164.997732,"stddev_ts":0.0},
{"build_commit":"79c69f4b0","build_number":12721,"gpu_info":"NVIDIA GeForce RTX 4070 Ti SUPER","backends":"CUDA","model_type":"llama 256M Q8_0","model_size":173263104,"n_batch":512,"n_ubatch":512,"n_threads":8,"n_cpu_moe":0,"flash_attn":1,"type_k":"f16","type_v":"f16","n_gpu_layers":-1,"n_prompt":0,"n_gen":16,"n_depth":0,"avg_ts":863.119963,"stddev_ts":0.0},
{"build_commit":"79c69f4b0","build_number":12721,"gpu_info":"NVIDIA GeForce RTX 4070 Ti SUPER","backends":"CUDA","model_type":"llama 256M Q8_0","model_size":173263104,"n_batch":512,"n_ubatch":512,"n_threads":8,"n_cpu_moe":0,"flash_attn":0,"type_k":"f16","type_v":"f16","n_gpu_layers":-1,"n_prompt":64,"n_gen":0,"n_depth":0,"avg_ts":10864.952041,"stddev_ts":0.0},
{"build_commit":"79c69f4b0","build_number":12721,"gpu_info":"NVIDIA GeForce RTX 4070 Ti SUPER","backends":"CUDA","model_type":"llama 256M Q8_0","model_size":173263104,"n_batch":512,"n_ubatch":512,"n_threads":8,"n_cpu_moe":0,"flash_attn":0,"type_k":"f16","type_v":"f16","n_gpu_layers":-1,"n_prompt":0,"n_gen":16,"n_depth":0,"avg_ts":777.72971,"stddev_ts":0.0},
{"build_commit":"79c69f4b0","build_number":12721,"gpu_info":"NVIDIA GeForce RTX 4070 Ti SUPER","backends":"CUDA","model_type":"llama 256M Q8_0","model_size":173263104,"n_batch":512,"n_ubatch":512,"n_threads":8,"n_cpu_moe":0,"flash_attn":1,"type_k":"q8_0","type_v":"f16","n_gpu_layers":-1,"n_prompt":64,"n_gen":0,"n_depth":0,"avg_ts":12538.447975,"stddev_ts":0.0},
{"build_commit":"79c69f4b0","build_number":12721,"gpu_info":"NVIDIA GeForce RTX 4070 Ti SUPER","backends":"CUDA","model_type":"llama 256M Q8_0","model_size":173263104,"n_batch":512,"n_ubatch":512,"n_threads":8,"n_cpu_moe":0,"flash_attn":1,"type_k":"q8_0","type_v":"f16","n_gpu_layers":-1,"n_prompt":0,"n_gen":16,"n_depth":0,"avg_ts":776.235549,"stddev_ts":0.0},
{"build_commit":"79c69f4b0","build_number":12721,"gpu_info":"NVIDIA GeForce RTX 4070 Ti SUPER","backends":"CUDA","model_type":"llama 256M Q8_0","model_size":173263104,"n_batch":512,"n_ubatch":512,"n_threads":8,"n_cpu_moe":0,"flash_attn":0,"type_k":"q8_0","type_v":"f16","n_gpu_layers":-1,"n_prompt":64,"n_gen":0,"n_depth":0,"avg_ts":11856.023416,"stddev_ts":0.0},
{"build_commit":"79c69f4b0","build_number":12721,"gpu_info":"NVIDIA GeForce RTX 4070 Ti SUPER","backends":"CUDA","model_type":"llama 256M Q8_0","model_size":173263104,"n_batch":512,"n_ubatch":512,"n_threads":8,"n_cpu_moe":0,"flash_attn":0,"type_k":"q8_0","type_v":"f16","n_gpu_layers":-1,"n_prompt":0,"n_gen":16,"n_depth":0,"avg_ts":736.00103,"stddev_ts":0.0},
{"build_commit":"79c69f4b0","build_number":12721,"gpu_info":"NVIDIA GeForce RTX 4070 Ti SUPER","backends":"CUDA","model_type":"llama 256M Q8_0","model_size":173263104,"n_batch":1024,"n_ubatch":512,"n_threads":8,"n_cpu_moe":0,"flash_attn":1,"type_k":"f16","type_v":"f16","n_gpu_layers":-1,"n_prompt":64,"n_gen":0,"n_depth":0,"avg_ts":13419.160044,"stddev_ts":0.0},
{"build_commit":"79c69f4b0","build_number":12721,"gpu_info":"NVIDIA GeForce RTX 4070 Ti SUPER","backends":"CUDA","model_type":"llama 256M Q8_0","model_size":173263104,"n_batch":1024,"n_ubatch":512,"n_threads":8,"n_cpu_moe":0,"flash_attn":1,"type_k":"f16","type_v":"f16","n_gpu_layers":-1,"n_prompt":0,"n_gen":16,"n_depth":0,"avg_ts":858.079083,"stddev_ts":0.0},
{"build_commit":"79c69f4b0","build_number":12721,"gpu_info":"NVIDIA GeForce RTX 4070 Ti SUPER","backends":"CUDA","model_type":"llama 256M Q8_0","model_size":173263104,"n_batch":1024,"n_ubatch":512,"n_threads":8,"n_cpu_moe":0,"flash_attn":0,"type_k":"f16","type_v":"f16","n_gpu_layers":-1,"n_prompt":64,"n_gen":0,"n_depth":0,"avg_ts":11643.137826,"stddev_ts":0.0},
{"build_commit":"79c69f4b0","build_number":12721,"gpu_info":"NVIDIA GeForce RTX 4070 Ti SUPER","backends":"CUDA","model_type":"llama 256M Q8_0","model_size":173263104,"n_batch":1024,"n_ubatch":512,"n_threads":8,"n_cpu_moe":0,"flash_attn":0,"type_k":"f16","type_v":"f16","n_gpu_layers":-1,"n_prompt":0,"n_gen":16,"n_depth":0,"avg_ts":791.358367,"stddev_ts":0.0},
{"build_commit":"79c69f4b0","build_number":12721,"gpu_info":"NVIDIA GeForce RTX 4070 Ti SUPER","backends":"CUDA","model_type":"llama 256M Q8_0","model_size":173263104,"n_batch":1024,"n_ubatch":512,"n_threads":8,"n_cpu_moe":0,"flash_attn":1,"type_k":"q8_0","type_v":"f16","n_gpu_layers":-1,"n_prompt":64,"n_gen":0,"n_depth":0,"avg_ts":12739.867824,"stddev_ts":0.0},
{"build_commit":"79c69f4b0","build_number":12721,"gpu_info":"NVIDIA GeForce RTX 4070 Ti SUPER","backends":"CUDA","model_type":"llama 256M Q8_0","model_size":173263104,"n_batch":1024,"n_ubatch":512,"n_threads":8,"n_cpu_moe":0,"flash_attn":1,"type_k":"q8_0","type_v":"f16","n_gpu_layers":-1,"n_prompt":0,"n_gen":16,"n_depth":0,"avg_ts":776.593473,"stddev_ts":0.0},
{"build_commit":"79c69f4b0","build_number":12721,"gpu_info":"NVIDIA GeForce RTX 4070 Ti SUPER","backends":"CUDA","model_type":"llama 256M Q8_0","model_size":173263104,"n_batch":1024,"n_ubatch":512,"n_threads":8,"n_cpu_moe":0,"flash_attn":0,"type_k":"q8_0","type_v":"f16","n_gpu_layers":-1,"n_prompt":64,"n_gen":0,"n_depth":0,"avg_ts":11859.099079,"stddev_ts":0.0},
{"build_commit":"79c69f4b0","build_number":12721,"gpu_info":"NVIDIA GeForce RTX 4070 Ti SUPER","backends":"CUDA","model_type":"llama 256M Q8_0","model_size":173263104,"n_batch":1024,"n_ubatch":512,"n_threads":8,"n_cpu_moe":0,"flash_attn":0,"type_k":"q8_0","type_v":"f16","n_gpu_layers":-1,"n_prompt":0,"n_gen":16,"n_depth":0,"avg_ts":764.259409,"stddev_ts":0.0}

]`)

func TestParseSweepRealOutput(t *testing.T) {
	got, err := ParseSweep(realSweepJSON)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 8 {
		t.Fatalf("got %d combinations, want 8 (2 fa x 2 ctk x 2 b)", len(got))
	}
	seen := map[string]bool{}
	for _, r := range got {
		s := r.Settings
		if s.FlashAttn != "on" && s.FlashAttn != "off" {
			t.Fatalf("flash attention = %q, want on/off", s.FlashAttn)
		}
		if r.Prompt.AvgTS <= 0 || r.Generation.AvgTS <= 0 || s.Threads != 8 || s.UBatch != 512 {
			t.Fatalf("result = %+v", r)
		}
		seen[s.FlashAttn+"/"+s.CacheTypeK+"/"+fmt.Sprint(s.Batch)] = true
	}
	if len(seen) != 8 {
		t.Fatalf("combinations not distinct: %v", seen)
	}
}

// Real b12721 -o jsonl output for -fa on,off -ctk f16,q8_0 -ctv f16,q8_0: the
// run stopped at fa off + ctv q8_0 ("quantized V cache requires flash_attn"),
// after three finished combinations (fields trimmed; last line cut mid-write).
var realPartialJSONL = []byte(`{"build_number":12721,"n_batch":2048,"n_ubatch":512,"n_threads":16,"n_cpu_moe":0,"flash_attn":1,"type_k":"f16","type_v":"f16","n_prompt":64,"n_gen":0,"n_depth":0,"avg_ts":10691.792379}
{"build_number":12721,"n_batch":2048,"n_ubatch":512,"n_threads":16,"n_cpu_moe":0,"flash_attn":1,"type_k":"f16","type_v":"f16","n_prompt":0,"n_gen":16,"n_depth":0,"avg_ts":843.454791}
{"build_number":12721,"n_batch":2048,"n_ubatch":512,"n_threads":16,"n_cpu_moe":0,"flash_attn":0,"type_k":"f16","type_v":"f16","n_prompt":64,"n_gen":0,"n_depth":0,"avg_ts":10958.90411}
{"build_number":12721,"n_batch":2048,"n_ubatch":512,"n_threads":16,"n_cpu_moe":0,"flash_attn":0,"type_k":"f16","type_v":"f16","n_prompt":0,"n_gen":16,"n_depth":0,"avg_ts":786.27556}
{"build_number":12721,"n_batch":2048,"n_ubatch":512,"n_threads":16,"n_cpu_moe":0,"flash_attn":1,"type_k":"f16","type_v":"q8_0","n_prompt":64,"n_gen":0,"n_depth":0,"avg_ts":12697.908813}
{"build_number":12721,"n_batch":2048,"n_ubatch":512,"n_threads":16,"n_cpu_moe":0,"flash_attn":1,"type_k":"f16","type_v":"q8_0","n_prompt":0,"n_gen":16,"n_depth":0,"avg_ts":792.498997}
{"build_number":12721,"n_batch":20
`)

func TestParseSweepKeepsFinishedJSONL(t *testing.T) {
	got, err := ParseSweep(realPartialJSONL)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[2].Settings.FlashAttn != "on" || got[2].Settings.CacheTypeV != "q8_0" || got[2].Generation.AvgTS <= 0 {
		t.Fatalf("got %+v", got)
	}
}

func TestQuantizedVNeedsFlash(t *testing.T) {
	for _, c := range []struct {
		fa, v string
		want  bool
	}{{"off", "q8_0", true}, {"off", "q4_0", true}, {"off", "f16", false}, {"on", "q8_0", false}, {"", "q8_0", false}, {"off", "", false}} {
		if got := QuantizedVNeedsFlash(Settings{FlashAttn: c.fa, CacheTypeV: c.v}); got != c.want {
			t.Errorf("fa=%q v=%q: got %v", c.fa, c.v, got)
		}
	}
	if args, _ := ArgsForSweep("m.gguf", "CUDA0", SweepSettings{Prompt: 1, Generation: 1, Repetitions: 1}); !containsPair(args, "-o", "jsonl") {
		t.Fatalf("sweep args = %v, want -o jsonl", args)
	}
}
