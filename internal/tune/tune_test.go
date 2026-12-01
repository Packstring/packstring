package tune

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/packstring/packstring/internal/gpu"
)

func testGPU(name string, free, head int) GPU {
	return GPU{Name: name, Identity: gpu.Identity{Name: name}, FreeMiB: free, Headroom: head, Known: true}
}

func TestClassifyTable(t *testing.T) {
	cases := []struct {
		name string
		in   RegimeInput
		want Regime
	}{
		{"dense", RegimeInput{EstimateMiB: []int{7000}, GPUs: []GPU{testGPU("x", 10000, 1000)}, FullOnGPU: true}, DenseFits},
		{"moe", RegimeInput{EstimateMiB: []int{11000}, GPUs: []GPU{testGPU("x", 10000, 1000)}, ExpertCount: 8, ExpertLayerMiB: 600}, MoESpill},
		{"does not fit", RegimeInput{EstimateMiB: []int{14000}, GPUs: []GPU{testGPU("x", 10000, 1000)}, FullOnGPU: false}, DoesNotFit},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Classify(tc.in).Regime; got != tc.want {
				t.Fatalf("regime=%q want %q", got, tc.want)
			}
		})
	}
}

func TestGridIsSmallAndStable(t *testing.T) {
	got := Grid(GridInput{Seed: Candidate{TensorSplit: []int{60, 40}, Ubatch: 512}, Regime: DenseFits, GPUCount: 2, Supports: map[string]bool{"-ub": true}})
	if len(got) == 0 || len(got) > 12 {
		t.Fatalf("grid size=%d", len(got))
	}
	if got[0].Ubatch != 256 {
		t.Fatalf("first candidate=%+v", got[0])
	}
}

func TestScoresAndKeepRule(t *testing.T) {
	defaultScore, _ := ScoreRuns([]Run{{PromptTokS: 10, GenerationTokS: 20}, {PromptTokS: 12, GenerationTokS: 22}, {PromptTokS: 11, GenerationTokS: 21}})
	win, _ := ScoreRuns([]Run{{PromptTokS: 10, GenerationTokS: 24}, {PromptTokS: 11, GenerationTokS: 25}, {PromptTokS: 10, GenerationTokS: 24}})
	if defaultScore.GenerationTokS != 21 || defaultScore.GenerationNoise != 2 {
		t.Fatalf("default=%+v", defaultScore)
	}
	if ok, _ := Keep(defaultScore, win); !ok {
		t.Fatalf("expected win: default=%+v win=%+v", defaultScore, win)
	}
	lose, _ := ScoreRuns([]Run{{PromptTokS: 10, GenerationTokS: 22}, {PromptTokS: 10, GenerationTokS: 22}, {PromptTokS: 10, GenerationTokS: 22}})
	if ok, _ := Keep(defaultScore, lose); ok {
		t.Fatal("kept a result inside the noise band")
	}
}

func TestFingerprintStale(t *testing.T) {
	f := Fingerprint{BuildTag: "b1", Backend: "Vulkan", GPUIdentities: []gpu.Identity{{Name: "x"}}, OS: "windows", ModelPath: "m", ModelSize: 1, ModelMTime: time.Unix(1, 0)}
	if f.Stale(f) {
		t.Fatal("same fingerprint is stale")
	}
	g := f
	g.GPUIdentities = []gpu.Identity{{Name: "y"}}
	if !f.Stale(g) {
		t.Fatal("changed GPU identity was not stale")
	}
}

func TestQualityCheck(t *testing.T) {
	if ok, _ := QualityCheck("red red red red red red"); ok {
		t.Fatal("repeated reply passed")
	}
	if ok, _ := QualityCheck("red, green, blue"); !ok {
		t.Fatal("normal reply failed")
	}
}

func TestRenderQuotesOverrideTensor(t *testing.T) {
	got := Render(Candidate{TensorSplit: []int{60, 40}, MainGPU: 0, Ubatch: 512, OverrideTensor: []string{"blk.0=CUDA0", "blk.1=Vulkan0"}})
	want := `-ts 60,40 -mg 0 -ub 512 -ot "blk.0=CUDA0;blk.1=Vulkan0"`
	if join(got) != want {
		t.Fatalf("render=%q want %q", join(got), want)
	}
}

func TestFitParamsFixture(t *testing.T) {
	b, err := os.ReadFile("fixture_fit_params.txt")
	if err != nil {
		t.Fatal(err)
	}
	got := ParseFitParams(string(b))
	if len(got.TensorSplit) != 2 || got.TensorSplit[0] != 60 || got.MainGPU != 0 || len(got.OverrideTensor) != 2 {
		t.Fatalf("parsed=%+v", got)
	}
}

