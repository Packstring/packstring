package adminapi

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/packstring/packstring/internal/hostapi"
)

// fakeController records calls; loads finish when the test says so.
type fakeController struct {
	mu        sync.Mutex
	models    []string
	modelsErr error
	unloadErr map[string]error
	startErr  map[string]error
	calls     []string
	done      map[string]func(error)
	block     chan struct{} // when set, Unload waits on it
}

func (f *fakeController) ModelIDs() ([]string, error) { return f.models, f.modelsErr }

func (f *fakeController) Unload(_ context.Context, id string) error {
	if f.block != nil {
		<-f.block
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "unload "+id)
	return f.unloadErr[id]
}

func (f *fakeController) StartLoad(id string, done func(error)) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "load "+id)
	if err := f.startErr[id]; err != nil {
		return err
	}
	if f.done == nil {
		f.done = map[string]func(error){}
	}
	f.done[id] = done
	return nil
}

// finish completes a pending load of id.
func (f *fakeController) finish(t *testing.T, id string, err error) {
	t.Helper()
	f.mu.Lock()
	done := f.done[id]
	delete(f.done, id)
	f.mu.Unlock()
	if done == nil {
		t.Fatalf("no pending load of %s", id)
	}
	done(err)
}

func (f *fakeController) callList() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

type auditLog struct {
	mu      sync.Mutex
	records []AuditRecord
}

func (l *auditLog) add(r AuditRecord) { l.mu.Lock(); l.records = append(l.records, r); l.mu.Unlock() }
func (l *auditLog) list() []AuditRecord {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]AuditRecord(nil), l.records...)
}

// controlFixture is an authority with one enrolled device and a fake
// controller; do sends a request as that device.
type controlFixture struct {
	authority *Authority
	device    Device
	cert      *x509.Certificate
	control   *fakeController
	audit     *auditLog
	handler   http.Handler
}

func newControlFixture(t *testing.T, scope string) *controlFixture {
	t.Helper()
	authority, err := NewAuthority(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	publicKey, _ := x509.MarshalPKIXPublicKey(&key.PublicKey)
	enrollment, err := authority.Enroll("Desk-PC", nil, publicKey)
	if err != nil {
		t.Fatal(err)
	}
	if enrollment.Device.Scope != ScopeView {
		t.Fatalf("enrolment issued scope %q, want view", enrollment.Device.Scope)
	}
	device := enrollment.Device
	if scope != ScopeView {
		if device, err = authority.SetScope(device.ID, scope); err != nil {
			t.Fatal(err)
		}
	}
	der, _ := pemDecode(enrollment.Certificate)
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	f := &controlFixture{authority: authority, device: device, cert: cert, audit: &auditLog{},
		control: &fakeController{models: []string{"gemma4-12b", "qwen3-8b"}}}
	authority.SetControl(f.control, f.audit.add)
	f.handler = authority.Handler(testAgent{})
	return f
}

func (f *controlFixture) do(method, path, contentType, body string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	if contentType != "" {
		request.Header.Set("Content-Type", contentType)
	}
	request.TLS = &tls.ConnectionState{PeerCertificates: []*x509.Certificate{f.cert}}
	recorder := httptest.NewRecorder()
	f.handler.ServeHTTP(recorder, request)
	return recorder
}

func (f *controlFixture) act(body string) *httptest.ResponseRecorder {
	return f.do(http.MethodPost, hostapi.ActionsPath, "application/json", body)
}

func decodeResult(t *testing.T, r *httptest.ResponseRecorder) hostapi.ActionResult {
	t.Helper()
	var result hostapi.ActionResult
	if err := json.Unmarshal(r.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode %q: %v", r.Body.String(), err)
	}
	return result
}

func TestSessionReportsScope(t *testing.T) {
	for _, scope := range []string{ScopeView, ScopeControl} {
		f := newControlFixture(t, scope)
		r := f.do(http.MethodGet, hostapi.SessionPath, "", "")
		if r.Code != http.StatusOK || r.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s session: %d %s", scope, r.Code, r.Body.String())
		}
		var session hostapi.Session
		if err := json.Unmarshal(r.Body.Bytes(), &session); err != nil {
			t.Fatal(err)
		}
		if session.DeviceID != f.device.ID || session.Label != "Desk-PC" || session.Scope != scope {
			t.Fatalf("session = %+v", session)
		}
		if wantActions := scope == ScopeControl; (len(session.Actions) == 3) != wantActions {
			t.Fatalf("%s session actions = %v", scope, session.Actions)
		}
		if r := f.do(http.MethodPost, hostapi.SessionPath, "", ""); r.Code != http.StatusMethodNotAllowed {
			t.Fatalf("POST session = %d", r.Code)
		}
	}
}

