package tune

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestScreenDropsOnlyNoise(t *testing.T) {
	base := []Run{{PromptTokS: 100, GenerationTokS: 50}, {PromptTokS: 102, GenerationTokS: 51}, {PromptTokS: 98, GenerationTokS: 49}}
	got := Screen([]ScreenObservation{
		{Knob: KnobBatch, Baseline: base, Values: map[string][]Run{"same": {{PromptTokS: 101, GenerationTokS: 50}, {PromptTokS: 100, GenerationTokS: 51}, {PromptTokS: 99, GenerationTokS: 49}}}},
		{Knob: KnobThreads, Baseline: base, Values: map[string][]Run{"faster": {{PromptTokS: 100, GenerationTokS: 60}, {PromptTokS: 101, GenerationTokS: 61}, {PromptTokS: 99, GenerationTokS: 59}}}},
	})
	if len(got) != 2 || !got[0].Dropped || got[1].Dropped {
		t.Fatalf("decisions = %+v", got)
	}
}

func TestRefineGrid(t *testing.T) {
	if got := RefineGrid(50, 20, 5, 95); len(got) != 3 || got[0] != 40 || got[1] != 50 || got[2] != 60 {
		t.Fatalf("grid = %v", got)
	}
	if got := RefineGrid(5, 2, 5, 95); len(got) != 2 || got[0] != 5 || got[1] != 6 {
		t.Fatalf("clamped grid = %v", got)
	}
}

func TestScoreRunsIsMedianOfThree(t *testing.T) {
	got, err := ScoreRuns([]Run{{PromptTokS: 30, GenerationTokS: 9}, {PromptTokS: 10, GenerationTokS: 7}, {PromptTokS: 20, GenerationTokS: 8}})
	if err != nil || got.PromptTokS != 20 || got.GenerationTokS != 8 || got.Runs != 3 {
		t.Fatalf("score = %+v, err = %v", got, err)
	}
}

func TestBuildProfilesUsesModelAndFallback(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	records := []HistorySample{
		{Model: "model", Prompt: 100, Generated: 10, FinishedAt: now, DurationMS: 1000},
		{Model: "model", Prompt: 200, Generated: 20, FinishedAt: now.Add(500 * time.Millisecond), DurationMS: 1000},
		{Model: "other", Prompt: 900, Generated: 90, FinishedAt: now.Add(2 * time.Second), DurationMS: 1000},
	}
	profiles := BuildProfiles(records, "model")
	if len(profiles) != 3 || profiles[1].Prompt != 100 || profiles[1].Generated != 10 {
		t.Fatalf("profiles = %+v", profiles)
	}
	if profiles[0].Prompt != 2000 || profiles[0].Generated != 100 {
		t.Fatalf("agent fallback = %+v", profiles[0])
	}
	if profiles[2].Slots != 2 {
		t.Fatalf("serve slots = %d", profiles[2].Slots)
	}
	noHistory := BuildProfiles(nil, "model")
	if noHistory[0].Prompt != 2000 || noHistory[0].Generated != 100 {
		t.Fatalf("no-history agent = %+v", noHistory[0])
	}
	fallback := BuildProfiles([]HistorySample{{Model: "other", Prompt: 300, Generated: 30}}, "missing")
	if fallback[1].Prompt != 300 || fallback[1].Generated != 30 {
		t.Fatalf("all-model fallback = %+v", fallback[1])
	}
}

func TestFindMaxContextWithFakeLoader(t *testing.T) {
	got, err := FindMaxContext(context.Background(), 8192, 16384, func(_ context.Context, size int, prompt string) error {
		if !strings.HasSuffix(prompt, "Answer: context.") {
			return errors.New("prompt did not end with question")
		}
		if size > 4096 {
			return errors.New("does not fit")
		}
		return nil
	})
	if err != nil || got != 4096 {
		t.Fatalf("context = %d, err = %v", got, err)
	}
}