func TestHistoryApplyThenRollbackData(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tune.json")
	h, err := OpenHistory(path)
	if err != nil {
		t.Fatal(err)
	}
	v := Version{PreviousCmd: "old", Cmd: "new", Flags: []string{"-ub", "512"}}
	if err := h.Add("model", v); err != nil {
		t.Fatal(err)
	}
	h2, err := OpenHistory(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := h.List("model"); len(got) != 1 || got[0].PreviousCmd != "old" {
		t.Fatalf("history=%+v", got)
	}
	if got := h2.List("model"); len(got) != 1 || got[0].Cmd != "new" {
		t.Fatalf("persisted history=%+v", got)
	}
	if got, err := h.RollbackCommand("model", 0); err != nil || got != "old" {
		t.Fatalf("rollback command=%q err=%v", got, err)
	}
}

func join(v []string) string {
	out := ""
	for i, s := range v {
		if i > 0 {
			out += " "
		}
		out += s
	}
	return out
}

type fakeRunner struct{ calls int }

func (r *fakeRunner) Run(ctx context.Context, c Candidate, _ int) (Run, error) {
	r.calls++
	if r.calls == 4 {
		return Run{}, context.Canceled
	}
	return Run{PromptTokS: 10, GenerationTokS: float64(20 + c.Ubatch/512), Output: "same"}, nil
}

func TestEngineCancellation(t *testing.T) {
	r := &fakeRunner{}
	_, err := (Engine{Runner: r, Repeats: 3}).Run(context.Background(), Candidate{Ubatch: 512}, []Candidate{{Ubatch: 1024}})
	if err != context.Canceled {
		t.Fatalf("error=%v", err)
	}
}

type oomRunner struct{}

func (oomRunner) Run(_ context.Context, c Candidate, _ int) (Run, error) {
	switch c.Ubatch {
	case 1024:
		return Run{}, errors.New("llama-server exited: out of memory")
	case 2048:
		return Run{PromptTokS: 100, GenerationTokS: 30, Output: "ready"}, nil
	}
	return Run{PromptTokS: 100, GenerationTokS: 20, Output: "ready"}, nil
}

func TestEngineSkipsAFailingCandidate(t *testing.T) {
	out, err := (Engine{Runner: oomRunner{}, Repeats: 3}).Run(context.Background(), Candidate{Ubatch: 512}, []Candidate{{Ubatch: 1024}, {Ubatch: 2048}})
	if err != nil || len(out.Skipped) != 1 || !out.Improved || out.Best.Ubatch != 2048 {
		t.Fatalf("out=%+v err=%v", out, err)
	}
}

type winningRunner struct{}

func (winningRunner) Run(_ context.Context, c Candidate, _ int) (Run, error) {
	gen := 20.0
	if c.Ubatch > 512 {
		gen = 24
	}
	return Run{PromptTokS: 100, GenerationTokS: gen, Output: "ready"}, nil
}

func TestEngineKeepsARealWin(t *testing.T) {
	out, err := (Engine{Runner: winningRunner{}, Repeats: 3}).Run(context.Background(), Candidate{Ubatch: 512}, []Candidate{{Ubatch: 1024}})
	if err != nil || !out.Improved || out.Best.Ubatch != 1024 {
		t.Fatalf("out=%+v err=%v", out, err)
	}
}

func TestNilHistoryIsSafe(t *testing.T) {
	var h *History
	if h.List("m") != nil {
		t.Fatal("nil history listed versions")
	}
	if err := h.Add("m", Version{}); err == nil {
		t.Fatal("nil history accepted a version")
	}
	if _, err := h.RollbackCommand("m", 0); err == nil {
		t.Fatal("nil history returned a rollback command")
	}
}

func TestHistoryRollbackRejectsBadIndexAndListIsACopy(t *testing.T) {
	h, err := OpenHistory(filepath.Join(t.TempDir(), "tune.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Add("model", Version{PreviousCmd: "old"}); err != nil {
		t.Fatal(err)
	}
	for _, index := range []int{-1, 1} {
		if _, err := h.RollbackCommand("model", index); err == nil {
			t.Errorf("RollbackCommand(%d) unexpectedly succeeded", index)
		}
	}
	versions := h.List("model")
	versions[0].PreviousCmd = "mutated"
	if got := h.List("model")[0].PreviousCmd; got != "old" {
		t.Fatalf("List exposed mutable history: %q", got)
	}
}
