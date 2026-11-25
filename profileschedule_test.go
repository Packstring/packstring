package main

import (
	"testing"
	"time"
)

func TestEvaluateProfileScheduleOvernightAndNextChange(t *testing.T) {
	loc := time.FixedZone("local", 2*60*60)
	entries := []ProfileScheduleEntry{
		{ProfileName: "Day", Days: []int{1, 2, 3, 4, 5}, StartTime: "07:00", Enabled: true},
		{ProfileName: "Night", Days: []int{1, 2, 3, 4, 5}, StartTime: "22:00", Enabled: true},
	}

	got := evaluateProfileSchedule(entries, time.Date(2026, time.November, 24, 1, 0, 0, 0, loc)) // Tuesday
	if got.ProfileName != "Night" || got.Start != time.Date(2026, time.November, 23, 22, 0, 0, 0, loc) {
		t.Fatalf("overnight decision = %+v", got)
	}
	wantNext := time.Date(2026, time.November, 24, 7, 0, 0, 0, loc)
	if got.NextProfile != "Day" || !got.NextChange.Equal(wantNext) {
		t.Fatalf("overnight next change = %q at %v, want Day at %v", got.NextProfile, got.NextChange, wantNext)
	}

	got = evaluateProfileSchedule(entries, time.Date(2026, time.November, 24, 7, 0, 0, 0, loc))
	if got.ProfileName != "Day" || got.NextProfile != "Night" || !got.NextChange.Equal(time.Date(2026, time.November, 24, 22, 0, 0, 0, loc)) {
		t.Fatalf("exact day boundary decision = %+v", got)
	}

	got = evaluateProfileSchedule(entries, time.Date(2026, time.November, 28, 1, 0, 0, 0, loc)) // Saturday
	wantNext = time.Date(2026, time.November, 30, 7, 0, 0, 0, loc)
	if got.ProfileName != "Night" || got.NextProfile != "Day" || !got.NextChange.Equal(wantNext) {
		t.Fatalf("weekend boundary decision = %+v, want Night then Day at %v", got, wantNext)
	}
}

func TestEvaluateProfileScheduleLatestStartingWins(t *testing.T) {
	loc := time.UTC
	entries := []ProfileScheduleEntry{
		{ProfileName: "Early", Days: []int{1}, StartTime: "08:00", Enabled: true},
		{ProfileName: "Late", Days: []int{1}, StartTime: "10:00", Enabled: true},
	}

	got := evaluateProfileSchedule(entries, time.Date(2026, time.November, 23, 11, 0, 0, 0, loc))
	if got.ProfileName != "Late" {
		t.Fatalf("latest starting profile = %q, want Late", got.ProfileName)
	}
	if got.NextProfile != "Early" || !got.NextChange.Equal(time.Date(2026, time.November, 30, 8, 0, 0, 0, loc)) {
		t.Fatalf("next weekly change = %+v", got)
	}
}

func TestProfileSwitchSafe(t *testing.T) {
	base := ProfilePreview{GPUs: []ProfileGPUPlan{{GPU: 0, Known: true, Fits: true}}}
	if ok, reason := profileSwitchSafe(base); !ok || reason != "" {
		t.Fatalf("safe preview = %v, %q", ok, reason)
	}

	busy := base
	busy.Busy = []BusyModel{{ID: "inkling", Name: "Inkling", Requests: 1}}
	if ok, reason := profileSwitchSafe(busy); ok || reason != "Inkling is busy" {
		t.Fatalf("busy preview = %v, %q", ok, reason)
	}

	unknown := base
	unknown.BusyUnknown = []string{"inkling"}
	if ok, reason := profileSwitchSafe(unknown); ok || reason != "inkling's requests couldn't be checked" {
		t.Fatalf("unknown preview = %v, %q", ok, reason)
	}

	fit := base
	fit.Problems = []string{"large: GPU 0 has no room"}
	if ok, reason := profileSwitchSafe(fit); ok || reason != fit.Problems[0] {
		t.Fatalf("problem preview = %v, %q", ok, reason)
	}

	badGPU := base
	badGPU.GPUs[0].Fits = false
	if ok, reason := profileSwitchSafe(badGPU); ok || reason == "" {
		t.Fatalf("fit preview = %v, %q", ok, reason)
	}
}
