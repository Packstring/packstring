package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/packstring/packstring/internal/adminapi"
	"github.com/packstring/packstring/internal/hostapi"
	"github.com/packstring/packstring/internal/secret"
	"github.com/packstring/packstring/internal/service"
)

const (
	adminClientKeyFile     = "admin-client-key.bin"
	adminClientCertFile    = "admin-client-cert.pem"
	adminClientCAFile      = "admin-client-ca.pem"
	adminClientPinFile     = "admin-host-fingerprint"
	adminClientAddressFile = "admin-address"
)

func runAdminEnroll(label string) error {
	if strings.TrimSpace(label) == "" {
		return errors.New("--admin-enroll needs a label")
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	publicKey, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		return err
	}
	dir, err := appDataDir()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client := service.NewWindowsClient()
	result, err := client.AdminEnroll(ctx, service.AdminEnrollmentRequest{Label: label, PublicKey: publicKey})
	if err != nil {
		return err
	}
	keyPEM, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return err
	}
	keyText := pemEncode("EC PRIVATE KEY", keyPEM)
	if err := (secret.File{Path: filepath.Join(dir, adminClientKeyFile), Purpose: "Packstring admin client key v1"}).Save(keyText); err != nil {
		return fmt.Errorf("save admin client key: %w", err)
	}
	for name, data := range map[string][]byte{
		adminClientCertFile:    result.Certificate,
		adminClientCAFile:      result.CACertificate,
		adminClientPinFile:     []byte(result.Fingerprint + "\n"),
		adminClientAddressFile: []byte(result.Listen + "\n"),
	} {
		if err := writeAdminFile(filepath.Join(dir, name), data); err != nil {
			return fmt.Errorf("save %s: %w", name, err)
		}
	}
	return json.NewEncoder(os.Stdout).Encode(result.Device)
}

func runAdminDevices() error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	devices, err := service.NewWindowsClient().AdminDevices(ctx)
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(devices)
}

