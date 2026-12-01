package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/packstring/packstring/internal/adminapi"
	"github.com/packstring/packstring/internal/hostapi"
	"github.com/packstring/packstring/internal/procs"
)

// SavedHost is one pairing under %APPDATA%\Packstring\hosts\<id>.
type SavedHost struct {
	ID string `json:"id"`
	// Label is the host's own name, as its agent last reported it, else the
	// SSH alias. (device-label is this PC's name on the host, not the host's.)
	Label   string `json:"label"`
	SSHHost string `json:"sshHost"`
	// Address is the agent's admin API on the host's own loopback.
	Address string `json:"address"`
	// Problem says why this pairing can't be read (missing files), if so.
	Problem string `json:"problem,omitempty"`
}

// Remote error kinds, so the GUI can word its hint without parsing text.
const (
	RemoteErrSSHMissing  = "ssh-missing"
	RemoteErrTunnel      = "tunnel"
	RemoteErrUnreachable = "unreachable"
	RemoteErrFingerprint = "fingerprint"
	RemoteErrPairing     = "pairing"
)

// RemoteSnapshot is everything the host view shows. A section is
// nil when its endpoint failed; Errors says why, keyed by section name.
type RemoteSnapshot struct {
	HostID    string          `json:"hostId"`
	FetchedAt time.Time       `json:"fetchedAt"`
	Info      *hostapi.Info   `json:"info"`
	Health    *hostapi.Health `json:"health"`
	GPUs      *hostapi.GPUs   `json:"gpus"`
	Lanes     *hostapi.Lanes  `json:"lanes"`
	Models    *hostapi.Models `json:"models"`
	Logs      *hostapi.Logs   `json:"logs"`
	// Session is this PC's own pairing on the host: its scope says whether
	// the view offers load, unload and swap. Nil for an agent that predates
	// actions (view only).
	Session *hostapi.Session  `json:"session"`
	Errors  map[string]string `json:"errors,omitempty"`
	// Error is set when nothing could be read; ErrorKind classifies it.
	Error     string `json:"error,omitempty"`
	ErrorKind string `json:"errorKind,omitempty"`
}

// remoteError carries a user-facing message plus its kind.
type remoteError struct {
	kind string
	msg  string
}

func (e *remoteError) Error() string { return e.msg }

// tunnel is a local port that reaches the host's admin API.
type tunnel interface {
	LocalAddress() string
	// Done is closed when the tunnel has stopped by itself.
	Done() <-chan struct{}
	Close()
}

type remoteSession struct {
	mu       sync.Mutex // serializes tunnel setup and fetches for one host
	tunnel   tunnel
	conn     *adminConn
	lastUsed time.Time
	// retired is set once Close has taken the session out of the map, so a
	// Snapshot that was waiting on it starts a fresh one instead of opening
	// a tunnel nobody would close.
	retired bool
}

// RemoteHostsService gives the GUI a view of paired hosts, and model actions
// on hosts that granted this PC control. Each
// host's admin API listens only on the host's loopback, so the service opens
// an SSH local forward (ssh -N -L) on a free local port the first time the
// view asks for that host, reuses it while the view keeps polling, and
// closes it when the view calls Close, after idleTimeout without a request,
// or when the app quits.
type RemoteHostsService struct {
	baseDir     func() (string, error)
	openTunnel  func(ctx context.Context, sshHost, remoteAddr string) (tunnel, error)
	newConn     func(dir string) (*adminConn, error)
	idleTimeout time.Duration
	now         func() time.Time

	mu       sync.Mutex
	sessions map[string]*remoteSession
	reaper   chan struct{}
}

func NewRemoteHostsService() *RemoteHostsService {
	return &RemoteHostsService{baseDir: appDataDir, openTunnel: openSSHTunnel, newConn: newAdminConn,
		idleTimeout: 45 * time.Second, now: time.Now}
}

