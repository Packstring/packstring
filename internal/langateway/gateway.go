// Package langateway exposes the safe, deliberately small LAN surface of
// llama-swap. It never exposes llama-swap's management API.
package langateway

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	DefaultMaxBodyBytes int64 = 32 << 20
	maxHeaderBytes            = 64 << 10
	bodyReadTimeout           = 2 * time.Minute
	idleTimeout               = 60 * time.Second
)

// KeyHash is the service-safe representation of one LAN key. It contains no
// secret material: the salt and derived value are enough to verify a key.
type KeyHash struct {
	ID                 string   `json:"id"`
	Salt               string   `json:"salt"`
	Hash               string   `json:"hash"`
	Label              string   `json:"label"`
	Last4              string   `json:"last4"`
	Priority           Priority `json:"priority,omitempty"`
	MaxInFlight        int      `json:"maxInFlight,omitempty"`
	TokensPerDay       int64    `json:"tokensPerDay,omitempty"`
	RequestsPerMinute  int      `json:"requestsPerMinute,omitempty"`
	ConcurrentRequests int      `json:"concurrentRequests,omitempty"`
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
	ok, info := verifyKeyInfo(key, hashes)
	return ok, info.Label
}

func verifyKeyInfo(key string, hashes []KeyHash) (bool, authInfo) {
	matched := 0
	var info authInfo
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
			id := verifier.ID
			if id == "" {
				fallback := sha256.Sum256([]byte(key))
				id = hex.EncodeToString(fallback[:8])
			}
			info = authInfo{ID: verifier.ID, Label: safeLabel(verifier.Label), Settings: normalizeKeySettings(KeySettings{
				Priority: verifier.Priority, MaxInFlight: verifier.MaxInFlight,
				TokensPerDay: verifier.TokensPerDay, RequestsPerMinute: verifier.RequestsPerMinute,
				ConcurrentRequests: verifier.ConcurrentRequests,
			})}
			info.ID = id
		}
	}
	return matched == 1, info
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

type authInfo struct {
	ID       string
	Label    string
	Settings KeySettings
}

// Config controls one gateway listener.
type Config struct {
	ListenAddress string
	Upstream      string
	Keys          []string
	KeyHashes     []KeyHash
	KeyLabels     map[string]string      // key material stays in memory; labels are safe metadata
	KeySettings   map[string]KeySettings // local-only settings keyed by plaintext
	KeyIDs        map[string]string      // local-only stable IDs keyed by plaintext
	UsagePath     string                 // body-free daily counters; empty keeps them in memory
	MaxBodyBytes  int64
	Log           func(RequestLog)
	Scheduling    *SchedulerConfig
	Gaming        bool // reject inference while the GPUs are reserved for a game
}

// Gateway is an HTTP server that forwards the permitted API routes.
type Gateway struct {
	server       *http.Server
	proxy        *httputil.ReverseProxy
	log          func(RequestLog)
	keys         []string
	keyHashes    []KeyHash
	keyLabels    map[string]string
	keySettings  map[string]KeySettings
	keyIDs       map[string]string
	usage        *UsageStore
	quota        quotaState
	maxBodyBytes int64
	address      string
	scheduler    *Scheduler

	mu       sync.Mutex
	listener net.Listener
	gaming   bool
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
	settings := make(map[string]KeySettings, len(cfg.KeySettings))
	for key, value := range cfg.KeySettings {
		settings[key] = normalizeKeySettings(value)
	}
	ids := make(map[string]string, len(cfg.KeyIDs))
	for key, id := range cfg.KeyIDs {
		ids[key] = strings.TrimSpace(id)
	}
	usage, err := NewUsageStore(cfg.UsagePath)
	if err != nil {
		return nil, err
	}
	g := &Gateway{proxy: p, log: cfg.Log, address: cfg.ListenAddress, keyLabels: labels, keyHashes: hashes, keySettings: settings, keyIDs: ids, usage: usage, gaming: cfg.Gaming}
	p.ModifyResponse = g.modifyResponse
	if cfg.Scheduling != nil {
		g.scheduler = NewScheduler(*cfg.Scheduling)
	}
	g.server = &http.Server{
		Handler:           http.HandlerFunc(g.handler),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       idleTimeout,
		MaxHeaderBytes:    maxHeaderBytes,
	}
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
		return explainBind(g.address, err)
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
	if g.scheduler != nil {
		g.scheduler.Close()
	}
	err := g.server.Shutdown(ctx)
	g.mu.Lock()
	g.listener = nil
	g.mu.Unlock()
	return err
}

// Queue is the current safe-to-display waiting list. It contains no key
// material or request bodies.
func (g *Gateway) Queue() []QueueEntry {
	if g.scheduler == nil {
		return nil
	}
	return g.scheduler.Queue()
}

// Usage returns only today's request and token counters.
func (g *Gateway) Usage() []KeyUsage {
	if g.usage == nil {
		return nil
	}
	return g.usage.Snapshot(time.Now())
}

