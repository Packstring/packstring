package main

import (
	"os"
	"path/filepath"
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

// Large numbers must survive the rewrite exactly, not as float64.
func TestWithoutHFUserKeepsNumbers(t *testing.T) {
	out := string(withoutHFUser([]byte(`{"hfUser":"someone","big":12345678901234567890}`)))
	if !strings.Contains(out, "12345678901234567890") {
		t.Errorf("number changed: %s", out)
	}
}

func TestReadTail(t *testing.T) {
	p := filepath.Join(t.TempDir(), "log.jsonl")
	if err := os.WriteFile(p, []byte("0123456789"), 0o644); err != nil {
		t.Fatal(err)
	}
	for max, want := range map[int]string{4: "6789", 10: "0123456789", 50: "0123456789"} {
		b, err := readTail(p, max)
		if err != nil || string(b) != want {
			t.Errorf("readTail(%d) = %q, %v; want %q", max, b, err, want)
		}
	}
}
