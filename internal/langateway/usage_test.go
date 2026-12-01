package langateway

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

func int64ptr(v int64) *int64 { return &v }

func TestParseUsageJSON(t *testing.T) {
	usage, ok := parseUsageJSON([]byte(`{"usage":{"prompt_tokens":12,"completion_tokens":7,"total_tokens":19}}`))
	if !ok || usage.PromptTokens == nil || *usage.PromptTokens != 12 || usage.GeneratedTokens == nil || *usage.GeneratedTokens != 7 {
		t.Fatalf("usage = %#v, ok=%v", usage, ok)
	}
	if usage, ok := parseUsageJSON([]byte(`{"choices":[]}`)); ok || usage != nil {
		t.Fatalf("missing usage = %#v, ok=%v", usage, ok)
	}
}

func TestParseUsageSSEAndNoUsage(t *testing.T) {
	parser := newResponseUsageParser("text/event-stream; charset=utf-8")
	for _, chunk := range []string{
		"data: {\"choices\":[{\"delta\":{}}]}\n\n",
		"data: {\"usage\":{\"prompt_tokens\":3,",
		"\"completion_tokens\":5}}\n\n",
		"data: [DONE]\n\n",
	} {
		parser.feed([]byte(chunk))
	}
	usage := parser.finish()
	if usage == nil || *usage.PromptTokens != 3 || *usage.GeneratedTokens != 5 {
		t.Fatalf("stream usage = %#v", usage)
	}
	noUsage := newResponseUsageParser("text/event-stream")
	noUsage.feed([]byte("data: {\"choices\":[]}\n\ndata: [DONE]\n\n"))
	if got := noUsage.finish(); got != nil {
		t.Fatalf("no-usage stream = %#v", got)
	}
}

func TestUsageReaderPassesResponseUnchanged(t *testing.T) {
	body := []byte(`{"id":"x","usage":{"prompt_tokens":4,"completion_tokens":6},"choices":[]}`)
	var got *Usage
	reader := &usageReader{ReadCloser: io.NopCloser(bytes.NewReader(body)), parser: newResponseUsageParser("application/json"), finish: func(usage *Usage) { got = usage }}
	passed, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	_ = reader.Close()
	if !bytes.Equal(passed, body) || got == nil || *got.PromptTokens != 4 || *got.GeneratedTokens != 6 {
		t.Fatalf("passed=%q usage=%#v", passed, got)
	}
}