func TestViewDeviceCannotAct(t *testing.T) {
	f := newControlFixture(t, ScopeView)
	r := f.act(`{"requestId":"r1","action":"unload","model":"gemma4-12b"}`)
	if r.Code != http.StatusForbidden || !strings.Contains(r.Body.String(), "packstring-agent grant "+f.device.ID+" control") {
		t.Fatalf("view action = %d %s", r.Code, r.Body.String())
	}
	if calls := f.control.callList(); len(calls) != 0 {
		t.Fatalf("controller called for a view device: %v", calls)
	}
	records := f.audit.list()
	if len(records) != 1 || records[0].Result != hostapi.ResultRefused || records[0].DeviceID != f.device.ID || records[0].Scope != ScopeView {
		t.Fatalf("audit = %+v", records)
	}
	// Snapshots still work for the same device.
	if r := f.do(http.MethodGet, hostapi.InfoPath, "", ""); r.Code != http.StatusOK {
		t.Fatalf("view info = %d", r.Code)
	}
}

func TestRevokedControlDeviceIsRefused(t *testing.T) {
	f := newControlFixture(t, ScopeControl)
	if err := f.authority.Revoke(f.device.ID); err != nil {
		t.Fatal(err)
	}
	if r := f.act(`{"requestId":"r1","action":"load","model":"gemma4-12b"}`); r.Code != http.StatusForbidden {
		t.Fatalf("revoked action = %d", r.Code)
	}
	if r := f.do(http.MethodGet, hostapi.SessionPath, "", ""); r.Code != http.StatusForbidden {
		t.Fatalf("revoked session = %d", r.Code)
	}
	// Granting a revoked device control doesn't bring it back.
	if _, err := f.authority.SetScope(f.device.ID, ScopeControl); err != nil {
		t.Fatal(err)
	}
	if r := f.act(`{"requestId":"r1","action":"load","model":"gemma4-12b"}`); r.Code != http.StatusForbidden {
		t.Fatalf("revoked action after grant = %d", r.Code)
	}
	if calls := f.control.callList(); len(calls) != 0 {
		t.Fatalf("controller called for a revoked device: %v", calls)
	}
}

