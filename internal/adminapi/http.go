package adminapi

import (
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/packstring/packstring/internal/gpu"
	"github.com/packstring/packstring/internal/hostapi"
	"github.com/packstring/packstring/internal/power"
)

const (
	DefaultListen        = "127.0.0.1:8091"
	maxHeaderBytes       = 64 << 10
	readHeaderTimeoutSec = 5
)

type jsonError struct {
	Error string `json:"error"`
}

// NewHandler creates the unprotected router. It is useful for routing tests;
// production callers should use Authority.Handler so mTLS is enforced.
func NewHandler(agent hostapi.Agent) http.Handler { return newHandler(agent, nil) }

// newHandler is NewHandler with an optional log of snapshot failures.
func newHandler(agent hostapi.Agent, logError func(path string, err error)) http.Handler {
	mux := http.NewServeMux()
	route := func(path string, serve func(http.ResponseWriter, *http.Request) error) {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			if err := serve(w, r); err != nil && logError != nil {
				logError(path, err)
			}
		})
	}
	route(hostapi.InfoPath, func(w http.ResponseWriter, r *http.Request) error { return serveSnapshot(w, r, agent.Info) })
	route(hostapi.HealthPath, func(w http.ResponseWriter, r *http.Request) error { return serveSnapshot(w, r, agent.Health) })
	route(hostapi.GPUsPath, func(w http.ResponseWriter, r *http.Request) error { return serveSnapshot(w, r, agent.GPUs) })
	route(hostapi.LanesPath, func(w http.ResponseWriter, r *http.Request) error { return serveSnapshot(w, r, agent.Lanes) })
	route(hostapi.ModelsPath, func(w http.ResponseWriter, r *http.Request) error { return serveSnapshot(w, r, agent.Models) })
	route(hostapi.LogsPath, func(w http.ResponseWriter, r *http.Request) error { return serveSnapshot(w, r, agent.Logs) })
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Body != nil {
			defer r.Body.Close()
		}
		if r.Method != http.MethodGet {
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		if r.ContentLength > 0 || len(r.TransferEncoding) > 0 {
			writeError(w, http.StatusBadRequest, "request bodies are not accepted")
			return
		}
		if !isKnownPath(r.URL.Path) {
			writeError(w, http.StatusNotFound, "not found")
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func (a *Authority) Handler(agent hostapi.Agent) http.Handler {
	if a == nil || a.devices == nil {
		// Fail closed rather than panic if the authority wasn't built.
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			writeError(w, http.StatusServiceUnavailable, "admin authority is unavailable")
		})
	}
	public := newHandler(agent, a.logError)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || len(r.TLS.PeerCertificates) == 0 {
			writeError(w, http.StatusUnauthorized, "client certificate required")
			return
		}
		cert := r.TLS.PeerCertificates[0]
		device, err := a.devices.Authorize(CertificateFingerprint(cert.Raw), cert.SerialNumber.String(), a.now())
		if err != nil {
			status := http.StatusUnauthorized
			if errors.Is(err, ErrRevokedDevice) || errors.Is(err, ErrInvalidScope) {
				status = http.StatusForbidden
			}
			writeError(w, status, err.Error())
			return
		}
		switch r.URL.Path {
		case hostapi.SessionPath:
			w.Header().Set("Cache-Control", "no-store")
			a.serveSession(w, r, device)
		case hostapi.ActionsPath:
			w.Header().Set("Cache-Control", "no-store")
			if r.Body != nil {
				defer r.Body.Close()
			}
			a.serveAction(w, r, device)
		case hostapi.PowerPath:
			a.servePower(w, r, agent, device)
		default:
			public.ServeHTTP(w, r)
		}
	})
}

// Server bundles the bounded HTTP server and its TLS listener.
type Server struct {
	HTTP     *http.Server
	Listener net.Listener
}

