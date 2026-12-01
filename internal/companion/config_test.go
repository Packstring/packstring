package companion

import "testing"

func TestEmitSelectorsGoldenFitAndSpillover(t *testing.T) {
	placements := []Placement{
		{ModelID: "lane-a", ModelFile: `C:\models\same.gguf`, LocalTarget: "lane-a", PeerTargets: []string{"desk/same"}},
		{ModelID: "lane-b", ModelFile: `c:\models\same.gguf`, LocalTarget: "lane-b"},
	}
	got := EmitSelectors(Selectors(placements))
	want := `selectors:
  "packstring-fit-lane-a":
    strategy: "fit"
    targets:
      - "lane-a"
      - "lane-b"
    name: "lane-a"
  "packstring-spillover-lane-a":
    strategy: "spillover"
    targets:
      - "lane-a"
      - "desk/same"
    settings:
      spillover: 4
    name: "lane-a"
`
	if got != want {
		t.Fatalf("selector fragment:\n%s\nwant:\n%s", got, want)
	}
}

func TestSelectorsSkipSingleTargetsAndKeepFitLocal(t *testing.T) {
	got := Selectors([]Placement{{ModelID: "one", ModelFile: "one.gguf", LocalTarget: "one", PeerTargets: []string{"peer/one"}}})
	if len(got) != 1 || got[0].Strategy != "spillover" || len(got[0].Targets) != 2 {
		t.Fatalf("selectors = %+v", got)
	}
	for _, selector := range got {
		if selector.Strategy == "fit" {
			t.Fatalf("fit selector unexpectedly included a peer: %+v", selector)
		}
	}
}

func TestSupportsVersion(t *testing.T) {
	for version, want := range map[string]bool{"v274": true, "276.1": true, "v272-rc": false, "": false} {
		if got := Supports(version, 273); got != want {
			t.Errorf("Supports(%q) = %v, want %v", version, got, want)
		}
	}
}

func TestSelectorsGroupFilesWrittenWithEitherSlash(t *testing.T) {
	got := Selectors([]Placement{
		{ModelID: "a", ModelFile: `C:\Models\Llama.gguf`},
		{ModelID: "b", ModelFile: "c:/models/llama.gguf"},
	})
	if len(got) != 1 || got[0].Strategy != "fit" || len(got[0].Targets) != 2 {
		t.Fatalf("selectors = %+v, want one fit selector over a and b", got)
	}
}
