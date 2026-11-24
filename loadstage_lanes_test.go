package main

import (
	"testing"
	"time"

	"github.com/packstring/packstring/internal/loadstage"
)

// A finished load keeps its tracker while /running still says "starting"
// (no jump back to the first step), and loses it once the load is over.
func TestLoadInfoKeepsThenDropsTrackers(t *testing.T) {
	t0 := time.Now()
	tr := loadstage.New(t0)
	tr.Observe("init: llama threadpool init, n_threads = 16", t0.Add(time.Second))
	s := &LanesService{loadErr: map[string]string{}, loading: map[string]bool{},
		stages: map[string]*loadstage.Tracker{"a": tr, "gone": loadstage.New(t0)}}

	info := s.loadInfo(map[string]string{"a": "starting"})
	if info["a"].stage != string(loadstage.WarmingUp) {
		t.Errorf("stage = %q, want warming-up", info["a"].stage)
	}
	if _, ok := s.stages["gone"]; ok {
		t.Error("tracker for a model that isn't loading was kept")
	}

	s.loadInfo(map[string]string{"a": "ready"})
	if len(s.stages) != 0 {
		t.Errorf("stages = %v, want none once ready", s.stages)
	}
}
