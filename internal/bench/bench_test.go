package bench

import (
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

func TestStoreRoundTripAndPrune(t *testing.T) {
	path := t.TempDir() + "/bench.json"
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Record(Record{ModelPath: "m.gguf"}); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(path)
	if err != nil || len(loaded) != 1 || loaded[0].ModelPath != "m.gguf" {
		t.Fatalf("loaded = %+v, err=%v", loaded, err)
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
