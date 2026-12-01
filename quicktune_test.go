package main

import (
	"strings"
	"testing"

	"github.com/packstring/packstring/internal/lanes"
	"github.com/packstring/packstring/internal/tune"
)

func TestRewriteQuickCmdReplacesOwnedFlags(t *testing.T) {
	raw := `"C:\Program Files\llama\llama-server.exe" -m "D:\my models\chat.gguf" --port ${PORT} --tensor-split=70,30 --main-gpu 1 --ubatch-size 256 --n-cpu-moe 2 --override-tensor "blk.0=CUDA0" --ctx-size 8192`
	c := lanes.Parse(raw)
	got, err := rewriteQuickCmd(raw, c, tune.Candidate{
		TensorSplit:    []int{60, 40},
		MainGPU:        0,
		Ubatch:         512,
		CPUMoE:         3,
		OverrideTensor: []string{"blk.0=Vulkan0", "blk.1=CUDA0"},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, old := range []string{"70,30", "--main-gpu 1", "--ubatch-size 256", "--n-cpu-moe 2", "blk.0=CUDA0"} {
		if strings.Contains(got, old) {
			t.Fatalf("old tune flag %q survived: %s", old, got)
		}
	}
	for _, want := range []string{`"C:\Program Files\llama\llama-server.exe"`, `-m "D:\my models\chat.gguf"`, "--port ${PORT}", "-ts 60,40", "-mg 0", "-ub 512", "-ncmoe 3", `-ot "blk.0=Vulkan0;blk.1=CUDA0"`, "--ctx-size 8192"} {
		if !strings.Contains(got, want) {
			t.Errorf("rewritten command lacks %q: %s", want, got)
		}
	}
}