func runAdminRevoke(id string) error {
	if strings.TrimSpace(id) == "" {
		return errors.New("--admin-revoke needs a device ID")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return service.NewWindowsClient().AdminRevoke(ctx, id)
}

func runAdminStatus(args ...[]string) error {
	var argv []string
	if len(args) > 0 {
		argv = args[0]
	}
	fs := flag.NewFlagSet("admin-status", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	target := addAdminTargetFlags(fs)
	if err := fs.Parse(argv); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("--admin-status has unexpected arguments")
	}
	dir, address, err := target.resolve()
	if err != nil {
		return err
	}
	return runAdminStatusAt(dir, address)
}

// adminTarget is the --host and --url pair the admin CLI flags share.
type adminTarget struct{ host, url *string }

func addAdminTargetFlags(fs *flag.FlagSet) adminTarget {
	return adminTarget{
		host: fs.String("host", "", "saved host ID or SSH host name"),
		url:  fs.String("url", "", "loopback HTTPS URL, usually an SSH tunnel"),
	}
}

// resolve finds the pairing directory and the admin API address: --url if
// given, else the pairing's saved address, else the default.
func (t adminTarget) resolve() (dir, address string, err error) {
	baseDir, err := appDataDir()
	if err != nil {
		return "", "", err
	}
	dir = baseDir
	if *t.host != "" {
		if dir, err = findSavedHost(baseDir, *t.host); err != nil {
			return "", "", err
		}
	}
	if *t.url != "" {
		if address, err = loopbackHTTPSAddress(*t.url); err != nil {
			return "", "", err
		}
		return dir, address, nil
	}
	address = adminapi.DefaultListen
	if b, readErr := os.ReadFile(filepath.Join(dir, adminClientAddressFile)); readErr == nil && strings.TrimSpace(string(b)) != "" {
		address = strings.TrimSpace(string(b))
	}
	return dir, address, nil
}

// runAdminAction sends one model action (load, unload or swap) to a paired
// host and prints the agent's answer. The device must have control scope
// there: packstring-agent grant <device-id> control.
func runAdminAction(argv []string) error {
	fs := flag.NewFlagSet("admin-action", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	target := addAdminTargetFlags(fs)
	action := fs.String("action", "", "load, unload or swap")
	model := fs.String("model", "", "model ID to load or unload (for swap, the one to load)")
	from := fs.String("from", "", "for swap, the model ID to unload first")
	if err := fs.Parse(argv); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("--admin-action has unexpected arguments")
	}
	request := hostapi.ActionRequest{RequestID: newAdminRequestID(), Action: *action, Model: *model, From: *from}
	if err := request.Validate(); err != nil {
		return err
	}
	dir, address, err := target.resolve()
	if err != nil {
		return err
	}
	conn, err := newAdminConn(dir)
	if err != nil {
		return err
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	result, err := conn.act(ctx, address, request)
	if err != nil {
		return err
	}
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetIndent("", "  ")
	return encoder.Encode(result)
}

// newAdminRequestID makes the ID the agent echoes and audits.
func newAdminRequestID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return "desk-" + hex.EncodeToString(b)
}

// act POSTs one model action. A refusal or llama-swap failure comes back as
// an error with the agent's message.
func (c *adminConn) act(ctx context.Context, address string, request hostapi.ActionRequest) (hostapi.ActionResult, error) {
	body, err := json.Marshal(request)
	if err != nil {
		return hostapi.ActionResult{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+address+hostapi.ActionsPath, bytes.NewReader(body))
	if err != nil {
		return hostapi.ActionResult{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.client.Do(req)
	if err != nil {
		return hostapi.ActionResult{}, err
	}
	defer resp.Body.Close()
	var answer struct {
		hostapi.ActionResult
		Error string `json:"error"`
	}
	decodeErr := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&answer)
	if resp.StatusCode >= 200 && resp.StatusCode < 300 && decodeErr == nil {
		return answer.ActionResult, nil
	}
	msg := resp.Status
	switch {
	case decodeErr != nil:
		msg += ": decode response: " + decodeErr.Error()
	case answer.Error != "":
		msg += ": " + answer.Error
	case answer.Message != "":
		msg += ": " + answer.Message
	}
	return answer.ActionResult, adminStatusError{msg}
}

// session reads the calling device's own scope. A host whose agent predates
// actions answers 404, which is reported as (nil, nil): view only.
func (c *adminConn) session(ctx context.Context, address string) (*hostapi.Session, error) {
	body, err := adminGet(ctx, c.client, "https://"+address+hostapi.SessionPath)
	if err != nil {
		if isAdminHTTPStatus(err) && strings.HasPrefix(err.Error(), "404 ") {
			return nil, nil
		}
		return nil, err
	}
	var session hostapi.Session
	if err := json.Unmarshal(body, &session); err != nil {
		return nil, fmt.Errorf("decode session: %w", err)
	}
	return &session, nil
}

func runAdminStatusAt(dir, address string) error {
	conn, err := newAdminConn(dir)
	if err != nil {
		return err
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	result, errs := conn.fetchAll(ctx, address)
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(result); err != nil {
		return err
	}
	if len(errs) > 0 {
		var failures []string
		for _, path := range adminEndpoints {
			if e, ok := errs[path]; ok {
				failures = append(failures, path+": "+e.Error())
			}
		}
		return errors.New("admin endpoints failed: " + strings.Join(failures, "; "))
	}
	return nil
}

// adminEndpoints are the read-only snapshots a paired host serves, in the
// order the CLI and the GUI read them.
var adminEndpoints = []string{hostapi.InfoPath, hostapi.HealthPath, hostapi.GPUsPath, hostapi.LanesPath, hostapi.ModelsPath, hostapi.LogsPath}

// errAdminFingerprint marks a TLS failure caused by the pinned fingerprint
// not matching, so callers can say "this isn't the host you paired with"
// instead of showing a raw handshake error.
var errAdminFingerprint = errors.New("admin host certificate fingerprint mismatch")

// adminConn is an mTLS client for one saved pairing: the desktop's client
// key and certificate, the host's CA, and the pinned server fingerprint.
// The CLI (--admin-status) and the GUI's RemoteHostsService both use it.
type adminConn struct {
	client    *http.Client
	transport *http.Transport
}

func newAdminConn(dir string) (*adminConn, error) {
	keyText, err := (secret.File{Path: filepath.Join(dir, adminClientKeyFile), Purpose: "Packstring admin client key v1"}).Load()
	if err != nil {
		return nil, fmt.Errorf("load admin client key: %w", err)
	}
	certPEM, err := os.ReadFile(filepath.Join(dir, adminClientCertFile))
	if err != nil {
		return nil, fmt.Errorf("load admin client certificate: %w", err)
	}
	caPEM, err := os.ReadFile(filepath.Join(dir, adminClientCAFile))
	if err != nil {
		return nil, fmt.Errorf("load admin host CA: %w", err)
	}
	pinned, err := os.ReadFile(filepath.Join(dir, adminClientPinFile))
	if err != nil {
		return nil, fmt.Errorf("load admin host fingerprint: %w", err)
	}
	pinnedFingerprint := strings.TrimSpace(string(pinned))
	if pinnedFingerprint == "" {
		return nil, errors.New("admin host fingerprint is empty")
	}
	keyPair, err := tls.X509KeyPair(certPEM, []byte(keyText))
	if err != nil {
		return nil, fmt.Errorf("admin client key pair: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		return nil, errors.New("admin host CA is invalid")
	}
	transport := &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: pool,
		Certificates: []tls.Certificate{keyPair}, ServerName: "127.0.0.1",
		VerifyConnection: func(state tls.ConnectionState) error {
			if len(state.PeerCertificates) == 0 {
				return errors.New("admin server sent no certificate")
			}
			if err := adminapi.VerifyServerFingerprint(state.PeerCertificates[0], pinnedFingerprint); err != nil {
				return fmt.Errorf("%w: %v", errAdminFingerprint, err)
			}
			return nil
		},
	}, TLSHandshakeTimeout: 10 * time.Second}
	return &adminConn{client: &http.Client{Transport: transport, Timeout: 10 * time.Second}, transport: transport}, nil
}

func (c *adminConn) Close() { c.transport.CloseIdleConnections() }

// fetchAll reads every endpoint even if one fails, so a single broken
// snapshot doesn't hide the state of the others. Info goes first: if it
// can't connect at all (tunnel down, TLS or pin failure), the rest would
// fail the same way, so they get its error. Otherwise the rest are read in
// parallel, so one slow endpoint doesn't add to the others' time.
func (c *adminConn) fetchAll(ctx context.Context, address string) (map[string]json.RawMessage, map[string]error) {
	result := map[string]json.RawMessage{}
	errs := map[string]error{}
	first := adminEndpoints[0]
	body, err := adminGet(ctx, c.client, "https://"+address+first)
	if err != nil {
		errs[first] = err
		if !isAdminHTTPStatus(err) {
			for _, path := range adminEndpoints[1:] {
				errs[path] = err
			}
			return result, errs
		}
	} else {
		result[first] = body
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	for _, path := range adminEndpoints[1:] {
		wg.Add(1)
		go func(path string) {
			defer wg.Done()
			body, err := adminGet(ctx, c.client, "https://"+address+path)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs[path] = err
				return
			}
			result[path] = body
		}(path)
	}
	wg.Wait()
	return result, errs
}

func findSavedHost(baseDir, name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", errors.New("--host needs a host ID or label")
	}
	hostsDir := filepath.Join(baseDir, "hosts")
	if validSavedHostID(name) {
		if info, err := os.Stat(filepath.Join(hostsDir, name)); err == nil && info.IsDir() {
			return filepath.Join(hostsDir, name), nil
		}
	}
	entries, err := os.ReadDir(hostsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return "", fmt.Errorf("saved host %q was not found", name)
		}
		return "", fmt.Errorf("find saved host: %w", err)
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		sshHost, readErr := os.ReadFile(filepath.Join(hostsDir, entry.Name(), "ssh-host"))
		if readErr == nil && strings.EqualFold(strings.TrimSpace(string(sshHost)), name) {
			return filepath.Join(hostsDir, entry.Name()), nil
		}
	}
	return "", fmt.Errorf("saved host %q was not found", name)
}

func loopbackHTTPSAddress(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return "", errors.New("--url must be an HTTPS loopback URL")
	}
	if err := adminapi.ValidateLoopbackAddress(u.Host); err != nil {
		return "", err
	}
	return u.Host, nil
}

// adminStatusError is a non-200 answer from the agent: the connection and
// TLS worked, only that one snapshot failed.
type adminStatusError struct{ msg string }

func (e adminStatusError) Error() string { return e.msg }

func isAdminHTTPStatus(err error) bool {
	var s adminStatusError
	return errors.As(err, &s)
}

func adminGet(ctx context.Context, client *http.Client, url string) (json.RawMessage, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		// The API's errors are {"error": "..."}; anything else (an HTML page
		// from something else on the port) still reports the status.
		var apiErr struct {
			Error string `json:"error"`
		}
		if json.NewDecoder(resp.Body).Decode(&apiErr) == nil && apiErr.Error != "" {
			return nil, adminStatusError{fmt.Sprintf("%s: %s", resp.Status, apiErr.Error)}
		}
		return nil, adminStatusError{resp.Status}
	}
	var body json.RawMessage
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, adminStatusError{fmt.Sprintf("%s: %v", resp.Status, err)}
	}
	return body, nil
}

func pemEncode(kind string, der []byte) string {
	return string(pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der}))
}

func writeAdminFile(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}