// SetGaming changes the inference hold without replacing the listener.
func (g *Gateway) SetGaming(enabled bool) {
	g.mu.Lock()
	g.gaming = enabled
	g.mu.Unlock()
}

func (g *Gateway) Gaming() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.gaming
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
	ok, matched := g.authorize(r.Header.Get("Authorization"))
	if !ok {
		rec.Header().Set("WWW-Authenticate", `Bearer realm="Packstring LAN API"`)
		http.Error(rec, "authorization required", http.StatusUnauthorized)
		return
	}
	label = matched.Label
	if g.Gaming() {
		rec.Header().Set("Retry-After", "5")
		rec.Header().Set("Content-Type", "application/json")
		rec.WriteHeader(http.StatusServiceUnavailable)
		_, _ = rec.Write([]byte(`{"error":{"message":"Packstring is in Gaming mode","type":"server_error"}}`))
		return
	}
	if r.ContentLength > g.maxBodyBytes {
		http.Error(rec, "request body too large", http.StatusRequestEntityTooLarge)
		return
	}
	r.Body = http.MaxBytesReader(rec, r.Body, g.maxBodyBytes)
	// Bound how long a client may take to send the body, then lift the
	// deadline: a server-wide ReadTimeout would stay on the connection and
	// cancel chat streams that run longer than it.
	r.Body = withBodyDeadline(w, r.Body, bodyReadTimeout)
	var model string
	var err error
	var quotaRelease func()
	if r.Method == http.MethodPost {
		model, err = requestModel(r)
		if err != nil {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				http.Error(rec, "request body too large", http.StatusRequestEntityTooLarge)
				return
			}
			if g.scheduler == nil {
				// Keep the gateway's original proxy behaviour for callers that
				// send a body llama-swap itself will validate. There is no model
				// to attach to usage in this case.
				model = ""
			} else {
				http.Error(rec, "request body must contain a model", http.StatusBadRequest)
				return
			}
		}
	}
	quotaRelease, err = g.admitQuota(r.Context(), matched, model)
	if err != nil {
		writeQuotaError(rec, matched.Label, err)
		return
	}
	defer quotaRelease()
	if model != "" {
		// The count is kept in memory even if saving fails (for example the
		// file is briefly locked); accounting must not take the LAN API down.
		ticket, _ := g.usage.RecordRequest(matched.ID, matched.Label, model, time.Now())
		observation := &usageObservation{store: g.usage, ticket: ticket}
		defer observation.finish(nil)
		r = r.WithContext(context.WithValue(r.Context(), usageTicketContextKey{}, observation))
	}
	r.Header.Del("Authorization")
	// Ask llama-swap for an uncompressed reply so the usage object can be
	// read; Go's transport still negotiates and decodes gzip on its own.
	r.Header.Del("Accept-Encoding")
	// Forward exactly the path that was checked: an escaped form such as
	// "/v1/chat%2Fcompletions" must not reach llama-swap as something else.
	r.URL.RawPath = ""
	// The gateway is the edge: drop any X-Forwarded-For the client sent, so
	// the proxy's own entry (the connected peer) is the only one. llama-swap
	// shows it as the request's src, "xff:<ip>", which request history uses
	// to match the request to this log entry's key label.
	r.Header.Del("X-Forwarded-For")
	if g.scheduler != nil && r.Method == http.MethodPost {
		release, err := g.scheduler.Admit(r.Context(), matched.ID, matched.Label, model, matched.Settings)
		if err != nil {
			if errors.Is(err, ErrClientCanceled) {
				return
			}
			var queueErr *QueueError
			if errors.As(err, &queueErr) {
				rec.Header().Set("Retry-After", retryAfter(queueErr.RetryAfter))
				rec.Header().Set("Content-Type", "application/json")
				rec.WriteHeader(http.StatusServiceUnavailable)
				_, _ = rec.Write([]byte(`{"error":{"message":"model is busy; retry later","type":"server_error"}}`))
				return
			}
			http.Error(rec, "scheduler unavailable", http.StatusServiceUnavailable)
			return
		}
		defer release()
	}
	g.proxy.ServeHTTP(rec, r)
}

func (g *Gateway) authorize(header string) (bool, authInfo) {
	const prefix = "Bearer "
	if !strings.HasPrefix(header, prefix) {
		return false, authInfo{}
	}
	key := header[len(prefix):]
	if ok, label := authorizedKey(header, g.keys, g.keyLabels); ok {
		// Count in-flight requests per key without keeping the key itself as
		// the scheduler's identifier.
		id := sha256.Sum256([]byte(key))
		keyID := g.keyIDs[key]
		if keyID == "" {
			keyID = hex.EncodeToString(id[:8])
		}
		return true, authInfo{ID: keyID, Label: label, Settings: normalizeKeySettings(g.keySettings[key])}
	}
	return verifyKeyInfo(key, g.keyHashes)
}

type usageTicketContextKey struct{}

type usageObservation struct {
	store  *UsageStore
	ticket usageTicket
	once   sync.Once
}

func (o *usageObservation) finish(usage *Usage) {
	o.once.Do(func() { o.store.Finish(o.ticket, usage) })
}

