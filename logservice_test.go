package main

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/packstring/packstring/internal/diagnose"
	"github.com/packstring/packstring/internal/logstore"
	"github.com/packstring/packstring/internal/service"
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

func TestServiceProxyLineFeedsCrashDiagnosis(t *testing.T) {
	old := oplog
	store := logstore.New(t.TempDir())
	oplog = store
	defer func() { store.Close(); oplog = old }()

	at := time.Now()
	client := service.NewClient(service.TransportFunc(func(_ context.Context, req service.Request) (service.Response, error) {
		if req.Action != service.ActionLinesSince {
			t.Fatalf("unexpected service action: %s", req.Action)
		}
		return service.Response{Version: service.ProtocolVersion, ID: req.ID, OK: true,
			Lines: []service.LogLine{{Seq: 1, Time: at, Source: logstore.Proxy, Level: logstore.Warn,
				Text: "[WARN] <inkling-2-mini-ud-q4-k-xl> upstream process exited unexpectedly"}}, NextSeq: 1}, nil
	}))
	l := NewLogService(store, &SupervisorService{remote: client})
	l.importRemote(context.Background())

	es, err := store.Query(logstore.Filter{})
	if err != nil || len(es) != 1 || es[0].Model != "inkling-2-mini-ud-q4-k-xl" {
		t.Fatalf("imported service lines = %+v, %v", es, err)
	}

	lanes := &LanesService{diag: map[string]diagnose.Diagnosis{}, ready: map[string]time.Time{}}
	lanes.checkExit("inkling-2-mini-ud-q4-k-xl", at.Add(-time.Minute))
	lanes.mu.Lock()
	_, diagnosed := lanes.diag["inkling-2-mini-ud-q4-k-xl"]
	lanes.mu.Unlock()
	if !diagnosed {
		t.Fatal("service proxy crash line did not produce a diagnosis")
	}
}

func TestServiceLogImportDeduplicatesReconnectAndGUIRestart(t *testing.T) {
	store := logstore.New(t.TempDir())
	defer store.Close()
	at := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)
	line := service.LogLine{Seq: 1, Time: at, Source: logstore.Proxy, Level: logstore.Warn, Text: "[WARN] <m> upstream process exited unexpectedly"}
	client := service.NewClient(service.TransportFunc(func(_ context.Context, req service.Request) (service.Response, error) {
		return service.Response{Version: service.ProtocolVersion, ID: req.ID, OK: true, Lines: []service.LogLine{line}, NextSeq: 1}, nil
	}))
	first := NewLogService(store, &SupervisorService{remote: client})
	first.importRemote(context.Background())
	first.importRemote(context.Background())
	second := NewLogService(store, &SupervisorService{remote: client})
	second.loadRemoteSeq()
	second.importRemote(context.Background())
	entries, err := store.Query(logstore.Filter{Sources: []string{logstore.Proxy}})
	if err != nil || len(entries) != 1 {
		t.Fatalf("deduplicated entries = %d, %v; entries: %+v", len(entries), err, entries)
	}
}

func TestServiceLogImportKeepsIdenticalLines(t *testing.T) {
	store := logstore.New(t.TempDir())
	defer store.Close()
	at := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)
	lines := []service.LogLine{
		{Seq: 1, Time: at, Source: logstore.Proxy, Level: logstore.Warn, Text: "[WARN] same"},
		{Seq: 2, Time: at, Source: logstore.Proxy, Level: logstore.Warn, Text: "[WARN] same"},
	}
	client := service.NewClient(service.TransportFunc(func(_ context.Context, req service.Request) (service.Response, error) {
		return service.Response{Version: service.ProtocolVersion, ID: req.ID, OK: true, Lines: lines, NextSeq: 2}, nil
	}))
	NewLogService(store, &SupervisorService{remote: client}).importRemote(context.Background())
	entries, err := store.Query(logstore.Filter{Sources: []string{logstore.Proxy}})
	if err != nil || len(entries) != 2 {
		t.Fatalf("entries = %d, %v; want both identical lines", len(entries), err)
	}
}

func TestServiceLogImportRestartsAfterJournalReset(t *testing.T) {
	store := logstore.New(t.TempDir())
	defer store.Close()
	var served []service.LogLine
	var next int64
	client := service.NewClient(service.TransportFunc(func(_ context.Context, req service.Request) (service.Response, error) {
		var out []service.LogLine
		for _, line := range served {
			if line.Seq > int64(req.Lines) {
				out = append(out, line)
			}
		}
		return service.Response{Version: service.ProtocolVersion, ID: req.ID, OK: true, Lines: out, NextSeq: next}, nil
	}))
	l := NewLogService(store, &SupervisorService{remote: client})
	l.saveRemoteSeq(50) // imported from an earlier install of the service
	l.loadRemoteSeq()
	served, next = nil, 1
	l.importRemote(context.Background()) // journal is behind: start over
	served = []service.LogLine{{Seq: 1, Time: time.Now(), Source: logstore.Proxy, Text: "fresh"}}
	l.importRemote(context.Background())
	entries, err := store.Query(logstore.Filter{Sources: []string{logstore.Proxy}})
	if err != nil || len(entries) != 1 || entries[0].Text != "fresh" {
		t.Fatalf("entries after reset = %+v, %v", entries, err)
	}
}