// List returns the saved pairings, sorted by label.
func (s *RemoteHostsService) List() ([]SavedHost, error) {
	base, err := s.baseDir()
	if err != nil {
		return nil, err
	}
	return listSavedHosts(filepath.Join(base, "hosts"))
}

func listSavedHosts(hostsDir string) ([]SavedHost, error) {
	entries, err := os.ReadDir(hostsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return []SavedHost{}, nil
		}
		return nil, fmt.Errorf("read saved hosts: %w", err)
	}
	hosts := []SavedHost{}
	for _, entry := range entries {
		if !entry.IsDir() || !validSavedHostID(entry.Name()) {
			continue
		}
		hosts = append(hosts, readSavedHost(filepath.Join(hostsDir, entry.Name()), entry.Name()))
	}
	sort.Slice(hosts, func(i, j int) bool {
		a, b := strings.ToLower(hosts[i].Label), strings.ToLower(hosts[j].Label)
		if a != b {
			return a < b
		}
		return hosts[i].ID < hosts[j].ID
	})
	return hosts, nil
}

func readSavedHost(dir, id string) SavedHost {
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(b))
	}
	h := SavedHost{ID: id, Label: read(hostNameFile), SSHHost: read("ssh-host"), Address: read(adminClientAddressFile)}
	if h.Address == "" {
		h.Address = adminapi.DefaultListen
	}
	if h.Label == "" {
		h.Label = h.SSHHost
	}
	if h.Label == "" {
		h.Label = id[:8]
	}
	var missing []string
	for _, name := range []string{adminClientKeyFile, adminClientCertFile, adminClientCAFile, adminClientPinFile} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			missing = append(missing, name)
		}
	}
	switch {
	case h.SSHHost == "":
		h.Problem = "This pairing has no SSH host saved; pair it again with --admin-enroll-ssh."
	case len(missing) > 0:
		h.Problem = "This pairing is incomplete (missing " + strings.Join(missing, ", ") + "); pair it again."
	case adminapi.ValidateLoopbackAddress(h.Address) != nil:
		h.Problem = "This pairing's admin address " + strconv.Quote(h.Address) + " isn't a loopback address."
	}
	return h
}

// hostNameFile keeps the host's own name, so the host picker can show it
// without connecting.
const hostNameFile = "host-name"

// cleanHostName makes an agent-reported name safe to show: printable, one
// line, at most 64 characters.
func cleanHostName(name string) string {
	name = strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return -1
	}, name)
	name = strings.TrimSpace(name)
	if r := []rune(name); len(r) > 64 {
		name = strings.TrimSpace(string(r[:64]))
	}
	return name
}

// rememberHostName saves the host's reported name when it changed. Failing
// to save only costs the nicer label, so errors are ignored.
func rememberHostName(dir, current, reported string) {
	if name := cleanHostName(reported); name != "" && name != current {
		_ = writeAdminFile(filepath.Join(dir, hostNameFile), []byte(name+"\n"))
	}
}

// Snapshot reads every endpoint of a saved host, opening its SSH tunnel if
// needed. Problems are reported in the snapshot, not as an error, so the view
// keeps showing what it can; only an unknown host ID is an error.
// savedHostDir finds a pairing directory and reads it.
func (s *RemoteHostsService) savedHostDir(hostID string) (string, SavedHost, error) {
	if !validSavedHostID(hostID) {
		return "", SavedHost{}, errors.New("invalid host ID")
	}
	base, err := s.baseDir()
	if err != nil {
		return "", SavedHost{}, err
	}
	dir := filepath.Join(base, "hosts", hostID)
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return "", SavedHost{}, fmt.Errorf("saved host %s was not found", hostID)
	}
	return dir, readSavedHost(dir, hostID), nil
}

// lockSession returns the host's live session, locked, and marks it used.
func (s *RemoteHostsService) lockSession(hostID string) *remoteSession {
	var session *remoteSession
	for {
		session = s.session(hostID)
		session.mu.Lock()
		if !session.retired {
			break
		}
		session.mu.Unlock()
	}
	session.lastUsed = s.now()
	s.startReaper()
	return session
}