func TestActionValidation(t *testing.T) {
	f := newControlFixture(t, ScopeControl)
	cases := []struct {
		name, method, contentType, body string
		want                            int
	}{
		{"GET", http.MethodGet, "", "", http.StatusMethodNotAllowed},
		{"no content type", http.MethodPost, "", `{"requestId":"r","action":"load","model":"gemma4-12b"}`, http.StatusUnsupportedMediaType},
		{"form body", http.MethodPost, "application/x-www-form-urlencoded", "action=load", http.StatusUnsupportedMediaType},
		{"not JSON", http.MethodPost, "application/json", "load", http.StatusBadRequest},
		{"unknown field", http.MethodPost, "application/json", `{"requestId":"r","action":"load","model":"gemma4-12b","cmd":"rm -rf /"}`, http.StatusBadRequest},
		{"trailing data", http.MethodPost, "application/json", `{"requestId":"r","action":"load","model":"gemma4-12b"} {}`, http.StatusBadRequest},
		{"oversize", http.MethodPost, "application/json", `{"requestId":"r","action":"load","model":"` + strings.Repeat("a", hostapi.MaxActionBody) + `"}`, http.StatusRequestEntityTooLarge},
		{"no request ID", http.MethodPost, "application/json", `{"action":"load","model":"gemma4-12b"}`, http.StatusBadRequest},
		{"bad request ID", http.MethodPost, "application/json", `{"requestId":"a b","action":"load","model":"gemma4-12b"}`, http.StatusBadRequest},
		{"unknown action", http.MethodPost, "application/json", `{"requestId":"r","action":"restart","model":"gemma4-12b"}`, http.StatusBadRequest},
		{"no model", http.MethodPost, "application/json", `{"requestId":"r","action":"load"}`, http.StatusBadRequest},
		{"load with from", http.MethodPost, "application/json", `{"requestId":"r","action":"load","model":"gemma4-12b","from":"qwen3-8b"}`, http.StatusBadRequest},
		{"swap without from", http.MethodPost, "application/json", `{"requestId":"r","action":"swap","model":"gemma4-12b"}`, http.StatusBadRequest},
		{"swap to itself", http.MethodPost, "application/json", `{"requestId":"r","action":"swap","model":"gemma4-12b","from":"gemma4-12b"}`, http.StatusBadRequest},
		{"unknown model", http.MethodPost, "application/json", `{"requestId":"r","action":"load","model":"../../etc/passwd"}`, http.StatusNotFound},
		{"unknown from", http.MethodPost, "application/json", `{"requestId":"r","action":"swap","model":"gemma4-12b","from":"nope"}`, http.StatusNotFound},
	}
	for _, c := range cases {
		r := f.do(c.method, hostapi.ActionsPath, c.contentType, c.body)
		if r.Code != c.want {
			t.Errorf("%s: status %d, want %d: %s", c.name, r.Code, c.want, r.Body.String())
		}
	}
	if calls := f.control.callList(); len(calls) != 0 {
		t.Fatalf("controller called for invalid requests: %v", calls)
	}
	// Every refusal after authentication is audited; a wrong method isn't
	// an action attempt, so GET isn't.
	if got, want := len(f.audit.list()), len(cases)-1; got != want {
		t.Fatalf("audited %d refusals, want %d", got, want)
	}
	for _, rec := range f.audit.list() {
		if rec.Result != hostapi.ResultRefused || rec.Error == "" {
			t.Fatalf("refusal audit = %+v", rec)
		}
	}
}

func TestLoadUnloadAndSwap(t *testing.T) {
	f := newControlFixture(t, ScopeControl)

	r := f.act(`{"requestId":"r1","action":"load","model":"gemma4-12b"}`)
	if r.Code != http.StatusAccepted || decodeResult(t, r).Result != hostapi.ResultAccepted {
		t.Fatalf("load = %d %s", r.Code, r.Body.String())
	}
	f.control.finish(t, "gemma4-12b", nil)

	r = f.act(`{"requestId":"r2","action":"unload","model":"gemma4-12b"}`)
	if result := decodeResult(t, r); r.Code != http.StatusOK || result.Result != hostapi.ResultOK || result.RequestID != "r2" {
		t.Fatalf("unload = %d %+v", r.Code, result)
	}

	r = f.act(`{"requestId":"r3","action":"swap","model":"qwen3-8b","from":"gemma4-12b"}`)
	if r.Code != http.StatusAccepted {
		t.Fatalf("swap = %d %s", r.Code, r.Body.String())
	}
	f.control.finish(t, "qwen3-8b", nil)

	want := []string{"load gemma4-12b", "unload gemma4-12b", "unload gemma4-12b", "load qwen3-8b"}
	if got := f.control.callList(); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("calls = %v, want %v", got, want)
	}
	var lines []string
	for _, rec := range f.audit.list() {
		lines = append(lines, rec.RequestID+" "+rec.Action+" "+rec.Phase+" "+rec.Result)
		if rec.DeviceID != f.device.ID || rec.DeviceLabel != "Desk-PC" || rec.Scope != ScopeControl || rec.Time.IsZero() {
			t.Fatalf("audit record = %+v", rec)
		}
	}
	wantLines := []string{"r1 load  accepted", "r1 load load ok", "r2 unload  ok", "r3 swap  accepted", "r3 swap load ok"}
	if strings.Join(lines, "|") != strings.Join(wantLines, "|") {
		t.Fatalf("audit = %q, want %q", lines, wantLines)
	}
}

