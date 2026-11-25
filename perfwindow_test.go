package main

import (
	"testing"
	"time"

	"github.com/packstring/packstring/internal/perf"
)

func TestWindowCountsRunningRequests(t *testing.T) {
	now := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	rows := []perf.Record{
		{PromptTokens: 100, PromptMS: 100, GeneratedTokens: 400, GenerationMS: 10000, ArrivedAt: now.Add(-30 * time.Second)}, // 40 tok/s
		{PromptTokens: 100, PromptMS: 100, GeneratedTokens: 500, GenerationMS: 10000, ArrivedAt: now.Add(-5 * time.Minute)},  // outside 1 min
	}
	live := []PerfLive{{Slot: 0, Task: 7, Generated: 2653, TokensPerSecond: 44.1, AverageTokensPerSecond: 44}}

	w := window(rows, live, now, time.Minute)
	if w.Requests != 2 || w.Running != 1 {
		t.Fatalf("requests=%d running=%d, want 2 and 1", w.Requests, w.Running)
	}
	if w.GenerationAverageTokensPerSecond != 42 {
		t.Fatalf("generation avg = %v, want 42 (40 finished, 44 running)", w.GenerationAverageTokensPerSecond)
	}
	if w.PromptAverageTokensPerSecond != 1000 {
		t.Fatalf("prompt avg = %v, want 1000 from the finished request only", w.PromptAverageTokensPerSecond)
	}

	// With nothing running and nothing finished in the last minute, it's empty.
	if w := window(rows[1:], nil, now, time.Minute); w.Requests != 0 || w.Running != 0 {
		t.Fatalf("empty window = %+v", w)
	}
}
