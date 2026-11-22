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
