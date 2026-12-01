package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/packstring/packstring/internal/adminapi"
	"github.com/packstring/packstring/internal/hostapi"
)

type remoteTestAgent struct{}

func meta() hostapi.SnapshotMeta {
	return hostapi.SnapshotMeta{HostID: hostID, AgentVersion: "0.1.25", ObservedAt: time.Now(), SnapshotGeneration: 1}
}

func (remoteTestAgent) Info() (hostapi.Info, error) {
	return hostapi.Info{SnapshotMeta: meta(), DisplayName: "GPU-Host", OS: "linux", APIMin: 1, APIMax: 1}, nil
}
func (remoteTestAgent) Health() (hostapi.Health, error) {
	return hostapi.Health{SnapshotMeta: meta(), Agent: hostapi.StateHealthy, LlamaSwap: hostapi.StateHealthy}, nil
}
func (remoteTestAgent) GPUs() (hostapi.GPUs, error) {
	return hostapi.GPUs{SnapshotMeta: meta(), GPUs: []hostapi.GPU{{ID: "gpu0", Name: "NVIDIA GeForce RTX 3060", Vendor: "nvidia", TotalMiB: 12288, Available: true}}}, nil
}
func (remoteTestAgent) Lanes() (hostapi.Lanes, error) {
	return hostapi.Lanes{SnapshotMeta: meta(), Lanes: []hostapi.Lane{{GPU: hostapi.GPURef{ID: "gpu0", Name: "NVIDIA GeForce RTX 3060"},
		Models: []hostapi.LaneModel{{ID: "gemma4-12b", State: "ready"}}}}}, nil
}
func (remoteTestAgent) Models() (hostapi.Models, error) {
	return hostapi.Models{SnapshotMeta: meta(), Models: []hostapi.Model{{ID: "gemma4-12b", Status: hostapi.ModelReady}}}, nil
}
func (remoteTestAgent) Logs() (hostapi.Logs, error) {
	return hostapi.Logs{}, errors.New("log store broken")
}

// fakeTunnel stands in for ssh -L: it "forwards" to a local address.
type fakeTunnel struct {
	addr   string
	done   chan struct{}
	closed bool
	mu     sync.Mutex
}

func newFakeTunnel(addr string) *fakeTunnel {
	return &fakeTunnel{addr: addr, done: make(chan struct{})}
}
func (f *fakeTunnel) LocalAddress() string  { return f.addr }
func (f *fakeTunnel) Done() <-chan struct{} { return f.done }
func (f *fakeTunnel) Close() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.closed {
		f.closed = true
		close(f.done)
	}
}
func (f *fakeTunnel) isClosed() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.closed }

// pairedHost starts a real mTLS agent API on loopback and saves a pairing for
// it under base/hosts/<hostID>, as runAdminEnrollSSH would.
func pairedHost(t *testing.T, base string) (authority *adminapi.Authority, serverAddr string, deviceID string) {
	t.Helper()
	return pairedHostWith(t, base, nil)
}