func (s *RemoteHostsService) Snapshot(hostID string) (RemoteSnapshot, error) {
	dir, host, err := s.savedHostDir(hostID)
	if err != nil {
		return RemoteSnapshot{}, err
	}
	snap := RemoteSnapshot{HostID: hostID}
	if host.Problem != "" {
		snap.Error, snap.ErrorKind = host.Problem, RemoteErrPairing
		snap.FetchedAt = s.now()
		return snap, nil
	}

	session := s.lockSession(hostID)
	defer session.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	// One retry: an SSH connection that dropped since the last poll (laptop
	// slept, network changed) is reopened once rather than reported.
	for attempt := 0; attempt < 2; attempt++ {
		if err := s.ensureOpen(ctx, session, dir, host); err != nil {
			s.fail(&snap, err)
			break
		}
		result, errs := session.conn.fetchAll(ctx, session.tunnel.LocalAddress())
		infoErr := errs[hostapi.InfoPath]
		if len(result) == 0 && infoErr != nil && isAdminHTTPStatus(infoErr) && strings.HasPrefix(infoErr.Error(), "403 ") {
			s.fail(&snap, &remoteError{kind: RemoteErrPairing, msg: "The agent on " + host.Label + " refused this PC: its pairing was revoked there. Pair again to see this host. Detail: " + infoErr.Error()})
			break
		}
		if len(result) == 0 && infoErr != nil && !isAdminHTTPStatus(infoErr) {
			err := infoErr
			if attempt == 0 && tunnelDone(session.tunnel) {
				session.closeLocked()
				continue
			}
			s.fail(&snap, classifyAdminError(err, host))
			break
		}
		snap.fill(result, errs)
		if snap.Info != nil {
			rememberHostName(dir, host.Label, snap.Info.DisplayName)
		}
		if own, err := session.conn.session(ctx, session.tunnel.LocalAddress()); err != nil {
			if snap.Errors == nil {
				snap.Errors = map[string]string{}
			}
			snap.Errors["session"] = err.Error()
		} else {
			snap.Session = own
		}
		break
	}
	snap.FetchedAt = s.now()
	return snap, nil
}

// Act asks a paired host to load, unload or swap a model: action is
// "load", "unload" or "swap"; from is the model a swap unloads first. The
// host checks this PC's scope and the model IDs itself. A load returns once
// llama-swap has started it ("accepted"); the next Snapshot shows progress.
func (s *RemoteHostsService) Act(hostID, action, model, from string) (hostapi.ActionResult, error) {
	request := hostapi.ActionRequest{RequestID: newAdminRequestID(), Action: action, Model: model, From: from}
	if err := request.Validate(); err != nil {
		return hostapi.ActionResult{}, err
	}
	dir, host, err := s.savedHostDir(hostID)
	if err != nil {
		return hostapi.ActionResult{}, err
	}
	if host.Problem != "" {
		return hostapi.ActionResult{}, errors.New(host.Problem)
	}
	session := s.lockSession(hostID)
	defer session.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	if err := s.ensureOpen(ctx, session, dir, host); err != nil {
		return hostapi.ActionResult{}, err
	}
	// No retry: if the tunnel dropped mid-request the action may have run.
	// Load and unload are idempotent, so the user can repeat it once the
	// next snapshot shows the real state.
	result, err := session.conn.act(ctx, session.tunnel.LocalAddress(), request)
	if err != nil && !isAdminHTTPStatus(err) {
		return result, classifyAdminError(err, host)
	}
	return result, err
}

// Close stops the host's tunnel, if any. The view calls it when it is hidden.
func (s *RemoteHostsService) Close(hostID string) {
	s.mu.Lock()
	session := s.sessions[hostID]
	delete(s.sessions, hostID)
	s.mu.Unlock()
	if session != nil {
		session.mu.Lock()
		session.retired = true
		session.closeLocked()
		session.mu.Unlock()
	}
}

