package perf

import (
	"testing"
	"time"
)

func TestParseLine(t *testing.T) {
	at := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name   string
		line   string
		kind   Kind
		slot   int
		task   int
		tokens int
		ms     float64
	}{
		{"prompt", "0.06.597.243 I slot print_timing: id  0 | task 0 | prompt eval time =      43.13 ms /    12 tokens (    3.59 ms per token,   278.25 tokens per second)", Prompt, 0, 0, 12, 43.13},
		{"generation with uneven spacing", " 0.06.597.249 I slot  print_timing: id 7 | task   12 |   eval time = 156.43 ms / 20 tokens", Generation, 7, 12, 20, 156.43},
		// Real line from this machine's log (decider-nv, 2026-11-23).
		{"real generation line", "0.06.597.249 I slot print_timing: id  0 | task 0 |        eval time =     156.43 ms /    20 tokens (    8.23 ms per token,   121.46 tokens per second)", Generation, 0, 0, 20, 156.43},
		{"no timestamp prefix", "slot print_timing: id  1 | task 33 | prompt eval time =     512.00 ms /  1024 tokens (    0.50 ms per token,  2000.00 tokens per second)", Prompt, 1, 33, 1024, 512},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := ParseLine(tc.line, "model-a", at)
			if !ok || got.Model != "model-a" || got.Slot != tc.slot || got.Task != tc.task || got.Kind != tc.kind || got.Tokens != tc.tokens || got.Milliseconds != tc.ms || !got.ArrivedAt.Equal(at) {
				t.Fatalf("ParseLine = %+v, %v", got, ok)
			}
		})
	}
}

func TestParseLineIgnoresOtherLines(t *testing.T) {
	for _, line := range []string{
		"0.06.397.623 I slot select: id 0 | task -1 | selected slot by LRU",
		"0.06.597.250 I slot print_timing: id 0 | task 0 | total time = 199.56 ms / 32 tokens",
		"not a llama-server line",
	} {
		if _, ok := ParseLine(line, "m", time.Now()); ok {
			t.Errorf("ParseLine accepted %q", line)
		}
	}
}

func TestParserJoinsRequest(t *testing.T) {
	at := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	p := NewParser()
	if _, ok := p.Add("m", "0.06.597.243 I slot print_timing: id 0 | task 2 | prompt eval time = 43.13 ms / 12 tokens", at); ok {
		t.Fatal("prompt line completed a request")
	}
	got, ok := p.Add("m", "0.06.597.249 I slot print_timing: id 0 | task 2 | eval time = 156.43 ms / 20 tokens", at.Add(time.Millisecond))
	if !ok || got.Model != "m" || got.Slot != 0 || got.Task != 2 || got.PromptTokens != 12 || got.PromptMS != 43.13 || got.GeneratedTokens != 20 || got.GenerationMS != 156.43 {
		t.Fatalf("joined record = %+v, %v", got, ok)
	}
}
