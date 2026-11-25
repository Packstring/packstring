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

func TestParseProgress(t *testing.T) {
	at := time.Date(2026, 11, 25, 8, 38, 41, 0, time.UTC)
	// Real line from this machine's log (Inkling-2-Mini on ROCm, 2026-11-25).
	line := "4.18.552.207 I slot print_timing: id  0 | task 571 | n_gen =   2653, tg =  44.00 t/s, tg_3s =  44.11 t/s"
	got, ok := ParseProgress(line, "m", at)
	if !ok || got.Slot != 0 || got.Task != 571 || got.Generated != 2653 || got.AverageTokensPerSecond != 44.00 || got.TokensPerSecond != 44.11 || !got.SeenAt.Equal(at) {
		t.Fatalf("ParseProgress = %+v, %v", got, ok)
	}
	if _, ok := ParseLine(line, "m", at); ok {
		t.Fatal("a progress line parsed as a completed timing line")
	}
	if _, ok := ParseProgress("0.06.597.249 I slot print_timing: id 0 | task 0 | eval time = 156.43 ms / 20 tokens", "m", at); ok {
		t.Fatal("a completed timing line parsed as progress")
	}
}

func TestParserLive(t *testing.T) {
	at := time.Date(2026, 11, 25, 8, 0, 0, 0, time.UTC)
	p := NewParser()
	p.Add("m", "slot print_timing: id 0 | task 9 | n_gen = 100, tg = 40.00 t/s, tg_3s = 41.00 t/s", at)
	p.Add("m", "slot print_timing: id 0 | task 9 | n_gen = 230, tg = 42.00 t/s, tg_3s = 43.50 t/s", at.Add(3*time.Second))
	live := p.Live(at.Add(4*time.Second), 6*time.Second)
	if len(live) != 1 || live[0].Generated != 230 || live[0].TokensPerSecond != 43.5 {
		t.Fatalf("live = %+v", live)
	}
	// Silent for too long (cancelled or crashed): ages out.
	if live := p.Live(at.Add(10*time.Second), 6*time.Second); len(live) != 0 {
		t.Fatalf("stale progress kept: %+v", live)
	}
	// Finishing removes it at once.
	p.Add("m", "slot print_timing: id 0 | task 10 | n_gen = 5, tg = 40.00 t/s, tg_3s = 40.00 t/s", at)
	if _, ok := p.Add("m", "slot print_timing: id 0 | task 10 | eval time = 125.00 ms / 5 tokens", at.Add(time.Second)); !ok {
		t.Fatal("final line didn't complete the request")
	}
	if live := p.Live(at.Add(time.Second), 6*time.Second); len(live) != 0 {
		t.Fatalf("finished request still live: %+v", live)
	}
}

func TestProgressAnchoredAndOneTaskPerSlot(t *testing.T) {
	at := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	if _, ok := ParseProgress(`user said "slot print_timing: id 0 | task 1 | n_gen = 5, tg = 1.00 t/s, tg_3s = 1.00 t/s"`, "m", at); ok {
		t.Fatal("progress matched inside other text")
	}
	p := NewParser()
	p.Add("m", "slot print_timing: id 0 | task 1 | n_gen = 50, tg = 40.00 t/s, tg_3s = 40.00 t/s", at)
	// Task 1 was cancelled (no final line); task 2 now reports on the same slot.
	p.Add("m", "slot print_timing: id 0 | task 2 | n_gen = 10, tg = 41.00 t/s, tg_3s = 41.00 t/s", at.Add(time.Second))
	live := p.Live(at.Add(2*time.Second), 7*time.Second)
	if len(live) != 1 || live[0].Task != 2 {
		t.Fatalf("live = %+v, want only task 2", live)
	}
}