// CloseAll stops every tunnel.
func (s *RemoteHostsService) CloseAll() {
	s.mu.Lock()
	sessions := s.sessions
	s.sessions = nil
	if s.reaper != nil {
		close(s.reaper)
		s.reaper = nil
	}
	s.mu.Unlock()
	for _, session := range sessions {
		session.mu.Lock()
		session.retired = true
		session.closeLocked()
		session.mu.Unlock()
	}
}

// ServiceShutdown closes the tunnels when the app quits.
func (s *RemoteHostsService) ServiceShutdown() error {
	s.CloseAll()
	return nil
}

func (s *RemoteHostsService) session(hostID string) *remoteSession {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sessions == nil {
		s.sessions = map[string]*remoteSession{}
	}
	session := s.sessions[hostID]
	if session == nil {
		session = &remoteSession{}
		s.sessions[hostID] = session
	}
	return session
}

func (s *RemoteHostsService) ensureOpen(ctx context.Context, session *remoteSession, dir string, host SavedHost) error {
	if session.tunnel != nil && tunnelDone(session.tunnel) {
		session.closeLocked()
	}
	if session.conn == nil {
		conn, err := s.newConn(dir)
		if err != nil {
			return &remoteError{kind: RemoteErrPairing, msg: "Couldn't load this PC's pairing for " + host.Label + ": " + err.Error()}
		}
		session.conn = conn
	}
	if session.tunnel == nil {
		t, err := s.openTunnel(ctx, host.SSHHost, host.Address)
		if err != nil {
			return err
		}
		session.tunnel = t
	}
	return nil
}

func (s *RemoteSnapshot) fill(result map[string]json.RawMessage, errs map[string]error) {
	s.Errors = map[string]string{}
	decode := func(path, name string, into any) bool {
		if e, ok := errs[path]; ok {
			s.Errors[name] = e.Error()
			return false
		}
		if err := json.Unmarshal(result[path], into); err != nil {
			s.Errors[name] = "decode: " + err.Error()
			return false
		}
		return true
	}
	var info hostapi.Info
	if decode(hostapi.InfoPath, "info", &info) {
		s.Info = &info
	}
	var health hostapi.Health
	if decode(hostapi.HealthPath, "health", &health) {
		s.Health = &health
	}
	var gpus hostapi.GPUs
	if decode(hostapi.GPUsPath, "gpus", &gpus) {
		s.GPUs = &gpus
	}
	var lanes hostapi.Lanes
	if decode(hostapi.LanesPath, "lanes", &lanes) {
		s.Lanes = &lanes
	}
	var models hostapi.Models
	if decode(hostapi.ModelsPath, "models", &models) {
		s.Models = &models
	}
	var logs hostapi.Logs
	if decode(hostapi.LogsPath, "logs", &logs) {
		s.Logs = &logs
	}
	if len(s.Errors) == 0 {
		s.Errors = nil
	}
}

func (s *RemoteHostsService) fail(snap *RemoteSnapshot, err error) {
	var re *remoteError
	if errors.As(err, &re) {
		snap.Error, snap.ErrorKind = re.msg, re.kind
		return
	}
	snap.Error, snap.ErrorKind = err.Error(), RemoteErrUnreachable
}

