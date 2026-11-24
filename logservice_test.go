package main

import (
	"slices"
	"testing"
	"time"

	"github.com/packstring/packstring/internal/logstore"
)

func TestNewLinesSkipsReplay(t *testing.T) {
	tail := []string{"a", "b", "c", "d"}
	cases := []struct {
		name  string
		burst []string
		want  []string
	}{
		{"nothing saved yet", []string{"x", "y"}, []string{"x", "y"}},
		{"replay only", []string{"a", "b", "c", "d"}, []string{}},
		{"replay then new", []string{"b", "c", "d", "e", "f"}, []string{"e", "f"}},
		{"history rolled over", []string{"p", "q"}, []string{"p", "q"}},
		{"repeated lines anchor on the last three", []string{"c", "d", "b", "c", "d", "z"}, []string{"z"}},
		{"empty burst", nil, nil},
		{"short replay already saved", []string{"c", "d"}, []string{}},
		{"one-line replay already saved", []string{"d"}, []string{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			tl := tail
			if c.name == "nothing saved yet" {
				tl = nil
			}
			got := newLines(tl, c.burst)
			if len(got) == 0 && len(c.want) == 0 {
				return
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("newLines = %v, want %v", got, c.want)
			}
		})
	}
}

func TestLogStreamCallsModelLineAfterSaving(t *testing.T) {
	store := logstore.New(t.TempDir())
	defer store.Close()
	var got []logstore.Entry
	st := &logStream{
		id:    "model",
		store: store,
		onLine: func(line string, at time.Time) {
			got = append(got, logstore.Entry{Text: line, Time: at})
		},
	}
	st.save([]string{"main: build = 3968", "load_tensors: loading tensors"})

	if len(got) != 2 || got[0].Text != "main: build = 3968" || got[1].Text != "load_tensors: loading tensors" {
		t.Fatalf("callback entries = %+v", got)
	}
	if got[0].Time.IsZero() || got[1].Time.IsZero() {
		t.Fatalf("callback timestamps = %+v", got)
	}
}

func TestHTTPLevel(t *testing.T) {
	// Real llama-swap v274 request lines.
	cases := map[string]string{
		`[INFO] Request 127.0.0.1 "POST /v1/chat/completions HTTP/1.1" 200 777 "curl/8.23.0" 203.7136ms`:        logstore.Info,
		`[INFO] Request 127.0.0.1 "GET /logs/stream/broken-test HTTP/1.1" 400 171 "Go-http-client/1.1" 0s`:      logstore.Warn,
		`[INFO] Request 127.0.0.1 "GET /upstream/broken-test/health HTTP/1.1" 500 155 "curl/8.23.0" 253.6654ms`: logstore.Error,
	}
	for line, want := range cases {
		if got := httpLevel(line); got != want {
			t.Errorf("httpLevel(%q) = %s, want %s", line, got, want)
		}
	}
}

func TestOwnPoll(t *testing.T) {
	own := []string{
		`[INFO] Request 127.0.0.1 "GET /running HTTP/1.1" 200 15 "Go-http-client/1.1" 0s`,
		`[INFO] Request 127.0.0.1 "GET /logs/stream/decider-nv HTTP/1.1" 200 1613 "Go-http-client/1.1" 30.2s`,
		`[INFO] Request 127.0.0.1 "GET /v1/models HTTP/1.1" 200 90 "Go-http-client/1.1" 0s`,
	}
	keep := []string{
		`[INFO] Request 127.0.0.1 "GET /upstream/decider-nv/health HTTP/1.1" 200 15 "Go-http-client/1.1" 2.27s`,
		`[INFO] Request 127.0.0.1 "POST /v1/chat/completions HTTP/1.1" 200 777 "curl/8.23.0" 203ms`,
		`[INFO] Request 192.168.50.9 "GET /running HTTP/1.1" 200 15 "Mozilla/5.0" 0s`,
	}
	for _, l := range own {
		if !ownPoll(l) {
			t.Errorf("should drop: %s", l)
		}
	}
	for _, l := range keep {
		if ownPoll(l) {
			t.Errorf("should keep: %s", l)
		}
	}
}

func TestLogProxyLineTagsModel(t *testing.T) {
	old := oplog
	oplog = logstore.New(t.TempDir())
	defer func() { oplog.Close(); oplog = old }()
	logProxyLine("[INFO] <decider-nv> Health check passed on http://localhost:5800/health")
	logProxyLine("[INFO] configuration reloaded")
	got := oplog.Since(0, logstore.Filter{})
	if len(got) != 2 || got[0].Model != "decider-nv" || got[1].Model != "" {
		t.Errorf("entries = %+v", got)
	}
}
