package main

import "testing"

func TestNormalizeVersion(t *testing.T) {
	for input, want := range map[string]string{
		"274":     "v274",
		"v274":    "v274",
		"V274":    "v274",
		" vv274 ": "v274",
		"":        "",
		"  ":      "",
	} {
		if got := normalizeVersion(input); got != want {
			t.Errorf("normalizeVersion(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestVersionWarning(t *testing.T) {
	for v, warn := range map[string]bool{
		"v274": false, "274": false, "275.1": false, "274-rc1": false, "v274-g3a2b1c": false,
		"273": true, "v200-rc1": true, "": false, "unknown": false,
	} {
		if got := versionWarning(v) != ""; got != warn {
			t.Errorf("versionWarning(%q) warns = %v, want %v", v, got, warn)
		}
	}
}
