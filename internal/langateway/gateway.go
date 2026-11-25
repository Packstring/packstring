// Package langateway exposes the safe, deliberately small LAN surface of
// llama-swap. It never exposes llama-swap's management API.
package langateway

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"time"
)

const DefaultMaxBodyBytes int64 = 32 << 20

// RequestLog is safe to write to an application log. It contains no key or
// request body.
type RequestLog struct {
	ClientIP string
	KeyLabel string
	Path     string
	Status   int
	Duration time.Duration
}

// Config controls one gateway listener.
type Config struct {
	ListenAddress string
	Upstream      string
	Keys          []string
	KeyLabels     map[string]string // key material stays in memory; labels are safe metadata
	MaxBodyBytes  int64
	Log           func(RequestLog)
}

// Gateway is an HTTP server that forwards the permitted API routes.
type Gateway struct {
	server       *http.Server
	proxy        *httputil.ReverseProxy
	log          func(RequestLog)
	keys         []string
	keyLabels    map[string]string
	maxBodyBytes int64
	address      string

	mu       sync.Mutex
	listener net.Listener
}

// New validates the upstream and creates a gateway. Start is required before
// the gateway accepts connections.
func New(cfg Config) (*Gateway, error) {
	if cfg.ListenAddress == "" {
		return nil, errors.New("LAN gateway listen address is empty")
	}
	if cfg.Upstream == "" {
		return nil, errors.New("LAN gateway upstream is empty")
	}
	target, err := url.Parse(cfg.Upstream)
	if err != nil || target.Scheme == "" || target.Host == "" {
		return nil, fmt.Errorf("invalid LAN gateway upstream %q", cfg.Upstream)
	}
	if cfg.MaxBodyBytes <= 0 {
		cfg.MaxBodyBytes = DefaultMaxBodyBytes
	}
	var keys []string
	for _, k := range cfg.Keys {
		if k != "" { // an empty key would match "Bearer " with nothing after it
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		return nil, errors.New("LAN gateway needs at least one key")
	}

	p := httputil.NewSingleHostReverseProxy(target)
	p.FlushInterval = -1 // Chat completions commonly use SSE.
	p.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "upstream unavailable", http.StatusBadGateway)
	}

	labels := make(map[string]string, len(cfg.KeyLabels))
	for key, label := range cfg.KeyLabels {
		labels[key] = safeLabel(label)
	}
	g := &Gateway{proxy: p, log: cfg.Log, address: cfg.ListenAddress, keyLabels: labels}
	g.server = &http.Server{Handler: http.HandlerFunc(g.handler), ReadHeaderTimeout: 10 * time.Second}
	// The limit is attached to each request by handler; retaining it here
	// avoids putting it in a mutable handler closure.
	g.maxBodyBytes = cfg.MaxBodyBytes
	g.keys = keys
	return g, nil
}

func safeLabel(label string) string {
	label = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, label)
	label = strings.TrimSpace(label)
	runes := []rune(label)
	if len(runes) > 128 {
		runes = runes[:128]
	}
	return string(runes)
}

// Start binds the configured address and serves in a goroutine.
func (g *Gateway) Start() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.listener != nil {
		return errors.New("LAN gateway is already running")
	}
	l, err := net.Listen("tcp", g.address)
	if err != nil {
		return err
	}
	g.listener = l
	go func() {
		if err := g.server.Serve(l); err != nil && !errors.Is(err, http.ErrServerClosed) {
			g.mu.Lock()
			g.listener = nil
			g.mu.Unlock()
		}
	}()
	return nil
}

// Addr returns the bound address, or an empty string before Start.
func (g *Gateway) Addr() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.listener == nil {
		return ""
	}
	return g.listener.Addr().String()
}

// Close stops accepting requests and waits for in-flight requests to finish.
func (g *Gateway) Close(ctx context.Context) error {
	err := g.server.Shutdown(ctx)
	g.mu.Lock()
	g.listener = nil
	g.mu.Unlock()
	return err
}

var allowedRoutes = map[string]struct{}{
	http.MethodPost + " /v1/chat/completions":  {},
	http.MethodPost + " /v1/chat/completions/": {},
	http.MethodPost + " /v1/completions":       {},
	http.MethodPost + " /v1/completions/":      {},
	http.MethodPost + " /v1/embeddings":        {},
	http.MethodPost + " /v1/embeddings/":       {},
	http.MethodGet + " /v1/models":             {},
	http.MethodGet + " /v1/models/":            {},
}

func (g *Gateway) handler(w http.ResponseWriter, r *http.Request) {
	started := time.Now()
	rec := &statusRecorder{ResponseWriter: w}
	label := "" // the matched key's label; set only after authorization
	defer func() {
		if g.log != nil {
			g.log(RequestLog{ClientIP: clientIP(r), KeyLabel: label, Path: r.URL.Path, Status: rec.status, Duration: time.Since(started)})
		}
	}()

	if _, ok := allowedRoutes[r.Method+" "+r.URL.Path]; !ok {
		http.NotFound(rec, r)
		return
	}
	ok, matched := authorizedKey(r.Header.Get("Authorization"), g.keys, g.keyLabels)
	if !ok {
		rec.Header().Set("WWW-Authenticate", `Bearer realm="Packstring LAN API"`)
		http.Error(rec, "authorization required", http.StatusUnauthorized)
		return
	}
	if r.ContentLength > g.maxBodyBytes {
		http.Error(rec, "request body too large", http.StatusRequestEntityTooLarge)
		return
	}
	r.Body = http.MaxBytesReader(rec, r.Body, g.maxBodyBytes)
	label = matched
	r.Header.Del("Authorization")
	// Forward exactly the path that was checked: an escaped form such as
	// "/v1/chat%2Fcompletions" must not reach llama-swap as something else.
	r.URL.RawPath = ""
	// The gateway is the edge: drop any X-Forwarded-For the client sent, so
	// the proxy's own entry (the connected peer) is the only one. llama-swap
	// shows it as the request's src, "xff:<ip>", which request history uses
	// to match the request to this log entry's key label.
	r.Header.Del("X-Forwarded-For")
	g.proxy.ServeHTTP(rec, r)
}

func authorized(header string, keys []string) bool {
	ok, _ := authorizedKey(header, keys, nil)
	return ok
}

func authorizedKey(header string, keys []string, labels map[string]string) (bool, string) {
	const prefix = "Bearer "
	if !strings.HasPrefix(header, prefix) {
		return false, ""
	}
	// Hash both sides so ConstantTimeCompare always sees 32 bytes and the
	// keys' lengths can't be learned from timing.
	candidate := sha256.Sum256([]byte(header[len(prefix):]))
	matched := 0
	matchedKey := ""
	for _, key := range keys {
		// Compare every configured key so one key's position is not observable.
		keyHash := sha256.Sum256([]byte(key))
		match := subtle.ConstantTimeCompare(candidate[:], keyHash[:])
		matched |= match
		if match == 1 {
			matchedKey = key
		}
	}
	if matched != 1 {
		return false, ""
	}
	return true, safeLabel(labels[matchedKey])
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil {
		return host
	}
	return r.RemoteAddr
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (w *statusRecorder) WriteHeader(status int) {
	if w.status != 0 {
		return
	}
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func (w *statusRecorder) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(b)
}

func (w *statusRecorder) Flush() {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *statusRecorder) Unwrap() http.ResponseWriter { return w.ResponseWriter }