func TestUsageStoreRolloverPrunesAndRoundTrips(t *testing.T) {
	path := t.TempDir() + "/lan-api-usage.json"
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.Local)
	store, err := NewUsageStoreWithNow(path, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	old, err := store.RecordRequest("old", "old", "old-model", now.AddDate(0, 0, -90))
	if err != nil {
		t.Fatal(err)
	}
	store.Finish(old, &Usage{PromptTokens: int64ptr(1), GeneratedTokens: int64ptr(2)})
	ticket, err := store.RecordRequest("key", "laptop", "qwen", now)
	if err != nil {
		t.Fatal(err)
	}
	store.Finish(ticket, &Usage{PromptTokens: int64ptr(12), GeneratedTokens: int64ptr(7)})
	unknown, err := store.RecordRequest("key", "laptop", "embed", now)
	if err != nil {
		t.Fatal(err)
	}
	store.Finish(unknown, nil)

	reloaded, err := NewUsageStoreWithNow(path, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	usage := reloaded.Snapshot(now)
	// The unreported "embed" request marks the total partial but keeps the
	// reported qwen tokens, so a daily token limit still sees them.
	if len(usage) != 1 || usage[0].Requests != 2 || usage[0].PromptTokens == nil || *usage[0].PromptTokens != 12 || !usage[0].TokensPartial || len(usage[0].Models) != 2 {
		t.Fatalf("snapshot = %#v", usage)
	}
	b, err := os.ReadFile(path)
	if err != nil || strings.Contains(string(b), "prompt") {
		// The file may contain field names, but never the request body. Check a
		// body-shaped value instead of treating the metadata name as a leak.
		if err != nil || strings.Contains(string(b), "messages") {
			t.Fatalf("usage file contains request data: %s, err=%v", b, err)
		}
	}
	if got := reloaded.TotalTokens("key", now); got != 19 {
		t.Fatalf("TotalTokens = %d, want 19 even after an unreported response", got)
	}
	later, _ := reloaded.RecordRequest("key", "laptop", "embed", now)
	reloaded.Finish(later, &Usage{PromptTokens: int64ptr(5), GeneratedTokens: int64ptr(0)})
	if got := reloaded.TotalTokens("key", now); got != 24 {
		t.Fatalf("TotalTokens = %d, want 24: tokens after an unreported response still count", got)
	}
	if _, ok := reloaded.data.Days[dayFor(now.AddDate(0, 0, -90))]; ok {
		t.Fatal("old day was not pruned")
	}
}

func TestUsageStoreDayRollover(t *testing.T) {
	store, err := NewUsageStore("")
	if err != nil {
		t.Fatal(err)
	}
	first := time.Date(2026, 12, 1, 23, 59, 0, 0, time.Local)
	second := first.Add(2 * time.Minute)
	firstTicket, err := store.RecordRequest("key", "laptop", "a", first)
	if err != nil {
		t.Fatal(err)
	}
	secondTicket, err := store.RecordRequest("key", "laptop", "a", second)
	if err != nil {
		t.Fatal(err)
	}
	store.Finish(firstTicket, &Usage{PromptTokens: int64ptr(1), GeneratedTokens: int64ptr(1)})
	store.Finish(secondTicket, &Usage{PromptTokens: int64ptr(2), GeneratedTokens: int64ptr(2)})
	if got := store.Snapshot(first); len(got) != 1 || got[0].Requests != 1 {
		t.Fatalf("first day = %#v", got)
	}
	if got := store.Snapshot(second); len(got) != 1 || got[0].Requests != 1 {
		t.Fatalf("second day = %#v", got)
	}
}

func TestQuotaTypesReturn429Metadata(t *testing.T) {
	for _, tc := range []struct {
		name     string
		settings KeySettings
		prepare  func(*UsageStore, time.Time)
		want     string
	}{
		{"requests", KeySettings{RequestsPerMinute: 1}, nil, "requests per minute"},
		{"concurrent", KeySettings{ConcurrentRequests: 1}, nil, "concurrent requests"},
		{"tokens", KeySettings{TokensPerDay: 2}, func(s *UsageStore, now time.Time) {
			ticket, err := s.RecordRequest("key", "laptop", "qwen", now)
			if err != nil {
				t.Fatal(err)
			}
			s.Finish(ticket, &Usage{PromptTokens: int64ptr(1), GeneratedTokens: int64ptr(1)})
		}, "tokens per day"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := NewUsageStore("")
			if err != nil {
				t.Fatal(err)
			}
			now := time.Now()
			if tc.prepare != nil {
				tc.prepare(s, now)
			}
			g := &Gateway{usage: s}
			auth := authInfo{ID: "key", Label: "laptop", Settings: tc.settings}
			if tc.name == "tokens" {
				_, err := g.admitQuota(context.Background(), auth, "qwen")
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("token admission error = %v, want %s", err, tc.want)
				}
				rec := httptest.NewRecorder()
				writeQuotaError(rec, auth.Label, err)
				if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" || !strings.Contains(rec.Body.String(), "Key 'laptop' reached its "+tc.want+" limit") {
					t.Fatalf("quota response = %d, headers=%v, body=%s", rec.Code, rec.Header(), rec.Body.String())
				}
				return
			}
			release, err := g.admitQuota(context.Background(), auth, "qwen")
			if err != nil {
				t.Fatal(err)
			}
			if tc.name == "requests" {
				g.quota.mu.Lock()
				g.quota.minute["key"] = []time.Time{now}
				g.quota.mu.Unlock()
			}
			if tc.name == "concurrent" {
				g.quota.mu.Lock()
				g.quota.active["key"] = 1
				g.quota.mu.Unlock()
			}
			if _, err := g.admitQuota(context.Background(), auth, "qwen"); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("second admission error = %v, want %s", err, tc.want)
			}
			rec := httptest.NewRecorder()
			writeQuotaError(rec, auth.Label, &quotaError{limit: tc.want, retryAfter: time.Second})
			if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" || !strings.Contains(rec.Body.String(), "Key 'laptop' reached its "+tc.want+" limit") {
				t.Fatalf("quota response = %d, headers=%v, body=%s", rec.Code, rec.Header(), rec.Body.String())
			}
			release()
		})
	}
}