// classifyAdminError turns a failed first request into a message that says
// what to check.
func classifyAdminError(err error, host SavedHost) error {
	if err == nil {
		return &remoteError{kind: RemoteErrUnreachable, msg: "The host returned nothing."}
	}
	text := err.Error()
	switch {
	case errors.Is(err, errAdminFingerprint):
		return &remoteError{kind: RemoteErrFingerprint, msg: "The agent on " + host.Label + " presented a different certificate from the one saved when this PC paired with it, so Packstring didn't trust it. If the agent was reinstalled, pair again; otherwise something else is answering on " + host.Address + "."}
	case strings.Contains(text, "certificate required"), strings.Contains(text, "bad certificate"), strings.Contains(text, "unknown certificate"), strings.Contains(text, "certificate signed by unknown authority"):
		return &remoteError{kind: RemoteErrPairing, msg: "The agent on " + host.Label + " didn't accept this PC's pairing (it may have been revoked or the agent reinstalled). Pair again. Detail: " + text}
	case errors.Is(err, context.DeadlineExceeded) || strings.Contains(text, "Client.Timeout") || strings.Contains(text, "timeout"):
		return &remoteError{kind: RemoteErrUnreachable, msg: "The agent on " + host.Label + " didn't answer in time. Detail: " + text}
	default:
		// Through ssh -L a closed remote port shows up locally as an EOF or
		// reset: SSH itself is fine, the agent isn't listening.
		return &remoteError{kind: RemoteErrUnreachable, msg: "SSH connected to " + host.SSHHost + ", but nothing answered on " + host.Address + " there. Is packstring-agent running? Detail: " + text}
	}
}

func (r *remoteSession) closeLocked() {
	if r.tunnel != nil {
		r.tunnel.Close()
		r.tunnel = nil
	}
	if r.conn != nil {
		r.conn.Close()
		r.conn = nil
	}
}

func tunnelDone(t tunnel) bool {
	select {
	case <-t.Done():
		return true
	default:
		return false
	}
}

// startReaper closes tunnels nobody has polled for idleTimeout, in case the
// view never calls Close (a reload, a crash in the page).
func (s *RemoteHostsService) startReaper() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.reaper != nil || s.idleTimeout <= 0 {
		return
	}
	stop := make(chan struct{})
	s.reaper = stop
	interval := s.idleTimeout / 3
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				s.reapIdle()
			}
		}
	}()
}

func (s *RemoteHostsService) reapIdle() {
	// Idle sessions are retired and taken out of the map while both locks
	// are held, so a Snapshot can't pick one up between the check and the
	// close; one already waiting on it sees retired and starts a fresh one.
	// The tunnels are closed after s.mu is released, so waiting for ssh to
	// exit doesn't hold up other hosts.
	s.mu.Lock()
	var idle []*remoteSession
	for id, session := range s.sessions {
		// TryLock: a session that is busy fetching is in use, not idle.
		if !session.mu.TryLock() {
			continue
		}
		if s.now().Sub(session.lastUsed) > s.idleTimeout {
			session.retired = true
			delete(s.sessions, id)
			idle = append(idle, session) // still locked
			continue
		}
		session.mu.Unlock()
	}
	s.mu.Unlock()
	for _, session := range idle {
		session.closeLocked()
		session.mu.Unlock()
	}
}

// ---- SSH tunnel ------------------------------------------------------------

var errSSHMissing = &remoteError{kind: RemoteErrSSHMissing, msg: "Packstring couldn't find ssh. Install the Windows OpenSSH Client (Settings > System > Optional features) and make sure ssh.exe is on PATH."}

var sshLookPath = exec.LookPath

type sshTunnel struct {
	local   string
	cmd     *exec.Cmd
	done    chan struct{}
	stderr  *boundedBuffer
	release func()
	once    sync.Once
}

func (t *sshTunnel) LocalAddress() string  { return t.local }
func (t *sshTunnel) Done() <-chan struct{} { return t.done }
func (t *sshTunnel) Close() {
	t.once.Do(func() {
		if t.release != nil {
			t.release()
		}
		if t.cmd.Process != nil {
			_ = t.cmd.Process.Kill()
		}
		<-t.done
	})
}

// sshTunnelArgs builds the ssh command line. BatchMode stops ssh waiting for
// a password nobody can type (the GUI has no console), and
// ExitOnForwardFailure makes a taken local port an error, not a silent tunnel
// that forwards nothing.
func sshTunnelArgs(sshHost string, localPort int, remoteAddr string) []string {
	return []string{"-N", "-T",
		"-o", "BatchMode=yes",
		"-o", "ExitOnForwardFailure=yes",
		"-o", "ConnectTimeout=10",
		"-o", "ServerAliveInterval=15",
		"-o", "ServerAliveCountMax=2",
		"-L", "127.0.0.1:" + strconv.Itoa(localPort) + ":" + remoteAddr,
		sshHost}
}

