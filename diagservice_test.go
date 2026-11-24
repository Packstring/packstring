package main

import (
	"strings"
	"testing"
)

func TestWithoutHFUser(t *testing.T) {
	in := []byte(`{"modelDirs":["D:\\models"],"hfUser":"someone","zoom":0.8}`)
	out := string(withoutHFUser(in))
	if strings.Contains(out, "someone") || !strings.Contains(out, `"hfUser": "<redacted>"`) {
		t.Errorf("hfUser not redacted: %s", out)
	}
	if !strings.Contains(out, `D:\\models`) || !strings.Contains(out, "0.8") {
		t.Errorf("other settings lost: %s", out)
	}
	for _, keep := range []string{`{"hfUser":""}`, `not json`, ``} {
		if got := string(withoutHFUser([]byte(keep))); got != keep {
			t.Errorf("withoutHFUser(%q) = %q, want it unchanged", keep, got)
		}
	}
}