func TestQuotaReleaseAllowsNextRequest(t *testing.T) {
	g := &Gateway{usage: mustUsageStore(t)}
	auth := authInfo{ID: "key", Label: "laptop", Settings: KeySettings{ConcurrentRequests: 1}}
	release, err := g.admitQuota(context.Background(), auth, "qwen")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.admitQuota(context.Background(), auth, "qwen"); err == nil {
		t.Fatal("second concurrent request was admitted")
	}
	release()
	if next, err := g.admitQuota(context.Background(), auth, "qwen"); err != nil || next == nil {
		t.Fatalf("request after release = %v", err)
	}
}

func TestQuotaHandlerReturns429(t *testing.T) {
	for _, tc := range []struct {
		name     string
		settings KeySettings
		prepare  func(*Gateway, *UsageStore, time.Time)
		want     string
	}{
		{"requests", KeySettings{RequestsPerMinute: 1}, func(g *Gateway, _ *UsageStore, now time.Time) {
			g.quota.minute = map[string][]time.Time{"key": {now}}
		}, "requests per minute"},
		{"concurrent", KeySettings{ConcurrentRequests: 1}, func(g *Gateway, _ *UsageStore, _ time.Time) {
			g.quota.active = map[string]int{"key": 1}
		}, "concurrent requests"},
		{"tokens", KeySettings{TokensPerDay: 2}, func(_ *Gateway, store *UsageStore, now time.Time) {
			ticket, _ := store.RecordRequest("key", "laptop", "qwen", now)
			store.Finish(ticket, &Usage{PromptTokens: int64ptr(1), GeneratedTokens: int64ptr(1)})
		}, "tokens per day"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := mustUsageStore(t)
			g := &Gateway{
				keys: []string{"secret"}, keyLabels: map[string]string{"secret": "laptop"},
				keyIDs: map[string]string{"secret": "key"}, keySettings: map[string]KeySettings{"secret": tc.settings},
				usage: store, maxBodyBytes: DefaultMaxBodyBytes,
			}
			g.quota.active = map[string]int{}
			g.quota.minute = map[string][]time.Time{}
			tc.prepare(g, store, time.Now())
			req := httptest.NewRequest(http.MethodPost, "http://lan/v1/chat/completions", strings.NewReader(`{"model":"qwen"}`))
			req.Header.Set("Authorization", "Bearer secret")
			rec := httptest.NewRecorder()
			g.handler(rec, req)
			if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" || !strings.Contains(rec.Body.String(), "Key 'laptop' reached its "+tc.want+" limit") {
				t.Fatalf("quota response = %d, headers=%v, body=%s", rec.Code, rec.Header(), rec.Body.String())
			}
		})
	}
}

func TestQuotaReleaseOnClientCancel(t *testing.T) {
	target, _ := url.Parse("http://upstream")
	started := make(chan struct{})
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		close(started)
		<-req.Context().Done()
		return nil, req.Context().Err()
	})
	store := mustUsageStore(t)
	g := &Gateway{
		proxy: proxy, keys: []string{"secret"}, keyLabels: map[string]string{"secret": "laptop"},
		keyIDs: map[string]string{"secret": "key"}, keySettings: map[string]KeySettings{"secret": {ConcurrentRequests: 1}},
		usage: store, maxBodyBytes: DefaultMaxBodyBytes,
	}
	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest(http.MethodPost, "http://lan/v1/chat/completions", strings.NewReader(`{"model":"qwen"}`)).WithContext(ctx)
	req.Header.Set("Authorization", "Bearer secret")
	done := make(chan struct{})
	go func() { g.handler(httptest.NewRecorder(), req); close(done) }()
	<-started
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("canceled request did not finish")
	}
	release, err := g.admitQuota(context.Background(), authInfo{ID: "key", Settings: KeySettings{ConcurrentRequests: 1}}, "qwen")
	if err != nil {
		t.Fatalf("quota slot was not released: %v", err)
	}
	release()
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestOldKeySettingsHaveNoNewQuota(t *testing.T) {
	settings := normalizeKeySettings(KeySettings{Priority: PriorityNormal})
	if settings.TokensPerDay != 0 || settings.RequestsPerMinute != 0 || settings.ConcurrentRequests != 0 {
		t.Fatalf("old settings gained a quota: %#v", settings)
	}
}

func mustUsageStore(t *testing.T) *UsageStore {
	t.Helper()
	store, err := NewUsageStore("")
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func TestUsageTypesStayJSONCompatible(t *testing.T) {
	b, err := json.Marshal(KeyUsage{KeyID: "id", Label: "label", Day: "2026-12-01"})
	if err != nil || !strings.Contains(string(b), `"keyId"`) {
		t.Fatalf("usage JSON = %s, err=%v", b, err)
	}
}
