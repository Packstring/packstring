package main

import (
	"testing"
	"time"

	"github.com/packstring/packstring/internal/diagnose"
)

// An unload marks the model as stopped on purpose; that mustn't hide a crash
// of the next run after it's loaded again.
func TestWatchExitsUnloadThenReloadThenCrash(t *testing.T) {
	s := &LanesService{loadErr: map[string]string{}, loading: map[string]bool{},
		diag: map[string]diagnose.Diagnosis{}, ready: map[string]time.Time{}, stopping: map[string]time.Time{}}

	// watchExits must be called with s.mu held; the calibration goroutine
	// it starts reads s.ready under the same lock.
	watch := func(state map[string]string) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.watchExits(state)
	}
	watch(map[string]string{"m": "ready"})
	s.expectStop("m") // Unload
	watch(map[string]string{"m": "stopped"})
	if _, ok := s.ready["m"]; ok {
		t.Fatal("still tracked as ready after unload")
	}
	watch(map[string]string{"m": "ready"}) // loaded again
	if _, ok := s.stopping["m"]; ok {
		t.Error("the old unload mark survived the new run")
	}
	// A diagnosis that finishes after the model is loading again is stale.
	s.loading["m"] = true
	s.diagnoseFailure("m", time.Now().Add(-time.Minute), "old failure", false)
	if _, ok := s.diag["m"]; ok {
		t.Error("stale diagnosis stored while the model is loading again")
	}
	s.loading["m"] = false
	// One for a failure older than the model's current ready run is stale too.
	s.diagnoseFailure("m", time.Now().Add(-time.Hour), "old failure", false)
	if _, ok := s.diag["m"]; ok {
		t.Error("stale diagnosis stored for a model that's been ready since")
	}

	// llama-swap down: tracking starts over instead of flagging everything.
	watch(nil)
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.ready) != 0 {
		t.Error("ready not cleared when llama-swap is down")
	}
}