func Listen(address string, authority *Authority, agent hostapi.Agent) (*Server, error) {
	if authority == nil {
		return nil, errors.New("admin authority is nil")
	}
	if err := ValidateLoopbackAddress(address); err != nil {
		return nil, err
	}
	tlsConfig, err := authority.identity.TLSConfig()
	if err != nil {
		return nil, err
	}
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return nil, fmt.Errorf("admin API listen on %s: %w", address, err)
	}
	server := &http.Server{Handler: authority.Handler(agent), TLSConfig: tlsConfig,
		ReadHeaderTimeout: readHeaderTimeoutSec * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 15 * time.Second,
		IdleTimeout: 30 * time.Second, MaxHeaderBytes: maxHeaderBytes}
	return &Server{HTTP: server, Listener: tls.NewListener(listener, tlsConfig)}, nil
}

func ValidateLoopbackAddress(address string) error {
	host, port, err := net.SplitHostPort(address)
	if err != nil || host == "" || port == "" {
		return errors.New("admin API listen address must be host:port")
	}
	portNumber, err := strconv.Atoi(port)
	if err != nil || portNumber < 0 || portNumber > 65535 {
		return errors.New("admin API listen port is invalid")
	}
	// An IP literal only: "localhost" is resolved through the hosts file,
	// which could point it somewhere other than loopback.
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		return errors.New("admin API listen address must be a loopback IP such as 127.0.0.1")
	}
	return nil
}

func isKnownPath(path string) bool {
	switch path {
	case hostapi.InfoPath, hostapi.HealthPath, hostapi.GPUsPath, hostapi.LanesPath, hostapi.ModelsPath, hostapi.LogsPath, hostapi.PowerPath:
		return true
	default:
		return false
	}
}

type powerAgent interface {
	PowerSnapshot() (power.Snapshot, error)
	SetPower(power.SetRequest) (power.Device, error)
	RestorePower(gpu.Identity) error
}

func (a *Authority) servePower(w http.ResponseWriter, r *http.Request, agent hostapi.Agent, device Device) {
	if r.Body != nil {
		defer r.Body.Close()
	}
	controller, ok := agent.(powerAgent)
	if !ok {
		writeError(w, http.StatusNotImplemented, "power control is unavailable")
		return
	}
	switch r.Method {
	case http.MethodGet:
		snapshot, err := controller.PowerSnapshot()
		if err != nil {
			writeError(w, http.StatusInternalServerError, "power snapshot unavailable")
			return
		}
		writeJSON(w, http.StatusOK, snapshot)
	case http.MethodPost:
		if device.Scope != ScopeControl {
			writeError(w, http.StatusForbidden, "control scope is required for power changes")
			return
		}
		var body struct {
			Action   string           `json:"action"`
			Request  power.SetRequest `json:"request"`
			Identity gpu.Identity     `json:"identity"`
		}
		if r.Body == nil || json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&body) != nil {
			writeError(w, http.StatusBadRequest, "invalid power request")
			return
		}
		if body.Action == "restore" {
			if body.Identity.Name == "" {
				writeError(w, http.StatusBadRequest, "power identity is required")
				return
			}
			if err := controller.RestorePower(body.Identity); err != nil {
				writeError(w, http.StatusInternalServerError, "could not restore stock power limit")
				return
			}
			writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
			return
		}
		if body.Action != "set" || body.Request.Identity.Name == "" || body.Request.Watts <= 0 {
			writeError(w, http.StatusBadRequest, "a GPU identity and positive power limit are required")
			return
		}
		row, err := controller.SetPower(body.Request)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "could not apply power limit")
			return
		}
		writeJSON(w, http.StatusOK, row)
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func serveSnapshot[T any](w http.ResponseWriter, r *http.Request, load func() (T, error)) error {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return nil
	}
	value, err := load()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "snapshot unavailable")
		return err
	}
	writeJSON(w, http.StatusOK, value)
	return nil
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeError(w http.ResponseWriter, status int, message string) {
	if strings.TrimSpace(message) == "" {
		message = http.StatusText(status)
	}
	writeJSON(w, status, jsonError{Error: message})
}
