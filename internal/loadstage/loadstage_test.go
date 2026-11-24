package loadstage

import (
	"testing"
	"time"
)

func TestDetect(t *testing.T) {
	cases := []struct {
		name  string
		line  string
		stage Stage
	}{
		{"CUDA weights", `0.00.111.530 I srv    load_model: loading model 'C:\\models\\qwen.gguf'`, LoadingWeights},
		{"Vulkan tensors", `llama_model_load: load_tensors: loading tensors`, LoadingWeights},
		{"ROCm offload", `load_tensors: offloading 33 repeating layers to GPU`, LoadingWeights},
		{"KV cache", `llama_kv_cache_init: kv_size = 4096, offload = 1`, AllocatingKVCache},
		{"loose KV wording", `llama_new_context_with_model: allocating KV cache`, AllocatingKVCache},
		{"warmup", `srv  init: warming up the model with an empty run`, WarmingUp},
		{"ready old", `0.02.805.249 I srv  server_run_i: model loaded`, Ready},
		{"ready new", `main: server is listening on http://127.0.0.1:8080`, Ready},
		{"process start", `main: build = 3968 (abc123)`, Starting},
		{"case insensitive", `MAIN: SERVER IS LISTENING on 127.0.0.1:8080`, Ready},
		{"context setup", `llama_context: n_ctx = 4096, n_batch = 512`, AllocatingKVCache},
		{"unrelated", `slot launch_slot_: id  0 | task 0 | processing task`, stageNone},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Detect(tc.line); got != tc.stage {
				t.Errorf("Detect(%q) = %q, want %q", tc.line, got, tc.stage)
			}
		})
	}
}

func TestTrackerMovesForwardAndResets(t *testing.T) {
	t0 := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	tr := New(t0)
	tr.Observe(`load_tensors: loading tensors`, t0.Add(2*time.Second))
	tr.Observe(`llama_kv_cache_init: kv_size = 4096`, t0.Add(5*time.Second))
	tr.Observe(`warming up the model`, t0.Add(8*time.Second))
	tr.Observe(`load_model: loading model`, t0.Add(9*time.Second)) // stale replay

	s := tr.Snapshot()
	if s.Stage != WarmingUp || !s.StageStartedAt.Equal(t0.Add(8*time.Second)) || !s.LoadStartedAt.Equal(t0) {
		t.Fatalf("snapshot before reset = %+v", s)
	}

	tr.Observe(`main: build = 4012`, t0.Add(time.Minute))
	s = tr.Snapshot()
	if s.Stage != Starting || !s.StageStartedAt.Equal(t0.Add(time.Minute)) || !s.LoadStartedAt.Equal(t0.Add(time.Minute)) {
		t.Fatalf("snapshot after process restart = %+v", s)
	}
}

// Real lines from b12627 CUDA, ROCm and Vulkan builds at the default
// verbosity, in the order one load printed them (paths shortened).
func TestRealLoadAtDefaultVerbosity(t *testing.T) {
	lines := []struct {
		text string
		want Stage
	}{
		{`0.00.116.683 I srv  llama_server: initializing ...`, Starting},
		{`0.00.121.550 I srv    load_model: loading model 'D:\models\Ministral-3-14B-Q5_K_M.gguf'`, LoadingWeights},
		{`0.04.661.051 W llama_context: setting new yarn_attn_factor = 1.0000 (mscale == 1.0, mscale_all_dim = 1.0)`, AllocatingKVCache},
		{`0.06.384.420 W resolve_fused_ops: Flash Attention over K/V rows not supported, set to disabled`, AllocatingKVCache},
		{`0.10.381.005 I cmn          init: llama threadpool init, n_threads = 16`, WarmingUp},
		{`0.00.387.241 W load_tensors: ffn up/down are swapped`, WarmingUp}, // late load_tensors line: never moves back
		{`0.13.735.307 I srv    load_model: initializing, n_slots = 4, n_ctx_slot = 65536, kv_unified = 'true'`, WarmingUp},
		{`0.13.743.018 I srv  server_run_i: model loaded`, Ready},
	}
	t0 := time.Date(2026, 11, 23, 13, 39, 54, 0, time.UTC)
	tr := New(t0)
	for i, l := range lines {
		tr.Observe(l.text, t0.Add(time.Duration(i)*time.Second))
		if got := tr.Snapshot().Stage; got != l.want {
			t.Fatalf("after %q: stage %q, want %q", l.text, got, l.want)
		}
	}
}