func TestWriteRouterINIFixture(t *testing.T) {
	got, err := WriteRouterINI([]RouterModel{{Name: "chat", Model: `C:\models\chat.gguf`, Settings: []RouterSetting{{Key: "ctx-size", Value: "8192"}, {Key: "flash-attn", Value: "on"}}}})
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile(filepath.Join("testdata", "router.ini"))
	if err != nil {
		t.Fatal(err)
	}
	// A Windows checkout may give the fixture CRLF line endings.
	if wantText := strings.ReplaceAll(string(want), "\r\n", "\n"); got != wantText {
		t.Fatalf("ini = %q\nwant %q", got, wantText)
	}
}

func TestBuildProfilesP90(t *testing.T) {
	profiles := BuildProfiles([]HistorySample{{Prompt: 1, Generated: 1}, {Prompt: 2, Generated: 2}, {Prompt: 3, Generated: 3}, {Prompt: 4, Generated: 4}, {Prompt: 5, Generated: 5}}, "")
	if profiles[1].Stats.P90Prompt != 5 || profiles[1].Stats.P90Generated != 5 {
		t.Fatalf("stats = %+v", profiles[1].Stats)
	}
}

func TestScreenKeepsGenerationEffectBesideNoisyPrompt(t *testing.T) {
	// Prompt tok/s is noisy in absolute terms (±40); a 5 tok/s generation
	// gain is still well beyond generation noise and must be kept.
	base := []Run{{PromptTokS: 2000, GenerationTokS: 50}, {PromptTokS: 2040, GenerationTokS: 50.2}, {PromptTokS: 1960, GenerationTokS: 49.8}}
	got := Screen([]ScreenObservation{{Knob: KnobKV, Baseline: base, Values: map[string][]Run{"q8_0": {{PromptTokS: 2000, GenerationTokS: 55}, {PromptTokS: 2010, GenerationTokS: 55}, {PromptTokS: 1990, GenerationTokS: 55}}}}})
	if got[0].Dropped {
		t.Fatalf("generation effect was dropped: %+v", got[0])
	}
}

func TestProfileTokSWeightsByShape(t *testing.T) {
	fastPrompt := Score{PromptTokS: 2000, GenerationTokS: 40}
	fastGen := Score{PromptTokS: 1000, GenerationTokS: 50}
	agent := WorkloadProfile{Prompt: 4000, Generated: 100, Slots: 1}
	chat := WorkloadProfile{Prompt: 200, Generated: 400, Slots: 1}
	if ProfileTokS(fastPrompt, agent) <= ProfileTokS(fastGen, agent) {
		t.Fatal("agent profile should prefer faster prompt processing")
	}
	if ProfileTokS(fastGen, chat) <= ProfileTokS(fastPrompt, chat) {
		t.Fatal("chat profile should prefer faster generation")
	}
	if ProfileTokS(Score{}, chat) != 0 {
		t.Fatal("an empty score must not win")
	}
}

func TestBuildLongPromptStaysUnderTarget(t *testing.T) {
	for _, tokens := range []int{0, 512, 32768} {
		// The repeated sentence is at most 18 tokens with common tokenizers,
		// plus about 15 for the closing question.
		if got := strings.Count(BuildLongPrompt(tokens), "context probe.")*18 + 15; tokens >= 512 && got > tokens {
			t.Errorf("BuildLongPrompt(%d) is up to %d tokens", tokens, got)
		}
	}
}

func TestParseKLDOutputTable(t *testing.T) {
	cases := []struct {
		name string
		text string
		want KLDMeasurement
	}{
		{"percent", "mean KLD: 0.0125\nSame top p: 97.5%", KLDMeasurement{MeanKLD: 0.0125, Top1Percent: 97.5}},
		{"fraction", "MEAN KLD = 0.005\nsame top p = 0.985", KLDMeasurement{MeanKLD: 0.005, Top1Percent: 98.5}},
		// The layout llama-perplexity prints, with ± error bars.
		{"llama-perplexity", "====== KL divergence statistics ======\nMean    KLD:   0.002108 ±   0.000026\nMaximum KLD:   1.234567\n====== Token probability statistics ======\nSame top p: 98.412 ± 0.067 %\n", KLDMeasurement{MeanKLD: 0.002108, Top1Percent: 98.412}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseKLDOutput(tc.text)
			if err != nil || got != tc.want {
				t.Fatalf("measurement=%+v err=%v want=%+v", got, err, tc.want)
			}
		})
	}
}

