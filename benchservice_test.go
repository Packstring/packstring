package main

import (
	"testing"

	"github.com/packstring/packstring/internal/bench"
)

func TestBuildIdentityUsesBuildFolder(t *testing.T) {
	path := `C:\Users\alice\AppData\Local\Packstring\builds\b12631-rocm-10.0\llama-server.exe`
	gotTag, gotFlavor := buildIdentity(path, "b12631")
	if gotTag != "b12631" || gotFlavor != "rocm-10.0" {
		t.Fatalf("buildIdentity() = %q, %q; want b12631, rocm-10.0", gotTag, gotFlavor)
	}

	gotTag, gotFlavor = buildIdentity(path, "")
	if gotTag != "b12631" || gotFlavor != "rocm-10.0" {
		t.Fatalf("buildIdentity without version = %q, %q; want b12631, rocm-10.0", gotTag, gotFlavor)
	}
}

func TestSweepRunnableKeepsOnlySafeRectangle(t *testing.T) {
	original := bench.SweepSettings{Prompt: 1, Generation: 1, Repetitions: 1, Batch: []int{512, 1024}, Threads: []int{8, 16}}
	var candidates []BenchSweepCandidate
	for _, batch := range original.Batch {
		for _, threads := range original.Threads {
			candidates = append(candidates, BenchSweepCandidate{Settings: bench.Settings{Batch: batch, Threads: threads}, Fits: !(batch == 1024 && threads == 16)})
		}
	}
	runnable, count := sweepRunnable(original, candidates)
	if count != 2 || len(runnable.Batch) != 1 && len(runnable.Threads) != 1 {
		t.Fatalf("runnable = %+v, count=%d; want one dimension reduced and two combinations", runnable, count)
	}
	for _, candidate := range candidates {
		if candidate.Selected && !candidate.Fits {
			t.Fatalf("unsafe candidate selected: %+v", candidate)
		}
	}
}

func TestMarkPossiblySpilled(t *testing.T) {
	records := []bench.Record{
		{Settings: bench.Settings{Batch: 512, Threads: 8}, GenerationTokS: 50},
		{Settings: bench.Settings{Batch: 512, Threads: 16}, GenerationTokS: 48},
		{Settings: bench.Settings{Batch: 1024, Threads: 8}, GenerationTokS: 8},
		{Settings: bench.Settings{Batch: 1024, Threads: 16}, GenerationTokS: 46},
	}
	markPossiblySpilled(records)
	if !records[2].PossiblySpilled {
		t.Fatal("slow result should be marked possibly spilled")
	}
	if records[0].PossiblySpilled || records[1].PossiblySpilled || records[3].PossiblySpilled {
		t.Fatalf("fast neighbouring results were marked: %+v", records)
	}
}
