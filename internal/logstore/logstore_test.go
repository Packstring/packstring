package logstore

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func fixedClock(t *time.Time) func() time.Time { return func() time.Time { return *t } }

func TestAddQueryAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 11, 23, 10, 0, 0, 0, time.Local)
	s := &Store{Dir: dir, now: fixedClock(&now)}
	s.Add(Entry{Source: Proxy, Text: "[INFO] llama-swap listening"})
	s.Add(Entry{Source: Upstream, Model: "decider-nv", Text: "0.01.640.208 I srv  server_run_i: model loaded"})
	s.Add(Entry{Source: Upstream, Model: "decider-nv", Text: "0.24.295.549 W srv          stop: cancel task"})
	s.Add(Entry{Source: Packstring, Model: "smol-amd", Level: Info, Text: "Moved to the 7900 XTX"})
	s.Close()

	// A new store (Packstring restarted) reads the same files.
	s2 := &Store{Dir: dir, now: fixedClock(&now)}
	all, err := s2.Query(Filter{})
	if err != nil || len(all) != 4 {
		t.Fatalf("Query all = %d entries, %v; want 4", len(all), err)
	}
	if all[0].Source != Proxy || all[3].Model != "smol-amd" {
		t.Errorf("order wrong: %+v", all)
	}
	got, _ := s2.Query(Filter{Model: "decider-nv", MinLevel: Warn})
	if len(got) != 1 || !strings.Contains(got[0].Text, "cancel task") {
		t.Errorf("model+level filter = %+v", got)
	}
	got, _ = s2.Query(Filter{Sources: []string{Packstring, Proxy}, Text: "XTX"})
	if len(got) != 1 || got[0].Model != "smol-amd" {
		t.Errorf("source+text filter = %+v", got)
	}
	got, _ = s2.Query(Filter{Limit: 2})
	if len(got) != 2 || got[1].Model != "smol-amd" {
		t.Errorf("limit keeps the newest: %+v", got)
	}
}

func TestSinceLiveTail(t *testing.T) {
	s := New(t.TempDir())
	a := s.Add(Entry{Source: Proxy, Text: "one"})
	s.Add(Entry{Source: Upstream, Model: "m", Text: "two"})
	s.Add(Entry{Source: Proxy, Text: "three"})
	got := s.Since(a.Seq, Filter{Sources: []string{Proxy}})
	if len(got) != 1 || got[0].Text != "three" {
		t.Errorf("Since = %+v", got)
	}
	if s.LastSeq() != 3 {
		t.Errorf("LastSeq = %d", s.LastSeq())
	}
	s.Close()
}

func TestRotationAndPrune(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 11, 20, 9, 0, 0, 0, time.Local)
	s := &Store{Dir: dir, MaxFileBytes: 400, MaxTotalBytes: 2000, MaxAge: 48 * time.Hour, now: fixedClock(&now)}
	line := strings.Repeat("x", 100)
	for range 6 {
		s.Add(Entry{Source: Proxy, Text: line})
	}
	if n := len(s.files()); n < 2 {
		t.Fatalf("size rotation made %d files, want 2+", n)
	}
	// Three days later the 20th is past MaxAge and goes on the next open.
	now = now.Add(72 * time.Hour)
	s.Add(Entry{Source: Proxy, Text: "new day"})
	for _, f := range s.files() {
		if strings.Contains(filepath.Base(f), "2026-11-20") {
			t.Errorf("old file kept: %s", f)
		}
	}
	// Total cap: lots of entries on one day keep the folder near the cap.
	for range 60 {
		s.Add(Entry{Source: Proxy, Text: line})
	}
	s.mu.Lock()
	s.prune()
	s.mu.Unlock()
	var total int64
	for _, f := range s.files() {
		st, _ := os.Stat(f)
		total += st.Size()
	}
	if total > 2000+400 {
		t.Errorf("folder is %d bytes, cap 2000 (+ the open file)", total)
	}
	s.Close()
}

func TestStrayFilesIgnored(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"packstring-abc.jsonl", "packstring-.jsonl", "packstring-2026-11-23-x.jsonl"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("{}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 11, 23, 10, 0, 0, 0, time.Local)
	s := &Store{Dir: dir, now: fixedClock(&now)}
	s.Add(Entry{Source: Proxy, Text: "real"}) // opens a file, which prunes
	got, err := s.Query(Filter{From: now.Add(-time.Hour)})
	if err != nil || len(got) != 1 || got[0].Text != "real" {
		t.Errorf("Query = %+v, %v", got, err)
	}
	if n := len(s.files()); n != 1 {
		t.Errorf("files() = %d, want only the real log", n)
	}
	s.Close()
}

func TestFileKeyOrder(t *testing.T) {
	a := fileKey(`x\packstring-2026-11-23.jsonl`)
	b := fileKey(`x\packstring-2026-11-23-2.jsonl`)
	c := fileKey(`x\packstring-2026-11-23-10.jsonl`)
	d := fileKey(`x\packstring-2026-11-24.jsonl`)
	if !(a < b && b < c && c < d) {
		t.Errorf("order: %q %q %q %q", a, b, c, d)
	}
}

func TestDetectLevel(t *testing.T) {
	cases := map[string]string{
		"[INFO] configuration reloaded":                             Info,
		"[WARN] metrics: no valid JSON data found":                  Warn,
		"[ERROR] <m> upstream command exited prematurely":           Error,
		"0.00.108.253 W srv  server_setup: security: no API key":    Warn,
		"0.00.111.530 I srv    load_model: loading model":           Info,
		"0.00.111.530 E srv    load_model: failed to load model":    Error,
		"ggml_backend_cuda_buffer_type_alloc_buffer: out of memory": Error,
		"llama_model_load: error loading model":                     Error,
		"loaded 291 tensors":                                        Info,
	}
	for line, want := range cases {
		if got := DetectLevel(line); got != want {
			t.Errorf("DetectLevel(%q) = %s, want %s", line, got, want)
		}
	}
}

func TestRedact(t *testing.T) {
	cases := map[string]string{
		`llama-server.exe --api-key abc123secret --port 5`: `llama-server.exe --api-key <redacted> --port 5`,
		`--api-key="quoted key"`:                           `--api-key=<redacted>`,
		`Authorization: Bearer eyJhbGciOi.x.y`:             `Authorization: Bearer <redacted>`,
		`token hf_AbCdEfGhIjKlMnOpQrStUvWx used`:           `token hf_<redacted> used`,
		`plain line`:                                       `plain line`,
	}
	for in, want := range cases {
		if got := Redact(in); got != want {
			t.Errorf("Redact(%q) = %q, want %q", in, got, want)
		}
	}
	s := New(t.TempDir())
	e := s.Add(Entry{Source: Upstream, Text: "cmd --api-key topsecret"})
	if strings.Contains(e.Text, "topsecret") {
		t.Errorf("Add didn't redact: %q", e.Text)
	}
	s.Close()
}