func openSSHTunnel(ctx context.Context, sshHost, remoteAddr string) (tunnel, error) {
	if strings.TrimSpace(sshHost) == "" || strings.HasPrefix(sshHost, "-") || strings.ContainsAny(sshHost, "\r\n\t ") {
		return nil, &remoteError{kind: RemoteErrPairing, msg: "The saved SSH host " + strconv.Quote(sshHost) + " is invalid."}
	}
	if err := adminapi.ValidateLoopbackAddress(remoteAddr); err != nil {
		return nil, &remoteError{kind: RemoteErrPairing, msg: err.Error()}
	}
	sshPath, err := sshLookPath("ssh")
	if err != nil {
		return nil, errSSHMissing
	}
	var lastErr error
	// Two tries: the free port can be taken between picking and ssh binding.
	for attempt := 0; attempt < 2; attempt++ {
		port, err := freeLocalPort()
		if err != nil {
			return nil, &remoteError{kind: RemoteErrTunnel, msg: "Couldn't find a free local port: " + err.Error()}
		}
		t, err := startSSHTunnel(ctx, sshPath, sshHost, port, remoteAddr)
		if err == nil {
			return t, nil
		}
		lastErr = err
		if ctx.Err() != nil || !strings.Contains(err.Error(), "forwarding") {
			break
		}
	}
	return nil, lastErr
}

func freeLocalPort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}

func startSSHTunnel(ctx context.Context, sshPath, sshHost string, port int, remoteAddr string) (*sshTunnel, error) {
	cmd := exec.Command(sshPath, sshTunnelArgs(sshHost, port, remoteAddr)...)
	procs.HideWindow(cmd)
	stderr := &boundedBuffer{max: 4096}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		return nil, &remoteError{kind: RemoteErrSSHMissing, msg: "Couldn't start ssh: " + err.Error()}
	}
	t := &sshTunnel{local: "127.0.0.1:" + strconv.Itoa(port), cmd: cmd, done: make(chan struct{}), stderr: stderr}
	if release, err := procs.KillOnClose(cmd.Process); err == nil {
		t.release = release
	}
	go func() {
		_ = cmd.Wait()
		close(t.done)
	}()
	// ssh listens on the local port only after it has authenticated and set
	// up the forward, so a successful dial means the tunnel is ready.
	deadline := time.NewTimer(25 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(150 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-t.done:
			t.Close()
			msg := strings.TrimSpace(stderr.String())
			if msg == "" {
				msg = "ssh exited with " + cmd.ProcessState.String()
			}
			return nil, &remoteError{kind: RemoteErrTunnel, msg: "SSH to " + sshHost + " failed: " + msg}
		case <-ctx.Done():
			t.Close()
			return nil, &remoteError{kind: RemoteErrTunnel, msg: "SSH to " + sshHost + " was cancelled."}
		case <-deadline.C:
			t.Close()
			return nil, &remoteError{kind: RemoteErrTunnel, msg: "SSH to " + sshHost + " didn't open the tunnel within 25 seconds. " + strings.TrimSpace(stderr.String())}
		case <-tick.C:
			c, err := net.DialTimeout("tcp", t.local, 300*time.Millisecond)
			if err == nil {
				_ = c.Close()
				return t, nil
			}
		}
	}
}

// boundedBuffer keeps the first max bytes of ssh's stderr for error messages.
type boundedBuffer struct {
	mu  sync.Mutex
	max int
	b   []byte
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if room := b.max - len(b.b); room > 0 {
		if len(p) < room {
			room = len(p)
		}
		b.b = append(b.b, p[:room]...)
	}
	return len(p), nil
}

func (b *boundedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.b)
}