func (g *Gateway) modifyResponse(resp *http.Response) error {
	if resp.Request == nil || resp.Body == nil {
		return nil
	}
	observation, ok := resp.Request.Context().Value(usageTicketContextKey{}).(*usageObservation)
	if !ok || observation == nil || g.usage == nil {
		return nil
	}
	resp.Body = &usageReader{
		ReadCloser: resp.Body,
		parser:     newResponseUsageParser(resp.Header.Get("Content-Type")),
		finish:     observation.finish,
	}
	return nil
}

type quotaError struct {
	limit      string
	retryAfter time.Duration
}

func (e *quotaError) Error() string { return e.limit }

type quotaState struct {
	mu     sync.Mutex
	active map[string]int
	minute map[string][]time.Time
}

func (g *Gateway) admitQuota(_ context.Context, auth authInfo, _ string) (func(), error) {
	settings := auth.Settings
	now := time.Now()
	g.quota.mu.Lock()
	if g.quota.active == nil {
		g.quota.active = map[string]int{}
		g.quota.minute = map[string][]time.Time{}
	}
	if settings.RequestsPerMinute > 0 {
		window := now.Add(-time.Minute)
		times := g.quota.minute[auth.ID]
		kept := times[:0]
		for _, at := range times {
			if at.After(window) {
				kept = append(kept, at)
			}
		}
		g.quota.minute[auth.ID] = kept
		if len(kept) >= settings.RequestsPerMinute {
			retry := time.Second
			if len(kept) > 0 {
				retry = time.Until(kept[0].Add(time.Minute))
			}
			g.quota.mu.Unlock()
			return nil, &quotaError{limit: "requests per minute", retryAfter: retry}
		}
	}
	if settings.TokensPerDay > 0 && g.usage != nil {
		if g.usage.TotalTokens(auth.ID, now) >= settings.TokensPerDay {
			g.quota.mu.Unlock()
			return nil, &quotaError{limit: "tokens per day", retryAfter: time.Until(nextLocalDay(now))}
		}
	}
	if settings.ConcurrentRequests > 0 && g.quota.active[auth.ID] >= settings.ConcurrentRequests {
		g.quota.mu.Unlock()
		return nil, &quotaError{limit: "concurrent requests", retryAfter: time.Second}
	}
	if settings.RequestsPerMinute > 0 {
		g.quota.minute[auth.ID] = append(g.quota.minute[auth.ID], now)
	}
	g.quota.active[auth.ID]++
	g.quota.mu.Unlock()
	return func() {
		g.quota.mu.Lock()
		if g.quota.active[auth.ID] > 0 {
			g.quota.active[auth.ID]--
		}
		g.quota.mu.Unlock()
	}, nil
}

func nextLocalDay(now time.Time) time.Time {
	local := now.Local()
	return time.Date(local.Year(), local.Month(), local.Day()+1, 0, 0, 0, 0, local.Location())
}

func writeQuotaError(w http.ResponseWriter, label string, err error) {
	q, ok := err.(*quotaError)
	if !ok {
		http.Error(w, "quota unavailable", http.StatusServiceUnavailable)
		return
	}
	if q.retryAfter <= 0 {
		q.retryAfter = time.Second
	}
	w.Header().Set("Retry-After", retryAfter(q.retryAfter))
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusTooManyRequests)
	body, _ := json.Marshal(map[string]any{"error": map[string]string{
		"message": fmt.Sprintf("Key '%s' reached its %s limit", safeLabel(label), q.limit),
		"type":    "rate_limit_error",
	}})
	_, _ = w.Write(body)
}

func retryAfter(d time.Duration) string {
	seconds := int(d / time.Second)
	if seconds < 1 {
		seconds = 1
	}
	return fmt.Sprintf("%d", seconds)
}

func requestModel(r *http.Request) (string, error) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return "", err
	}
	_ = r.Body.Close()
	r.Body = io.NopCloser(bytes.NewReader(body))
	var value struct {
		Model string `json:"model"`
	}
	if err := json.Unmarshal(body, &value); err != nil || strings.TrimSpace(value.Model) == "" {
		return "", errors.New("missing model")
	}
	return strings.TrimSpace(value.Model), nil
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

// withBodyDeadline sets a read deadline for the request body and clears it
// once the body ends or is closed, so it never limits the response stream.
func withBodyDeadline(w http.ResponseWriter, body io.ReadCloser, d time.Duration) io.ReadCloser {
	rc := http.NewResponseController(w)
	if err := rc.SetReadDeadline(time.Now().Add(d)); err != nil {
		return body // not a real connection (tests); nothing to bound
	}
	return &deadlineBody{ReadCloser: body, clear: func() { _ = rc.SetReadDeadline(time.Time{}) }}
}

type deadlineBody struct {
	io.ReadCloser
	clear func()
	once  sync.Once
}

func (b *deadlineBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil {
		b.once.Do(b.clear)
	}
	return n, err
}

func (b *deadlineBody) Close() error {
	b.once.Do(b.clear)
	return b.ReadCloser.Close()
}
