package swapclient

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/packstring/packstring/internal/hostapi"
)

// fakeSwap is a tiny llama-swap: /health, /upstream/{id}/health (blocking
// until released) and /api/models/unload/{id}.
type fakeSwap struct {
	mu      sync.Mutex
	paths   []string
	release chan struct{}
	failID  string
}

func (f *fakeSwap) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.paths = append(f.paths, r.Method+" "+r.URL.EscapedPath())
	f.mu.Unlock()
	switch {
	case r.URL.Path == "/health":
	case r.Method == http.MethodGet && r.URL.Path == "/upstream/"+f.failID+"/health":
		http.Error(w, "upstream command exited prematurely", http.StatusBadGateway)
	case r.Method == http.MethodGet && len(r.URL.Path) > len("/upstream/"):
		<-f.release
	case r.Method == http.MethodPost && r.URL.Path == "/api/models/unload/missing":
		http.Error(w, "model not found", http.StatusNotFound)
	case r.Method == http.MethodPost:
	default:
		http.NotFound(w, r)
	}
}

func TestControllerLoadAndUnload(t *testing.T) {
	swap := &fakeSwap{release: make(chan struct{}), failID: "broken"}
	server := httptest.NewServer(swap)
	defer server.Close()
	c := &Controller{Base: server.URL + "/", Models: func() ([]string, error) { return []string{"a/b"}, nil }}

	done := make(chan error, 1)
	if err := c.StartLoad("a/b", func(err error) { done <- err }); err != nil {
		t.Fatal(err)
	}
	if err := c.StartLoad("a/b", nil); !errors.Is(err, hostapi.ErrAlreadyLoading) {
		t.Fatalf("second load = %v", err)
	}
	close(swap.release)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("load never finished")
	}

	if err := c.StartLoad("broken", func(err error) { done <- err }); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err == nil {
		t.Fatal("a failed load reported success")
	}
	if got := c.LoadErrors()["broken"]; got == "" {
		t.Fatal("the load error wasn't kept")
	}
	if err := c.Unload(context.Background(), "broken"); err != nil {
		t.Fatal(err)
	}
	if got := c.LoadErrors()["broken"]; got != "" {
		t.Fatalf("unload kept the load error %q", got)
	}
	if err := c.Unload(context.Background(), "missing"); err == nil {
		t.Fatal("a 404 unload reported success")
	}
	swap.mu.Lock()
	defer swap.mu.Unlock()
	// The ID is path-escaped, so a slash can't reach another route.
	for _, want := range []string{"GET /upstream/a%2Fb/health", "POST /api/models/unload/broken"} {
		found := false
		for _, p := range swap.paths {
			found = found || p == want
		}
		if !found {
			t.Errorf("llama-swap never saw %q; saw %v", want, swap.paths)
		}
	}
}

func TestControllerRefusesWhenLlamaSwapIsDown(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	server.Close()
	c := &Controller{Base: server.URL}
	if err := c.StartLoad("a", func(error) { t.Error("done called for a load that never started") }); err == nil {
		t.Fatal("load started with llama-swap down")
	}
	if _, err := c.ModelIDs(); err == nil {
		t.Fatal("ModelIDs without a source succeeded")
	}
}
