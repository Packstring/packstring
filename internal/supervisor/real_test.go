package supervisor

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestRealLlamaSwap runs the supervisor against an actual llama-swap binary.
// It is skipped unless one can be discovered (or LLAMA_SWAP_BIN points to one),
// so CI without llama-swap still passes.
func TestRealLlamaSwap(t *testing.T) {
	bin := os.Getenv("LLAMA_SWAP_BIN")
	if bin == "" {
		var err error
		if bin, err = Discover(""); err != nil {
			t.Skip("llama-swap not installed; set LLAMA_SWAP_BIN to run this test")
		}
	}

	v, err := Version(bin)
	if err != nil {
		t.Fatalf("version: %v", err)
	}
	t.Logf("llama-swap %s at %s", v, bin)

	cfg := filepath.Join(t.TempDir(), "config.yaml")
	os.WriteFile(cfg, []byte("healthCheckTimeout: 300\n\nmodels: {}\n"), 0o644)

	s := New(Options{Binary: bin, Config: cfg, Listen: freeAddr(t), WatchConfig: true, StartupWait: 20 * time.Second})
	if err := s.Start(context.Background()); err != nil {
		t.Fatalf("start: %v\nlogs:\n%s", err, strings.Join(s.Logs(0), "\n"))
	}
	st := s.Status()
	t.Logf("running pid=%d url=%s", st.PID, st.URL)

	// The API the app relies on answers.
	for _, path := range []string{"/health", "/api/version", "/running"} {
		resp, err := http.Get(st.URL + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("GET %s = %d %s", path, resp.StatusCode, body)
		}
		t.Logf("GET %s -> %d %s", path, resp.StatusCode, strings.TrimSpace(string(body)))
	}

	if err := s.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st := s.Status(); st.State != Stopped {
		t.Fatalf("after stop: %+v", st)
	}
	if !PortFree(s.opts.Listen) {
		t.Error("port still in use after Stop")
	}
	t.Logf("last log lines:\n%s", strings.Join(s.Logs(8), "\n"))
}