func TestSwapRollsBackWhenTheLoadFails(t *testing.T) {
	f := newControlFixture(t, ScopeControl)
	if r := f.act(`{"requestId":"s1","action":"swap","model":"qwen3-8b","from":"gemma4-12b"}`); r.Code != http.StatusAccepted {
		t.Fatalf("swap = %d %s", r.Code, r.Body.String())
	}
	f.control.finish(t, "qwen3-8b", errors.New("llama-swap: 502: process exited"))
	f.control.finish(t, "gemma4-12b", nil) // the rollback load
	want := []string{"unload gemma4-12b", "load qwen3-8b", "load gemma4-12b"}
	if got := f.control.callList(); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("calls = %v, want %v", got, want)
	}
	records := f.audit.list()
	last := records[len(records)-1]
	if last.Phase != "rollback" || last.Result != hostapi.ResultOK || records[len(records)-2].Result != hostapi.ResultFailed {
		t.Fatalf("audit = %+v", records)
	}

	// A load llama-swap refuses at once is rolled back too, and reported.
	f.control.startErr = map[string]error{"qwen3-8b": errors.New("llama-swap isn't answering")}
	r := f.act(`{"requestId":"s2","action":"swap","model":"qwen3-8b","from":"gemma4-12b"}`)
	if result := decodeResult(t, r); r.Code != http.StatusBadGateway || result.Result != hostapi.ResultFailed || !strings.Contains(result.Message, "isn't answering") {
		t.Fatalf("swap with refused load = %d %+v", r.Code, result)
	}
	f.control.finish(t, "gemma4-12b", nil)
}

func TestSwapStopsWhenTheUnloadFails(t *testing.T) {
	f := newControlFixture(t, ScopeControl)
	f.control.unloadErr = map[string]error{"gemma4-12b": errors.New("llama-swap: 500")}
	r := f.act(`{"requestId":"s1","action":"swap","model":"qwen3-8b","from":"gemma4-12b"}`)
	if r.Code != http.StatusBadGateway {
		t.Fatalf("swap = %d %s", r.Code, r.Body.String())
	}
	if got := f.control.callList(); len(got) != 1 {
		t.Fatalf("calls = %v, want only the unload", got)
	}
	if rec := f.audit.list(); len(rec) != 1 || rec[0].Result != hostapi.ResultFailed {
		t.Fatalf("audit = %+v", rec)
	}
}

func TestAlreadyLoadingIsANoOp(t *testing.T) {
	f := newControlFixture(t, ScopeControl)
	f.control.startErr = map[string]error{"gemma4-12b": hostapi.ErrAlreadyLoading}
	r := f.act(`{"requestId":"r1","action":"load","model":"gemma4-12b"}`)
	if result := decodeResult(t, r); r.Code != http.StatusAccepted || !strings.Contains(result.Message, "already loading") {
		t.Fatalf("load = %d %+v", r.Code, result)
	}
}

func TestOneActionAtATime(t *testing.T) {
	f := newControlFixture(t, ScopeControl)
	f.control.block = make(chan struct{})
	first := make(chan int)
	go func() { first <- f.act(`{"requestId":"r1","action":"unload","model":"gemma4-12b"}`).Code }()
	// Wait until the first request holds the action lock.
	deadline := time.Now().Add(5 * time.Second)
	for f.authority.acting.TryLock() {
		f.authority.acting.Unlock()
		if time.Now().After(deadline) {
			t.Fatal("first action never started")
		}
		time.Sleep(time.Millisecond)
	}
	if r := f.act(`{"requestId":"r2","action":"unload","model":"qwen3-8b"}`); r.Code != http.StatusConflict {
		t.Fatalf("concurrent action = %d", r.Code)
	}
	close(f.control.block)
	if code := <-first; code != http.StatusOK {
		t.Fatalf("first action = %d", code)
	}
}

func TestActionsWithoutControllerAre501(t *testing.T) {
	f := newControlFixture(t, ScopeControl)
	f.authority.SetControl(nil, nil)
	f.handler = f.authority.Handler(testAgent{})
	if r := f.act(`{"requestId":"r1","action":"load","model":"gemma4-12b"}`); r.Code != http.StatusNotImplemented {
		t.Fatalf("no controller = %d", r.Code)
	}
	var session hostapi.Session
	_ = json.Unmarshal(f.do(http.MethodGet, hostapi.SessionPath, "", "").Body.Bytes(), &session)
	if len(session.Actions) != 0 {
		t.Fatalf("session offers actions without a controller: %v", session.Actions)
	}
}

