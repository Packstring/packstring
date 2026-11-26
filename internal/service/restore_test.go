package service

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestPlanRestorePreservesOrderAndSkipsUnknown(t *testing.T) {
	plan := PlanRestore(RestorePlanInput{
		Remembered:        []string{"second", "gone", "first", "second"},
		Configured:        map[string]bool{"first": true, "second": true},
		RestoreLastModels: true,
		UnexpectedExit:    true,
		Now:               time.Unix(100, 0),
	})
	if !plan.Allowed || !reflect.DeepEqual(plan.IDs, []string{"second", "first"}) || !reflect.DeepEqual(plan.Skipped, []string{"gone"}) {
		t.Fatalf("unexpected plan: %#v", plan)
	}
}

func TestPlanRestoreColdStartSettingAndCrashLoop(t *testing.T) {
	now := time.Unix(1000, 0)
	base := RestorePlanInput{
		Remembered:        []string{"model"},
		Configured:        map[string]bool{"model": true},
		RestoreLastModels: true,
		ColdStart:         true,
		Now:               now,
		CrashLimit:        3,
		CrashWindow:       10 * time.Minute,
	}
	if plan := PlanRestore(base); !plan.Allowed {
		t.Fatalf("cold start should restore: %#v", plan)
	}
	base.RestoreLastModels = false
	if plan := PlanRestore(base); plan.Allowed || plan.Reason == "" {
		t.Fatalf("disabled cold start should not restore: %#v", plan)
	}
	base.RestoreLastModels = true
	base.CrashTimes = []time.Time{now.Add(-9 * time.Minute), now.Add(-time.Minute), now}
	if plan := PlanRestore(base); plan.Allowed || plan.Reason == "" {
		t.Fatalf("crash loop should block restore: %#v", plan)
	}
	base.CrashTimes = []time.Time{now.Add(-11 * time.Minute), now.Add(-time.Minute)}
	if plan := PlanRestore(base); !plan.Allowed {
		t.Fatalf("old crash should fall out of window: %#v", plan)
	}
}

func TestRememberedModelsAtomicRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "running.json")
	want := []string{"a", "b", "a"}
	if err := SaveRememberedModels(path, want); err != nil {
		t.Fatal(err)
	}
	got, err := LoadRememberedModels(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Fatalf("models = %#v", got)
	}
	if _, err := os.Stat(path + ".tmp"); !os.IsNotExist(err) {
		t.Fatalf("temporary file remains: %v", err)
	}
	if err := SaveRememberedModels(path, nil); err != nil {
		t.Fatal(err)
	}
	got, err = LoadRememberedModels(path)
	if err != nil || len(got) != 0 {
		t.Fatalf("empty round trip = %#v, %v", got, err)
	}
}