// pairedHostWith is pairedHost with a hook to configure the authority (a
// controller, say) before it starts listening.
func pairedHostWith(t *testing.T, base string, setup func(*adminapi.Authority)) (authority *adminapi.Authority, serverAddr string, deviceID string) {
	t.Helper()
	authority, err := adminapi.NewAuthority(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if setup != nil {
		setup(authority)
	}
	server, err := adminapi.Listen("127.0.0.1:0", authority, remoteTestAgent{})
	if err != nil {
		t.Fatal(err)
	}
	go server.HTTP.Serve(server.Listener)
	t.Cleanup(func() { server.HTTP.Close() })

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	publicKey, _ := x509.MarshalPKIXPublicKey(&key.PublicKey)
	enrollment, err := authority.Enroll("Desk", nil, publicKey)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, _ := x509.MarshalECPrivateKey(key)
	dir := filepath.Join(base, "hosts", hostID)
	if err := saveSSHAdminKey(filepath.Join(dir, adminClientKeyFile), pemEncode("EC PRIVATE KEY", keyDER)); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{
		adminClientCertFile:    string(enrollment.Certificate),
		adminClientCAFile:      string(enrollment.CACertificate),
		adminClientPinFile:     enrollment.Fingerprint + "\n",
		adminClientAddressFile: adminapi.DefaultListen + "\n",
		"device-label":         "Desk-PC\n",
		"ssh-host":             "gpu-host-ssh\n",
	} {
		if err := writeAdminFile(filepath.Join(dir, name), []byte(data)); err != nil {
			t.Fatal(err)
		}
	}
	return authority, server.Listener.Addr().String(), enrollment.Device.ID
}

type tunnelLog struct {
	mu      sync.Mutex
	opened  []*fakeTunnel
	sshHost []string
	remote  []string
}

func (l *tunnelLog) count() int { l.mu.Lock(); defer l.mu.Unlock(); return len(l.opened) }

func testRemoteService(base, target string, log *tunnelLog) *RemoteHostsService {
	s := NewRemoteHostsService()
	s.baseDir = func() (string, error) { return base, nil }
	s.idleTimeout = 0
	s.openTunnel = func(_ context.Context, sshHost, remote string) (tunnel, error) {
		t := newFakeTunnel(target)
		log.mu.Lock()
		log.opened = append(log.opened, t)
		log.sshHost = append(log.sshHost, sshHost)
		log.remote = append(log.remote, remote)
		log.mu.Unlock()
		return t, nil
	}
	return s
}

func TestListSavedHosts(t *testing.T) {
	base := t.TempDir()
	hosts := filepath.Join(base, "hosts")
	if got, err := listSavedHosts(hosts); err != nil || len(got) != 0 {
		t.Fatalf("missing hosts dir = %v, %v; want empty", got, err)
	}
	complete := filepath.Join(hosts, "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb")
	for name, data := range map[string]string{
		adminClientKeyFile: "k", adminClientCertFile: "c", adminClientCAFile: "a", adminClientPinFile: "fp\n",
		"device-label": "this pc\n", hostNameFile: "zeta box\n", "ssh-host": "zeta\n",
	} {
		_ = writeAdminFile(filepath.Join(complete, name), []byte(data))
	}
	// No ssh-host or label: an older local pairing copied here, say.
	partial := filepath.Join(hosts, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	_ = writeAdminFile(filepath.Join(partial, adminClientPinFile), []byte("fp"))
	// Not host IDs: ignored.
	_ = os.MkdirAll(filepath.Join(hosts, "not-a-host"), 0o700)
	_ = os.WriteFile(filepath.Join(hosts, "cccccccccccccccccccccccccccccccc"), []byte("file"), 0o600)

	got, err := listSavedHosts(hosts)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("hosts = %+v, want 2", got)
	}
	// Sorted by label: the partial one falls back to its ID prefix "aaaaaaaa".
	if got[0].ID != "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" || got[0].Label != "aaaaaaaa" || !strings.Contains(got[0].Problem, "no SSH host") {
		t.Errorf("partial host = %+v", got[0])
	}
	if got[1].Label != "zeta box" || got[1].SSHHost != "zeta" || got[1].Address != adminapi.DefaultListen || got[1].Problem != "" {
		t.Errorf("complete host = %+v", got[1])
	}
}

func TestCleanHostName(t *testing.T) {
	for in, want := range map[string]string{
		"  gpu-host \n":                         "gpu-host",
		"evil" + string([]byte{0x1b}) + "[2Jname": "evil[2Jname",
		strings.Repeat("é", 70):                   strings.Repeat("é", 64),
		"\t\r\n":                                  "",
	} {
		if got := cleanHostName(in); got != want {
			t.Errorf("cleanHostName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRemoteSnapshotOverTunnel(t *testing.T) {
	base := t.TempDir()
	_, addr, _ := pairedHost(t, base)
	log := &tunnelLog{}
	s := testRemoteService(base, addr, log)
	t.Cleanup(s.CloseAll)

	// Before the first read the picker shows the SSH alias, never this
	// PC's own pairing name (device-label).
	list, err := s.List()
	if err != nil || len(list) != 1 || list[0].SSHHost != "gpu-host-ssh" || list[0].Label != "gpu-host-ssh" {
		t.Fatalf("List = %+v, %v", list, err)
	}
	for i := 0; i < 2; i++ {
		snap, err := s.Snapshot(hostID)
		if err != nil {
			t.Fatal(err)
		}
		if snap.Error != "" {
			t.Fatalf("snapshot error: %s (%s)", snap.Error, snap.ErrorKind)
		}
		if snap.Info == nil || snap.Info.DisplayName != "GPU-Host" || snap.Health == nil || snap.Health.LlamaSwap != hostapi.StateHealthy {
			t.Fatalf("info/health = %+v %+v", snap.Info, snap.Health)
		}
		if snap.Lanes == nil || len(snap.Lanes.Lanes) != 1 || snap.Lanes.Lanes[0].Models[0].ID != "gemma4-12b" {
			t.Fatalf("lanes = %+v", snap.Lanes)
		}
		// One broken endpoint doesn't hide the rest.
		if snap.Logs != nil || snap.Errors["logs"] == "" {
			t.Fatalf("logs = %+v, errors = %v", snap.Logs, snap.Errors)
		}
	}
	if log.count() != 1 {
		t.Fatalf("opened %d tunnels for two polls, want 1", log.count())
	}
	// The agent's own name is remembered for the picker.
	if list, err := s.List(); err != nil || len(list) != 1 || list[0].Label != "GPU-Host" {
		t.Fatalf("List after snapshot = %+v, %v", list, err)
	}
	if log.sshHost[0] != "gpu-host-ssh" || log.remote[0] != adminapi.DefaultListen {
		t.Fatalf("tunnel to %s -> %s", log.sshHost[0], log.remote[0])
	}
	s.Close(hostID)
	if !log.opened[0].isClosed() {
		t.Fatal("Close left the tunnel open")
	}
	if _, err := s.Snapshot(hostID); err != nil || log.count() != 2 {
		t.Fatalf("snapshot after Close: %v, tunnels %d", err, log.count())
	}
}

func TestRemoteSnapshotReopensDeadTunnel(t *testing.T) {
	base := t.TempDir()
	_, addr, _ := pairedHost(t, base)
	log := &tunnelLog{}
	s := testRemoteService(base, addr, log)
	t.Cleanup(s.CloseAll)
	if snap, _ := s.Snapshot(hostID); snap.Error != "" {
		t.Fatal(snap.Error)
	}
	log.opened[0].Close() // ssh exited (network dropped)
	if snap, _ := s.Snapshot(hostID); snap.Error != "" || log.count() != 2 {
		t.Fatalf("after ssh exit: %q, tunnels %d", snap.Error, log.count())
	}
}

func TestRemoteSnapshotFingerprintMismatch(t *testing.T) {
	base := t.TempDir()
	_, addr, _ := pairedHost(t, base)
	pin := filepath.Join(base, "hosts", hostID, adminClientPinFile)
	if err := writeAdminFile(pin, []byte(strings.Repeat("0", 64)+"\n")); err != nil {
		t.Fatal(err)
	}
	s := testRemoteService(base, addr, &tunnelLog{})
	t.Cleanup(s.CloseAll)
	snap, err := s.Snapshot(hostID)
	if err != nil {
		t.Fatal(err)
	}
	if snap.ErrorKind != RemoteErrFingerprint || snap.Info != nil {
		t.Fatalf("kind = %q, error = %q, info = %+v", snap.ErrorKind, snap.Error, snap.Info)
	}
}

func TestRemoteSnapshotRevokedPairing(t *testing.T) {
	base := t.TempDir()
	authority, addr, device := pairedHost(t, base)
	if err := authority.Revoke(device); err != nil {
		t.Fatal(err)
	}
	s := testRemoteService(base, addr, &tunnelLog{})
	t.Cleanup(s.CloseAll)
	snap, _ := s.Snapshot(hostID)
	if snap.ErrorKind != RemoteErrPairing || !strings.Contains(snap.Error, "revoked") {
		t.Fatalf("kind = %q, error = %q", snap.ErrorKind, snap.Error)
	}
}

func TestRemoteSnapshotAgentNotListening(t *testing.T) {
	base := t.TempDir()
	pairedHost(t, base)
	// A port nothing listens on, like ssh -L to a stopped agent.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	dead := l.Addr().String()
	l.Close()
	s := testRemoteService(base, dead, &tunnelLog{})
	t.Cleanup(s.CloseAll)
	snap, err := s.Snapshot(hostID)
	if err != nil {
		t.Fatal(err)
	}
	if snap.ErrorKind != RemoteErrUnreachable || !strings.Contains(snap.Error, "packstring-agent") {
		t.Fatalf("kind = %q, error = %q", snap.ErrorKind, snap.Error)
	}
}

func TestRemoteSnapshotTunnelErrors(t *testing.T) {
	base := t.TempDir()
	pairedHost(t, base)
	s := NewRemoteHostsService()
	s.baseDir = func() (string, error) { return base, nil }
	s.idleTimeout = 0
	t.Cleanup(s.CloseAll)

	original := sshLookPath
	t.Cleanup(func() { sshLookPath = original })
	sshLookPath = func(string) (string, error) { return "", errors.New("executable file not found in %PATH%") }
	snap, err := s.Snapshot(hostID)
	if err != nil || snap.ErrorKind != RemoteErrSSHMissing || !strings.Contains(snap.Error, "OpenSSH") {
		t.Fatalf("missing ssh: %+v, %v", snap, err)
	}

	s.openTunnel = func(context.Context, string, string) (tunnel, error) {
		return nil, &remoteError{kind: RemoteErrTunnel, msg: "SSH to gpu-host-ssh failed: Permission denied (publickey)."}
	}
	snap, _ = s.Snapshot(hostID)
	if snap.ErrorKind != RemoteErrTunnel || !strings.Contains(snap.Error, "Permission denied") {
		t.Fatalf("ssh failure: %+v", snap)
	}

	if _, err := s.Snapshot("../../etc"); err == nil {
		t.Fatal("Snapshot accepted a path as a host ID")
	}
	if _, err := s.Snapshot("ffffffffffffffffffffffffffffffff"); err == nil {
		t.Fatal("Snapshot accepted an unknown host")
	}
}

func TestRemoteIdleTunnelIsClosed(t *testing.T) {
	base := t.TempDir()
	_, addr, _ := pairedHost(t, base)
	log := &tunnelLog{}
	s := testRemoteService(base, addr, log)
	t.Cleanup(s.CloseAll)
	var mu sync.Mutex
	now := time.Now()
	s.now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	s.idleTimeout = time.Minute
	if snap, _ := s.Snapshot(hostID); snap.Error != "" {
		t.Fatal(snap.Error)
	}
	s.reapIdle()
	if log.opened[0].isClosed() {
		t.Fatal("a tunnel in use was closed")
	}
	mu.Lock()
	now = now.Add(2 * time.Minute)
	mu.Unlock()
	s.reapIdle()
	if !log.opened[0].isClosed() {
		t.Fatal("an idle tunnel was left open")
	}
}

func TestSSHTunnelArgs(t *testing.T) {
	got := strings.Join(sshTunnelArgs("gpu-host-ssh", 18091, "127.0.0.1:8091"), " ")
	for _, want := range []string{"-N", "BatchMode=yes", "ExitOnForwardFailure=yes", "-L 127.0.0.1:18091:127.0.0.1:8091"} {
		if !strings.Contains(got, want) {
			t.Errorf("args %q lack %q", got, want)
		}
	}
	if !strings.HasSuffix(got, " gpu-host-ssh") {
		t.Errorf("args %q don't end with the host", got)
	}
	for _, bad := range []string{"-oProxyCommand=calc", "", "a b"} {
		if _, err := openSSHTunnel(context.Background(), bad, "127.0.0.1:8091"); err == nil {
			t.Errorf("openSSHTunnel(%q) accepted a bad host", bad)
		}
	}
	if _, err := openSSHTunnel(context.Background(), "h", "10.0.0.1:8091"); err == nil {
		t.Error("openSSHTunnel accepted a non-loopback remote address")
	}
}
