package main

import (
	"testing"
	"time"

	"github.com/packstring/packstring/internal/history"
)

func TestHistoryLinksRequestToLoad(t *testing.T) {
	now := time.Date(2026, 11, 25, 19, 11, 10, 0, time.UTC)
	store := history.NewStore(t.TempDir())
	t.Cleanup(func() { _ = store.Close() }) // Windows can't remove an open file
	s := &HistoryService{store: store, records: map[string]history.Activity{}, lastStates: map[string]string{}}
	// The load event can arrive just after the request starts: the request is
	// what caused llama-swap to begin loading this model.
	s.addTransition(history.Transition{RunID: "run", ID: "model", Name: "Model", State: "starting", At: now.Add(-2 * time.Second)})
	s.addTransition(history.Transition{RunID: "run", ID: "model", Name: "Model", State: "ready", At: now.Add(-1 * time.Second)})
	s.addActivity("run", history.Activity{ID: 1, Timestamp: now, Model: "model", DurationMS: 10000, ResponseStatus: 200})
	page := s.Get(HistoryFilter{Limit: 10})
	if len(page.Records) != 1 || page.Records[0].CausedLoad == nil {
		t.Fatalf("records = %+v", page.Records)
	}
	if page.Records[0].CausedLoad.DurationMS != 1000 {
		t.Fatalf("load = %+v", page.Records[0].CausedLoad)
	}
}

func TestHistoryRunKeyingAcrossRestart(t *testing.T) {
	store := history.NewStore(t.TempDir())
	t.Cleanup(func() { _ = store.Close() })
	s := &HistoryService{store: store, records: map[string]history.Activity{}, lastStates: map[string]string{}}
	// llama-swap restarted: ids start from 1 again.
	if !s.addActivity("run-a", history.Activity{ID: 1, Model: "m"}) || !s.addActivity("run-b", history.Activity{ID: 1, Model: "m"}) {
		t.Fatal("a new run's id 1 was treated as a duplicate")
	}
	if s.addActivity("run-b", history.Activity{ID: 1, Model: "m"}) {
		t.Fatal("refetching the same row stored it twice")
	}
	if n := len(s.Get(HistoryFilter{Limit: 10}).Records); n != 2 {
		t.Fatalf("records = %d, want 2", n)
	}
}

func TestLANKeyLabelFromGatewayLog(t *testing.T) {
	// Real llama-swap v274 src for a request through the gateway: "xff:<ip>",
	// with the finish time rounded down to the second.
	finished := time.Date(2026, 11, 25, 23, 43, 42, 0, time.Local)
	lan := &LANService{}
	lan.hits.add(lanHit{ip: "192.168.1.50", label: "laptop", at: finished.Add(400 * time.Millisecond)})
	lan.hits.add(lanHit{ip: "192.168.1.51", label: "phone", at: finished})
	if got := lan.KeyLabelFor("xff:192.168.1.50", finished); got != "laptop" {
		t.Fatalf("label = %q, want laptop", got)
	}
	if got := lan.KeyLabelFor("ip:127.0.0.1", finished); got != "" {
		t.Fatalf("local request labelled %q", got)
	}
	if got := lan.KeyLabelFor("xff:192.168.1.50", finished.Add(time.Minute)); got != "" {
		t.Fatalf("stale hit matched: %q", got)
	}
	store := history.NewStore(t.TempDir())
	t.Cleanup(func() { _ = store.Close() })
	s := &HistoryService{store: store, records: map[string]history.Activity{}, lastStates: map[string]string{}, keyLabel: lan.KeyLabelFor}
	// A client-set session header in metadata must not become the label.
	s.addActivity("run", history.Activity{ID: 6, Src: "xff:192.168.1.51", Timestamp: finished, Metadata: map[string]any{"x-session-id": "spoofed"}})
	if r := s.Get(HistoryFilter{Limit: 1}).Records; len(r) != 1 || r[0].ClientLabel != "phone" {
		t.Fatalf("records = %+v", r)
	}
}
