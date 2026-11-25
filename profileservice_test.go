package main

import (
	"reflect"
	"testing"
)

func TestPreviewProfilePlansSwitchAndVRAMAfterUnload(t *testing.T) {
	fits := map[string]ProfileFit{
		"old":    {Needs: []ProfileGPUFit{{GPU: 0, NeedMiB: 700, FreeMiB: 100, PoolMiB: 2000, Known: true}}},
		"coder":  {Needs: []ProfileGPUFit{{GPU: 0, NeedMiB: 400, FreeMiB: 100, PoolMiB: 2000, Known: true}}},
		"review": {Needs: []ProfileGPUFit{{GPU: 1, NeedMiB: 500, FreeMiB: 600, PoolMiB: 2000, Known: true}}},
	}
	got := PreviewProfile(Profile{Name: "Development", ModelIDs: []string{"coder", "review"}},
		[]string{"old", "coder"}, []BusyModel{{ID: "old", Name: "Old", Requests: 2}}, fits)
	if !reflect.DeepEqual(got.Unload, []string{"old"}) || !reflect.DeepEqual(got.Keep, []string{"coder"}) || !reflect.DeepEqual(got.Load, []string{"review"}) {
		t.Fatalf("switch lists = unload %v keep %v load %v", got.Unload, got.Keep, got.Load)
	}
	if len(got.Busy) != 1 || got.Busy[0].ID != "old" {
		t.Fatalf("busy = %+v", got.Busy)
	}
	if len(got.Problems) != 0 {
		t.Fatalf("problems = %v", got.Problems)
	}
	if len(got.GPUs) != 2 || got.GPUs[0].GPU != 0 || got.GPUs[0].NeedMiB != 0 || got.GPUs[0].TargetMiB != 400 || got.GPUs[0].AvailableMiB != 800 || !got.GPUs[0].Fits {
		// coder is kept (already loaded), so nothing new has to fit on GPU 0.
		t.Fatalf("GPU 0 plan = %+v", got.GPUs)
	}
	if got.GPUs[1].NeedMiB != 500 || got.GPUs[1].AvailableMiB != 600 || !got.GPUs[1].Fits {
		t.Fatalf("GPU 1 plan = %+v", got.GPUs[1])
	}
}

func TestPreviewProfileReportsMissingFit(t *testing.T) {
	got := PreviewProfile(Profile{Name: "Research", ModelIDs: []string{"large"}}, nil, nil, nil)
	if !reflect.DeepEqual(got.Load, []string{"large"}) || len(got.Problems) != 1 {
		t.Fatalf("preview = %+v", got)
	}
}

func TestPreviewProfileKeepsLoadedTargetWithoutVRAMRecount(t *testing.T) {
	got := PreviewProfile(Profile{Name: "Background", ModelIDs: []string{"small"}}, []string{"small"}, nil, map[string]ProfileFit{
		"small": {Needs: []ProfileGPUFit{{GPU: 0, NeedMiB: 900, FreeMiB: 50, Known: true}}},
	})
	if len(got.Keep) != 1 || len(got.Load) != 0 || len(got.Problems) != 0 {
		t.Fatalf("preview = %+v", got)
	}
}
