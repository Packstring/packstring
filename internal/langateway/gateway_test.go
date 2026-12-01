package langateway

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestRequestModelRestoresBody(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "http://lan/v1/chat/completions", strings.NewReader(`{"model":"qwen","messages":[]}`))
	model, err := requestModel(req)
	if err != nil || model != "qwen" {
		t.Fatalf("model = %q, err = %v", model, err)
	}
	body, err := io.ReadAll(req.Body)
	if err != nil || string(body) != `{"model":"qwen","messages":[]}` {
		t.Fatalf("restored body = %q, err = %v", body, err)
	}
}

func TestRequestModelRejectsMalformedOrMissingModel(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"empty body", ""},
		{"no model field", "{}"},
		{"blank model", `{"model":"  "}`},
		{"not json", "not json"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "http://lan/v1/chat/completions", strings.NewReader(tc.body))
			if model, err := requestModel(req); err == nil || model != "" {
				t.Fatalf("requestModel(%q) = %q, %v; want missing-model error", tc.body, model, err)
			}
		})
	}
}

func TestAuthorizationTable(t *testing.T) {
	for _, tc := range []struct {
		name, header string
		want         bool
	}{
		{"exact", "Bearer right", true},
		{"wrong key", "Bearer wrong", false},
		{"missing scheme", "right", false},
		{"missing key", "Bearer ", false},
		{"wrong scheme", "Basic right", false},
		{"extra whitespace changes key", "Bearer  right", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := authorized(tc.header, []string{"right"}); got != tc.want {
				t.Errorf("authorized(%q) = %v, want %v", tc.header, got, tc.want)
			}
		})
	}
}

func startGateway(t *testing.T, upstream http.Handler, max int64) (*Gateway, *httptest.Server) {
	t.Helper()
	server := httptest.NewServer(upstream)
	g, err := New(Config{
		ListenAddress: "127.0.0.1:0",
		Upstream:      server.URL,
		Keys:          []string{"ps-right"},
		MaxBodyBytes:  max,
	})
	if err != nil {
		server.Close()
		t.Fatal(err)
	}
	if err := g.Start(); err != nil {
		server.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = g.Close(context.Background()); server.Close() })
	return g, server
}

func TestRoutesAndAuthorization(t *testing.T) {
	g, _ := startGateway(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("authorization forwarded")
		}
		// Only the gateway's own entry: a client-sent one is dropped, since
		// llama-swap shows it as the request's source ("xff:<ip>").
		if got := r.Header.Get("X-Forwarded-For"); got == "" || strings.Contains(got, "10.9.9.9") || strings.Contains(got, ",") {
			t.Errorf("X-Forwarded-For = %q, want only the connected peer", got)
		}
		if r.Header.Get("X-Evil") != "" || r.Header.Get("Proxy-Connection") != "" {
			t.Errorf("hop-by-hop headers reached upstream: %#v", r.Header)
		}
		w.WriteHeader(http.StatusNoContent)
	}), 1024)
	client := &http.Client{}
	for _, tc := range []struct {
		name, method, path, key string
		want                    int
	}{
		{"blocked management", http.MethodGet, "/running", "ps-right", http.StatusNotFound},
		{"blocked web UI", http.MethodGet, "/ui", "ps-right", http.StatusNotFound},
		{"missing key", http.MethodPost, "/v1/completions", "", http.StatusUnauthorized},
		{"wrong key", http.MethodPost, "/v1/completions", "ps-wrong", http.StatusUnauthorized},
		{"wrong method", http.MethodGet, "/v1/completions", "ps-right", http.StatusNotFound},
		{"allowed", http.MethodPost, "/v1/completions/", "ps-right", http.StatusNoContent},
		{"models", http.MethodGet, "/v1/models", "ps-right", http.StatusNoContent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequest(tc.method, "http://"+g.Addr()+tc.path, nil)
			if err != nil {
				t.Fatal(err)
			}
			if tc.key != "" {
				req.Header.Set("Authorization", "Bearer "+tc.key)
			}
			req.Header.Set("X-Forwarded-For", "10.9.9.9") // spoof attempt
			req.Header.Set("Connection", "X-Evil")
			req.Header.Set("X-Evil", "should-not-forward")
			req.Header.Set("Proxy-Connection", "should-not-forward")
			res, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			res.Body.Close()
			if res.StatusCode != tc.want {
				t.Fatalf("status %d, want %d", res.StatusCode, tc.want)
			}
		})
	}
}

func TestServerHasSlowClientBounds(t *testing.T) {
	g, err := New(Config{ListenAddress: "127.0.0.1:0", Upstream: "http://127.0.0.1:1", Keys: []string{"ps-right"}})
	if err != nil {
		t.Fatal(err)
	}
	// No ReadTimeout: it would cancel long chat streams. The body has its own
	// deadline (withBodyDeadline).
	if g.server.ReadHeaderTimeout <= 0 || g.server.ReadTimeout != 0 || g.server.IdleTimeout <= 0 || g.server.MaxHeaderBytes <= 0 {
		t.Fatalf("server lacks connection bounds: %#v", g.server)
	}
}

