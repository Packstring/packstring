package adminapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/packstring/packstring/internal/hostapi"
)

// Controller carries out model actions on the host's llama-swap. Model IDs
// reaching it have been checked against ModelIDs.
type Controller interface {
	// ModelIDs lists the models in the host's config right now.
	ModelIDs() ([]string, error)
	// Unload stops one model and returns when llama-swap has.
	Unload(ctx context.Context, id string) error
	// StartLoad asks llama-swap to start a model and returns once the
	// request is under way; done is called with the outcome later. It
	// returns hostapi.ErrAlreadyLoading, without calling done, if the model
	// is already loading.
	StartLoad(id string, done func(error)) error
}

// unloadTimeout keeps an unload inside the server's 15s write timeout.
const unloadTimeout = 12 * time.Second

// AuditRecord is one line of the agent's action audit.
type AuditRecord struct {
	Time        time.Time `json:"time"`
	DeviceID    string    `json:"deviceId"`
	DeviceLabel string    `json:"deviceLabel"`
	Scope       string    `json:"scope"`
	RequestID   string    `json:"requestId,omitempty"`
	Action      string    `json:"action,omitempty"`
	Model       string    `json:"model,omitempty"`
	From        string    `json:"from,omitempty"`
	// Result is accepted, ok, refused or failed. Background completions
	// of a load use the same request ID with Phase set.
	Result string `json:"result"`
	// Phase is empty for the request itself, "load" for a load finishing
	// later, and "rollback" for a swap reloading its "from" model.
	Phase string `json:"phase,omitempty"`
	Error string `json:"error,omitempty"`
}

// String is the record as one human-readable log line.
func (r AuditRecord) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "admin action")
	if r.Phase != "" {
		fmt.Fprintf(&b, " (%s)", r.Phase)
	}
	fmt.Fprintf(&b, " %s", r.Result)
	if r.Action != "" {
		fmt.Fprintf(&b, ": %s", r.Action)
	}
	if r.From != "" {
		fmt.Fprintf(&b, " %s ->", r.From)
	}
	if r.Model != "" {
		fmt.Fprintf(&b, " %s", r.Model)
	}
	fmt.Fprintf(&b, " by %q (%s, %s)", r.DeviceLabel, r.DeviceID, r.Scope)
	if r.RequestID != "" {
		fmt.Fprintf(&b, " request %s", r.RequestID)
	}
	if r.Error != "" {
		fmt.Fprintf(&b, ": %s", r.Error)
	}
	return b.String()
}

// AuditFile appends records as JSON lines, keeping one rotated copy.
type AuditFile struct {
	Path    string
	MaxSize int64
	mu      sync.Mutex
}

// DefaultAuditMaxSize is when AuditFile rotates to Path+".1".
const DefaultAuditMaxSize = 4 << 20

