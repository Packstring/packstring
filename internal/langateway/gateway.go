// Package langateway exposes the safe, deliberately small LAN surface of
// llama-swap. It never exposes llama-swap's management API.
package langateway

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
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

// KeyHash is the service-safe representation of one LAN key. It contains no
// secret material: the salt and derived value are enough to verify a key.
type KeyHash struct {
	ID    string `json:"id"`
	Salt  string `json:"salt"`
	Hash  string `json:"hash"`
	Label string `json:"label"`
	Last4 string `json:"last4"`
}

// HashKey creates a salted verifier for a LAN key. The plaintext key is only
// accepted here so the GUI can derive what it sends to the service.
//
// Keys are 256-bit random values Packstring generates, so a single salted
// HMAC-SHA256 is enough (as for API tokens): there is nothing to brute-force,
// and a slow KDF would cost every request, keys x iterations, before
// authentication, handing unauthenticated clients a CPU lever.
func HashKey(key, label, last4 string) (KeyHash, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return KeyHash{}, err
	}
	derived := keyMAC([]byte(key), salt)
	return KeyHash{
		Salt:  base64.RawURLEncoding.EncodeToString(salt),
		Hash:  base64.RawURLEncoding.EncodeToString(derived),
		Label: label,
		Last4: last4,
	}, nil
}

// VerifyKey checks a plaintext key against service-safe verifiers. Every
// configured verifier is evaluated so a key's position is not observable.
func VerifyKey(key string, hashes []KeyHash) (bool, string) {
	matched := 0
	label := ""
	for _, verifier := range hashes {
		salt, saltErr := base64.RawURLEncoding.DecodeString(verifier.Salt)
		expected, hashErr := base64.RawURLEncoding.DecodeString(verifier.Hash)
		if saltErr != nil {
			salt = nil
		}
		if hashErr != nil || len(expected) != sha256.Size {
			expected = make([]byte, sha256.Size)
		}
		candidate := keyMAC([]byte(key), salt)
		match := subtle.ConstantTimeCompare(candidate, expected)
		if saltErr != nil || hashErr != nil {
			match = 0
		}
		matched |= match
		if match == 1 {
			label = safeLabel(verifier.Label)
		}
	}
	return matched == 1, label
}

// keyMAC is HMAC-SHA256 keyed by the per-key salt.
func keyMAC(key, salt []byte) []byte {
	mac := hmac.New(sha256.New, salt)
	mac.Write(key)
	return mac.Sum(nil)
}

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
	KeyHashes     []KeyHash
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
	keyHashes    []KeyHash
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
	if len(keys) == 0 && len(cfg.KeyHashes) == 0 {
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
	hashes := append([]KeyHash(nil), cfg.KeyHashes...)
	g := &Gateway{proxy: p, log: cfg.Log, address: cfg.ListenAddress, keyLabels: labels, keyHashes: hashes}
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
	ok, matched := authorizedKey(r.Header.Get("Authorization"), g.keys, g.keyLabels, g.keyHashes)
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

func authorizedKey(header string, keys []string, labels map[string]string, hashed ...[]KeyHash) (bool, string) {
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
		if len(hashed) == 0 {
			return false, ""
		}
		hashMatched, label := VerifyKey(header[len(prefix):], hashed[0])
		if hashMatched {
			return true, label
		}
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
