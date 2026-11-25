package estimator

import (
	"os"
	"testing"
)

// Runs only where the dev machine's test model exists.
func TestEstimateRealModel(t *testing.T) {
	const model = `D:\FermesLocalReviewer\models\Ministral-3-14B-Reasoning-2512-Q5_K_M.gguf`
	if _, err := os.Stat(model); err != nil {
		t.Skip("test model not present")
	}
	one, err := Estimate(Request{Model: model, Ctx: 8192, FlashAttn: true})
	if err != nil {
		t.Fatal(err)
	}
	// Measured ~10.2 GiB on the 7900 XTX.
	if len(one.PerGPUMiB) != 1 || one.PerGPUMiB[0] < 9500 || one.PerGPUMiB[0] > 11500 {
		t.Errorf("single GPU estimate = %v MiB", one.PerGPUMiB)
	}
	split, err := Estimate(Request{Model: model, Ctx: 8192, FlashAttn: true, Split: []int{60, 40}})
	if err != nil {
		t.Fatal(err)
	}
	// Measured ~6.1 + 4.2 GiB.
	if len(split.PerGPUMiB) != 2 || split.PerGPUMiB[0] <= split.PerGPUMiB[1] {
		t.Errorf("split estimate = %v MiB", split.PerGPUMiB)
	}
	if one.MaxCtx <= 0 || one.Arch == "" {
		t.Errorf("info missing: %+v", one)
	}
}

func TestKVType(t *testing.T) {
	if _, err := kvType("q8_0"); err != nil {
		t.Error(err)
	}
	if _, err := kvType("nope"); err == nil {
		t.Error("want error for unknown type")
	}
}

func TestMixLabel(t *testing.T) {
	const gib = 1 << 30
	cases := []struct {
		name     string
		declared string
		bytes    map[string]uint64
		want     string
	}{
		// Real: Unsloth Inkling-2-Mini UD-Q4_K_XL declares Q8_0 (file_type 7).
		{"declared type isn't the main one", "Q8_0", map[string]uint64{"NVFP4": 10_936 << 20, "Q8_0": 5_724 << 20, "BF16": 1}, "NVFP4 + Q8_0"},
		// Real: SmolVLM-256M-Instruct-Q8_0.
		{"plain file", "Q8_0", map[string]uint64{"Q8_0": 164 << 20}, "Q8_0"},
		// A usual K-quant mix keeps its own name.
		{"Q4_K_M keeps its name", "Q4_K_M", map[string]uint64{"Q4_K": 3 * gib, "Q6_K": 1 * gib}, "Q4_K_M"},
		{"small second type not named", "Q8_0", map[string]uint64{"IQ4_XS": 9 * gib, "Q8_0": 1 * gib}, "IQ4_XS"},
		{"no tensors", "F16", nil, "F16"},
		// IQ mixes store most weights in a sibling type of the same width
		// (seen on a real Qwen3.8-27B IQ3_M file).
		{"IQ3_M over IQ3_S", "IQ3_M", map[string]uint64{"IQ3_S": 9 * gib, "IQ4_XS": 3 * gib, "Q6_K": 1 * gib}, "IQ3_M"},
		{"IQ2_M over IQ2_S", "IQ2_M", map[string]uint64{"IQ2_S": 8 * gib, "IQ3_S": 3 * gib}, "IQ2_M"},
		{"BF16 is not F16", "F16", map[string]uint64{"BF16": 9 * gib}, "BF16"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := mixLabel(tc.declared, tc.bytes); got != tc.want {
				t.Fatalf("mixLabel = %q, want %q", got, tc.want)
			}
		})
	}
}