func (f *AuditFile) Write(record AuditRecord) error {
	if f == nil || f.Path == "" {
		return errors.New("audit file path is empty")
	}
	line, err := json.Marshal(record)
	if err != nil {
		return err
	}
	line = append(line, '\n')
	f.mu.Lock()
	defer f.mu.Unlock()
	limit := f.MaxSize
	if limit <= 0 {
		limit = DefaultAuditMaxSize
	}
	if info, err := os.Stat(f.Path); err == nil && info.Size()+int64(len(line)) > limit {
		if err := os.Rename(f.Path, f.Path+".1"); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(filepath.Dir(f.Path), 0o700); err != nil {
		return err
	}
	file, err := os.OpenFile(f.Path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	if _, err := file.Write(line); err != nil {
		_ = file.Close()
		return err
	}
	return file.Close()
}

func (a *Authority) record(device Device, request hostapi.ActionRequest, result, phase string, err error) {
	if a.audit == nil {
		return
	}
	rec := AuditRecord{Time: a.now().UTC(), DeviceID: device.ID, DeviceLabel: device.Label, Scope: device.Scope,
		RequestID: request.RequestID, Action: request.Action, Model: request.Model, From: request.From, Result: result, Phase: phase}
	if err != nil {
		rec.Error = trimText(err.Error(), 512)
	}
	a.audit(rec)
}

func (a *Authority) serveSession(w http.ResponseWriter, r *http.Request, device Device) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	session := hostapi.Session{DeviceID: device.ID, Label: device.Label, Scope: device.Scope, Actions: []string{}}
	if device.Scope == ScopeControl && a.control != nil {
		session.Actions = []string{hostapi.ActionLoad, hostapi.ActionUnload, hostapi.ActionSwap}
	}
	writeJSON(w, http.StatusOK, session)
}

// serveAction runs one model action for an authenticated device. Every
// outcome after authentication is audited, refusals included.
func (a *Authority) serveAction(w http.ResponseWriter, r *http.Request, device Device) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if a.control == nil {
		writeError(w, http.StatusNotImplemented, "this host doesn't offer model actions")
		return
	}
	var request hostapi.ActionRequest
	refuse := func(status int, err error) {
		a.record(device, request, hostapi.ResultRefused, "", err)
		writeError(w, status, err.Error())
	}
	if device.Scope != ScopeControl {
		refuse(http.StatusForbidden, fmt.Errorf("this device is paired with %s scope; on the host, run: packstring-agent grant %s control", device.Scope, device.ID))
		return
	}
	if mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mediaType != "application/json" {
		refuse(http.StatusUnsupportedMediaType, errors.New("the body must be application/json"))
		return
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, hostapi.MaxActionBody))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		request = hostapi.ActionRequest{}
		status := http.StatusBadRequest
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			status = http.StatusRequestEntityTooLarge
		}
		refuse(status, fmt.Errorf("invalid action request: %v", err))
		return
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		refuse(http.StatusBadRequest, errors.New("invalid action request: trailing data after the JSON object"))
		return
	}
	if err := request.Validate(); err != nil {
		refuse(http.StatusBadRequest, err)
		return
	}
	if !a.acting.TryLock() {
		refuse(http.StatusConflict, errors.New("another action is in progress on this host; try again in a moment"))
		return
	}
	defer a.acting.Unlock()
	ids, err := a.control.ModelIDs()
	if err != nil {
		a.record(device, request, hostapi.ResultFailed, "", err)
		if a.logError != nil {
			a.logError(r.URL.Path, err)
		}
		writeError(w, http.StatusInternalServerError, "couldn't read this host's models")
		return
	}
	for _, id := range []string{request.Model, request.From} {
		if id != "" && !slices.Contains(ids, id) {
			refuse(http.StatusNotFound, fmt.Errorf("model %q is not in this host's llama-swap config", id))
			return
		}
	}

	result := hostapi.ActionResult{RequestID: request.RequestID, Action: request.Action, Model: request.Model, From: request.From}
	fail := func(err error) {
		a.record(device, request, hostapi.ResultFailed, "", err)
		result.Result, result.Message = hostapi.ResultFailed, trimText(err.Error(), 512)
		writeJSON(w, http.StatusBadGateway, result)
	}
	// rollback reloads the model a failed swap unloaded, once.
	rollback := func() {
		done := func(err error) {
			if err == nil {
				a.record(device, request, hostapi.ResultOK, "rollback", nil)
			} else {
				a.record(device, request, hostapi.ResultFailed, "rollback", err)
			}
		}
		if err := a.control.StartLoad(request.From, done); err != nil && !errors.Is(err, hostapi.ErrAlreadyLoading) {
			done(err)
		}
	}
	// loaded audits a load's outcome, which arrives after the response.
	loaded := func(err error) {
		if err == nil {
			a.record(device, request, hostapi.ResultOK, "load", nil)
			return
		}
		a.record(device, request, hostapi.ResultFailed, "load", err)
		if request.Action == hostapi.ActionSwap {
			rollback()
		}
	}

	switch request.Action {
	case hostapi.ActionUnload:
		ctx, cancel := context.WithTimeout(r.Context(), unloadTimeout)
		defer cancel()
		if err := a.control.Unload(ctx, request.Model); err != nil {
			fail(err)
			return
		}
		a.record(device, request, hostapi.ResultOK, "", nil)
		result.Result = hostapi.ResultOK
		writeJSON(w, http.StatusOK, result)
		return
	case hostapi.ActionSwap:
		ctx, cancel := context.WithTimeout(r.Context(), unloadTimeout)
		defer cancel()
		if err := a.control.Unload(ctx, request.From); err != nil {
			fail(fmt.Errorf("unload %s: %w", request.From, err))
			return
		}
	}
	err = a.control.StartLoad(request.Model, loaded)
	switch {
	case errors.Is(err, hostapi.ErrAlreadyLoading):
		result.Message = request.Model + " is already loading"
	case err != nil:
		fail(err)
		if request.Action == hostapi.ActionSwap {
			rollback()
		}
		return
	}
	a.record(device, request, hostapi.ResultAccepted, "", nil)
	result.Result = hostapi.ResultAccepted
	writeJSON(w, http.StatusAccepted, result)
}

func trimText(s string, n int) string {
	s = strings.TrimSpace(s)
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return string(runes[:n]) + "…"
}
