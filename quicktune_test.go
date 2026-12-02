package main

import (
	"strings"
	"testing"

	"github.com/packstring/packstring/internal/estimator"
	"github.com/packstring/packstring/internal/lanes"
	"github.com/packstring/packstring/internal/tune"
)

func TestRewriteQuickCmdReplacesOwnedFlags(t *testing.T) {
	raw := `"C:\Program Files\llama\llama-server.exe" -m "D:\my models\chat.gguf" --port ${PORT} --tensor-split=70,30 --main-gpu 1 --ubatch-size 256 --cache-ram 512 --n-cpu-moe 2 --override-tensor "blk.0=CUDA0" --ctx-size 8192`
	c := lanes.Parse(raw)
	got, err := rewriteQuickCmd(raw, c, tune.Candidate{
		TensorSplit:    []int{60, 40},
		MainGPU:        0,
		Ubatch:         512,
		CacheRAM:       2048,
		CPUMoE:         3,
		OverrideTensor: []string{"blk.0=Vulkan0", "blk.1=CUDA0"},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, old := range []string{"70,30", "--main-gpu 1", "--ubatch-size 256", "--cache-ram 512", "--n-cpu-moe 2", "blk.0=CUDA0"} {
		if strings.Contains(got, old) {
			t.Fatalf("old tune flag %q survived: %s", old, got)
		}
	}
	for _, want := range []string{`"C:\Program Files\llama\llama-server.exe"`, `-m "D:\my models\chat.gguf"`, "--port ${PORT}", "-ts 60,40", "-mg 0", "-ub 512", "--cache-ram 2048", "-ncmoe 3", `-ot "blk.0=Vulkan0;blk.1=CUDA0"`, "-c 8192"} {
		if !strings.Contains(got, want) {
			t.Errorf("rewritten command lacks %q: %s", want, got)
		}
	}
}

func TestRewriteQuickCmdCanSelectZeroCacheRAM(t *testing.T) {
	raw := `llama-server -m model.gguf --cache-ram 512 --threads 8`
	c := lanes.Parse(raw)
	got, err := rewriteQuickCmd(raw, c, tune.Candidate{CacheRAM: 0, CacheRAMSet: true, Threads: 8})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(got, "--cache-ram 512") || !strings.Contains(got, "--cache-ram 0") {
		t.Fatalf("cache ram was not explicitly reset: %s", got)
	}
}

func TestDeepOptionsScreenCacheRAM(t *testing.T) {
	options := deepOptions(tune.Candidate{}, lanes.Cmd{}, estimator.Result{}, map[string]bool{"--cache-ram": true}, 1, 1024)
	seen := map[int]bool{}
	for _, option := range options {
		if option.knob != tune.KnobCacheRAM {
			continue
		}
		seen[option.candidate.CacheRAM] = option.candidate.CacheRAMSet
	}
	for _, value := range []int{0, 1024, 2048} {
		if !seen[value] {
			t.Fatalf("cache-ram candidate %d was not explicit: %v", value, seen)
		}
	}
}