func TestModelListFailureIsNotLeaked(t *testing.T) {
	f := newControlFixture(t, ScopeControl)
	f.control.modelsErr = errors.New("open /home/alice/llama-swap/config.yaml: permission denied")
	r := f.act(`{"requestId":"r1","action":"load","model":"gemma4-12b"}`)
	if r.Code != http.StatusInternalServerError || strings.Contains(r.Body.String(), "/home/alice") {
		t.Fatalf("models failure = %d %s", r.Code, r.Body.String())
	}
}

func TestDeviceScopes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "devices.json")
	store, err := OpenDeviceStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Add(Device{ID: "one", Label: "a", CertificateFingerprint: "ab", Serial: "1"}); err != nil {
		t.Fatal(err)
	}
	if err := store.Add(Device{ID: "two", Label: "b", CertificateFingerprint: "cd", Serial: "2", Scope: "root"}); !errors.Is(err, ErrInvalidScope) {
		t.Fatalf("add with a bad scope = %v", err)
	}
	if _, err := store.SetScope("one", "admin"); !errors.Is(err, ErrInvalidScope) {
		t.Fatalf("bad scope = %v", err)
	}
	if _, err := store.SetScope("missing", ScopeControl); !errors.Is(err, ErrUnknownDevice) {
		t.Fatalf("unknown device = %v", err)
	}
	device, err := store.SetScope("one", ScopeControl)
	if err != nil || device.Scope != ScopeControl {
		t.Fatalf("grant = %+v, %v", device, err)
	}
	reloaded, err := OpenDeviceStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := reloaded.Authorize("ab", "1", time.Now()); err != nil || got.Scope != ScopeControl {
		t.Fatalf("authorize control = %+v, %v", got, err)
	}
	if device, err := reloaded.SetScope("one", ScopeView); err != nil || device.Scope != ScopeView {
		t.Fatalf("take back = %+v, %v", device, err)
	}
	// A record with a scope this build doesn't know fails closed.
	if err := os.WriteFile(path, []byte(`[{"id":"x","label":"x","certificateFingerprint":"ef","serial":"3","scope":"owner"}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	odd, err := OpenDeviceStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := odd.Authorize("ef", "3", time.Now()); !errors.Is(err, ErrInvalidScope) {
		t.Fatalf("unknown scope = %v", err)
	}
}

func TestAuditFileAppendsAndRotates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	file := &AuditFile{Path: path, MaxSize: 400}
	for i := 0; i < 6; i++ {
		if err := file.Write(AuditRecord{Time: time.Unix(int64(i), 0).UTC(), DeviceID: "d", DeviceLabel: "Desk-PC", Scope: ScopeControl, RequestID: "r", Action: "load", Model: "gemma4-12b", Result: hostapi.ResultOK}); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{path, path + ".1"} {
		f, err := os.Open(p)
		if err != nil {
			t.Fatal(err)
		}
		scanner := bufio.NewScanner(f)
		n := 0
		for scanner.Scan() {
			var rec AuditRecord
			if err := json.Unmarshal(scanner.Bytes(), &rec); err != nil || rec.Model != "gemma4-12b" {
				t.Fatalf("%s line %d: %q, %v", p, n, scanner.Text(), err)
			}
			n++
		}
		f.Close()
		if n == 0 {
			t.Fatalf("%s is empty", p)
		}
		if info, _ := os.Stat(p); info.Size() > 400 {
			t.Fatalf("%s is %d bytes, over the limit", p, info.Size())
		}
	}
}

func TestAuditRecordString(t *testing.T) {
	got := AuditRecord{DeviceID: "abc", DeviceLabel: "Desk-PC", Scope: ScopeControl, RequestID: "r1", Action: "swap", Model: "b", From: "a", Result: hostapi.ResultFailed, Phase: "load", Error: "boom"}.String()
	want := `admin action (load) failed: swap a -> b by "Desk-PC" (abc, control) request r1: boom`
	if got != want {
		t.Fatalf("String() = %q, want %q", got, want)
	}
}
