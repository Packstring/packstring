package metrics

import "testing"

func TestParsePrometheusText(t *testing.T) {
	got, err := Parse(`# HELP llama_requests_total requests
# TYPE llama_requests_total counter
llama_requests_total{model="qwen\"3",host="a"} 12 1700000000000
llama_tokens_per_second{model="qwen\"3"} 42.5
ignored 1
`)
	if err != nil || len(got) != 3 {
		t.Fatalf("samples = %+v, err = %v", got, err)
	}
	if got[0].Labels["model"] != `qwen"3` || got[0].Timestamp != 1700000000000 {
		t.Fatalf("labels/timestamp = %+v", got[0])
	}
}

func TestParseRejectsMalformedSample(t *testing.T) {
	if _, err := Parse("metric{model=oops} 1\n"); err == nil {
		t.Fatal("malformed labels were accepted")
	}
}

func TestByGPU(t *testing.T) {
	samples := []Sample{
		{Name: GPUTemperature, Labels: map[string]string{"gpu": "0000:01:00.0", "name": "GPU A"}, Value: 62.5},
		{Name: GPUMemoryUsed, Labels: map[string]string{"gpu": "0000:01:00.0", "name": "GPU A"}, Value: 2 * 1024 * 1024},
		{Name: GPUUtil, Labels: map[string]string{"gpu": "0000:01:00.0", "name": "GPU A"}, Value: 74},
	}
	got := ByGPU(samples)
	if len(got) != 1 || !got[0].TemperatureOK || got[0].TemperatureC != 62.5 || !got[0].MemoryUsedOK || got[0].MemoryUsed != 2*1024*1024 || !got[0].UtilOK {
		t.Fatalf("metrics = %+v", got)
	}
}

func TestByGPUIgnoresNonGPUAndNeedsIdentity(t *testing.T) {
	got := ByGPU([]Sample{
		{Name: "llamaswap_cpu_util_percent", Labels: map[string]string{"core": "0"}, Value: 3},
		{Name: GPUUtil, Labels: map[string]string{}, Value: 3},
	})
	if len(got) != 0 {
		t.Fatalf("metrics = %+v", got)
	}
}