func TestKLDPassRule(t *testing.T) {
	cases := []struct {
		name string
		in   KLDMeasurement
		want bool
	}{
		{"pass", KLDMeasurement{MeanKLD: 0.02, Top1Percent: 95}, true},
		{"kld too high", KLDMeasurement{MeanKLD: 0.0201, Top1Percent: 99}, false},
		{"agreement too low", KLDMeasurement{MeanKLD: 0.001, Top1Percent: 94.9}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := KLDPass(tc.in); got != tc.want {
				t.Fatalf("pass=%v want %v", got, tc.want)
			}
		})
	}
}

func TestNeedlePromptAndReply(t *testing.T) {
	for _, tc := range []struct {
		name  string
		depth float64
	}{
		{"early", 0.10}, {"middle", 0.50}, {"late", 0.90},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prompt := BuildNeedlePrompt(1000, "qztrpa", tc.depth)
			needleAt := strings.Index(prompt, "Remember this code word: qztrpa.")
			if needleAt < 0 || !strings.HasSuffix(prompt, "Answer with the code word only.") {
				t.Fatalf("prompt does not contain the tested needle: %q", prompt)
			}
			if tc.depth < 0.25 && needleAt > len(prompt)/3 || tc.depth > 0.75 && needleAt < len(prompt)/2 {
				t.Fatalf("needle was not placed near depth %.2f: byte %d of %d", tc.depth, needleAt, len(prompt))
			}
		})
	}
	for _, tc := range []struct {
		name  string
		reply string
		want  bool
	}{
		{"matching", "The answer is QZTRPA.", true},
		{"missing", "I do not know.", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := CheckNeedleReply(tc.reply, "qztrpa"); got != tc.want {
				t.Fatalf("match=%v want %v", got, tc.want)
			}
		})
	}
}

func TestSlowdownRuleTable(t *testing.T) {
	cases := []struct {
		name string
		in   []float64
		want bool
	}{
		{"stable", []float64{100, 102, 98, 100, 101, 99}, false},
		{"hot", []float64{100, 100, 100, 80, 85, 80}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := SlowdownFails(tc.in); got != tc.want {
				t.Fatalf("slowdown=%v want %v", got, tc.want)
			}
		})
	}
}

func TestPredictionErrorPercent(t *testing.T) {
	for _, tc := range []struct {
		name, want     string
		pred, measured float64
		value          float64
	}{
		{"gain", "20", 10, 12, 20},
		{"zero prediction", "0", 0, 12, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := PredictionErrorPercent(tc.pred, tc.measured); got != tc.value {
				t.Fatalf("prediction error=%v want %s", got, tc.want)
			}
		})
	}
}

func TestRenderCacheRAM(t *testing.T) {
	for _, tc := range []struct {
		name      string
		candidate Candidate
		supports  map[string]bool
		want      string
	}{
		{"supported", Candidate{CacheRAM: 2048, MainGPU: -1}, map[string]bool{"--cache-ram": true}, "--cache-ram 2048"},
		{"unsupported", Candidate{CacheRAM: 2048, MainGPU: -1}, map[string]bool{"--threads": true}, ""},
		{"explicit zero", Candidate{CacheRAMSet: true, MainGPU: -1}, map[string]bool{"--cache-ram": true}, "--cache-ram 0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := strings.Join(RenderSupported(tc.candidate, tc.supports), " "); got != tc.want {
				t.Fatalf("render=%q want %q", got, tc.want)
			}
		})
	}
}