func TestStreamingChunksPassThrough(t *testing.T) {
	g, _ := startGateway(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Fatal("upstream has no flusher")
		}
		w.Write([]byte("data: one\n\n"))
		flusher.Flush()
		time.Sleep(150 * time.Millisecond)
		w.Write([]byte("data: two\n\n"))
		flusher.Flush()
	}), 1024)
	req, _ := http.NewRequest(http.MethodPost, "http://"+g.Addr()+"/v1/chat/completions", strings.NewReader("{}"))
	req.Header.Set("Authorization", "Bearer ps-right")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	reader := bufio.NewReader(res.Body)
	first, err := reader.ReadString('\n')
	if err != nil || first != "data: one\n" {
		t.Fatalf("first chunk %q, %v", first, err)
	}
	start := time.Now()
	second, err := reader.ReadString('\n')
	if err != nil || second != "\n" {
		t.Fatalf("first event terminator %q, %v", second, err)
	}
	if time.Since(start) > 100*time.Millisecond {
		t.Fatal("first SSE event was buffered")
	}
}

func TestUpstreamDownReturns502(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	g, err := New(Config{ListenAddress: "127.0.0.1:0", Upstream: upstream.URL, Keys: []string{"ps-right"}})
	if err != nil {
		t.Fatal(err)
	}
	upstream.Close()
	if err := g.Start(); err != nil {
		t.Fatal(err)
	}
	defer g.Close(context.Background())
	req, _ := http.NewRequest(http.MethodGet, "http://"+g.Addr()+"/v1/models", nil)
	req.Header.Set("Authorization", "Bearer ps-right")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusBadGateway {
		t.Fatalf("status %d, want 502", res.StatusCode)
	}
}

func TestBodyLimit(t *testing.T) {
	called := false
	g, _ := startGateway(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusNoContent)
	}), 4)
	req, _ := http.NewRequest(http.MethodPost, "http://"+g.Addr()+"/v1/embeddings", strings.NewReader("12345"))
	req.Header.Set("Authorization", "Bearer ps-right")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("status %d, want 413", res.StatusCode)
	}
	if called {
		t.Fatal("upstream received over-limit body")
	}
}

func TestGamingGateReturns503AndRetryAfter(t *testing.T) {
	g, err := New(Config{ListenAddress: "127.0.0.1:0", Upstream: "http://127.0.0.1:1", Keys: []string{"ps-right"}, Gaming: true})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "http://lan/v1/chat/completions", strings.NewReader(`{"model":"qwen"}`))
	req.Header.Set("Authorization", "Bearer ps-right")
	rec := httptest.NewRecorder()
	g.handler(rec, req)
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("status=%d retry-after=%q", rec.Code, rec.Header().Get("Retry-After"))
	}
	b, _ := io.ReadAll(rec.Result().Body)
	if !strings.Contains(string(b), "Packstring is in Gaming mode") {
		t.Fatalf("body=%s", b)
	}
}

func TestNewRejectsInvalidUpstream(t *testing.T) {
	if _, err := New(Config{ListenAddress: "127.0.0.1:0", Upstream: "not a URL"}); err == nil {
		t.Fatal("invalid upstream accepted")
	}
}

func TestRequestLogContainsNoCredential(t *testing.T) {
	var entry RequestLog
	g, err := New(Config{
		ListenAddress: "127.0.0.1:0",
		Upstream:      "http://127.0.0.1:1",
		Keys:          []string{"ps-secret"},
		Log:           func(got RequestLog) { entry = got },
	})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "http://lan/v1/models", nil)
	req.RemoteAddr = "192.168.1.22:1234"
	req.Header.Set("Authorization", "Bearer wrong")
	rec := httptest.NewRecorder()
	g.handler(rec, req)
	if rec.Code != http.StatusUnauthorized || entry.Status != http.StatusUnauthorized {
		t.Fatalf("status = %d, log = %#v", rec.Code, entry)
	}
	if entry.ClientIP != "192.168.1.22" || entry.Path != "/v1/models" {
		t.Fatalf("log = %#v", entry)
	}
	if strings.Contains(entry.Path, "ps-secret") {
		t.Fatal("key entered request log")
	}
}

func TestKeyLabelIsSafeForwardedMetadata(t *testing.T) {
	ok, label := authorizedKey("Bearer ps-right", []string{"ps-right"}, map[string]string{"ps-right": " laptop\nname "})
	if !ok || label != "laptopname" {
		t.Fatalf("authorized key = %v, label = %q", ok, label)
	}
	if got := safeLabel(strings.Repeat("x", 129)); len(got) != 128 {
		t.Fatalf("safe label length = %d, want 128", len(got))
	}
}

func TestHashedKeyVerification(t *testing.T) {
	hash, err := HashKey("ps-secret", " laptop\nname ", "cret")
	if err != nil {
		t.Fatal(err)
	}
	hash.ID = "key-1"
	if ok, label := VerifyKey("ps-wrong", []KeyHash{hash}); ok || label != "" {
		t.Fatalf("wrong key accepted: %v, %q", ok, label)
	}
	if ok, label := VerifyKey("ps-secret", []KeyHash{hash}); !ok || label != "laptopname" {
		t.Fatalf("hashed key = %v, %q", ok, label)
	}
	ok, label := authorizedKey("Bearer ps-secret", nil, nil, []KeyHash{hash})
	if !ok || label != "laptopname" {
		t.Fatalf("gateway authorization = %v, %q", ok, label)
	}
}

func TestBodyDeadlineClearsOnceBodyEnds(t *testing.T) {
	cleared := 0
	b := &deadlineBody{ReadCloser: io.NopCloser(strings.NewReader("abc")), clear: func() { cleared++ }}
	if _, err := io.ReadAll(b); err != nil {
		t.Fatal(err)
	}
	_ = b.Close()
	if cleared != 1 {
		t.Fatalf("deadline cleared %d times, want once at end of body", cleared)
	}
}
