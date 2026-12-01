package service

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/packstring/packstring/internal/langateway"
	"github.com/packstring/packstring/internal/supervisor"
)

func TestMessageRoundTrip(t *testing.T) {
	in := Request{Version: ProtocolVersion, ID: "7", Action: ActionReload, Config: &Config{Binary: `C:\llama-swap.exe`, Listen: "127.0.0.1:8080", RestoreLastModels: true}}
	b, err := EncodeMessage(in)
	if err != nil {
		t.Fatal(err)
	}
	var out Request
	if err := DecodeMessage(bytes.TrimSuffix(b, []byte{'\n'}), &out); err != nil {
		t.Fatal(err)
	}
	if out.ID != in.ID || out.Action != in.Action || out.Config == nil || out.Config.Binary != in.Config.Binary || !out.Config.RestoreLastModels {
		t.Fatalf("round trip mismatch: %#v", out)
	}
}

func TestResponseOmitsRestoreFieldsWhenIdle(t *testing.T) {
	b, err := EncodeMessage(Response{Version: ProtocolVersion, ID: "1", OK: true})
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(b, []byte("restoreState")) || bytes.Contains(b, []byte("restoreMessage")) {
		t.Fatalf("idle restore fields were not omitted: %s", b)
	}
}

func TestGatewayMessageRoundTrip(t *testing.T) {
	in := Request{Version: ProtocolVersion, ID: "8", Action: ActionGateway, Gateway: &GatewayConfig{Enabled: true, Listen: "192.168.1.2:8081"}}
	b, err := EncodeMessage(in)
	if err != nil {
		t.Fatal(err)
	}
	var out Request
	if err := DecodeMessage(bytes.TrimSuffix(b, []byte{'\n'}), &out); err != nil {
		t.Fatal(err)
	}
	if out.Action != ActionGateway || out.Gateway == nil || !out.Gateway.Enabled || out.Gateway.Listen != in.Gateway.Listen {
		t.Fatalf("gateway round trip mismatch: %#v", out)
	}
}

func TestGatewayUsageStatusIsAdditive(t *testing.T) {
	in := Response{Version: ProtocolVersion, ID: "usage", OK: true, Gateway: &GatewayStatus{
		Running: true, Usage: []langateway.KeyUsage{{KeyID: "key", Label: "laptop", Day: "2026-12-01", Requests: 2}},
	}}
	b, err := EncodeMessage(in)
	if err != nil {
		t.Fatal(err)
	}
	var out Response
	if err := DecodeMessage(bytes.TrimSuffix(b, []byte{'\n'}), &out); err != nil {
		t.Fatal(err)
	}
	if out.Gateway == nil || len(out.Gateway.Usage) != 1 || out.Gateway.Usage[0].Requests != 2 {
		t.Fatalf("usage status = %#v", out.Gateway)
	}
	var older Response
	if err := json.Unmarshal([]byte(`{"version":1,"id":"old-gateway","ok":true,"gateway":{"running":true,"gaming":false}}`), &older); err != nil || older.Gateway == nil || older.Gateway.Usage != nil {
		t.Fatalf("older gateway response = %#v, err=%v", older, err)
	}
}

func TestGamingMessageRoundTripIsAdditive(t *testing.T) {
	in := Request{Version: ProtocolVersion, ID: "gaming-1", Action: ActionGaming, Gaming: &GamingConfig{Enabled: true}}
	b, err := EncodeMessage(in)
	if err != nil {
		t.Fatal(err)
	}
	var out Request
	if err := DecodeMessage(bytes.TrimSuffix(b, []byte{'\n'}), &out); err != nil {
		t.Fatal(err)
	}
	if out.Action != ActionGaming || out.Gaming == nil || !out.Gaming.Enabled {
		t.Fatalf("gaming request mismatch: %#v", out)
	}
}

func TestAdminMessagesAreAdditive(t *testing.T) {
	in := Request{Version: ProtocolVersion, ID: "admin-1", Action: ActionAdminEnroll, AdminLabel: "laptop", AdminPublicKey: []byte{1, 2, 3}}
	b, err := EncodeMessage(in)
	if err != nil {
		t.Fatal(err)
	}
	var out Request
	if err := DecodeMessage(bytes.TrimSuffix(b, []byte{'\n'}), &out); err != nil {
		t.Fatal(err)
	}
	if out.Action != ActionAdminEnroll || out.AdminLabel != "laptop" || !bytes.Equal(out.AdminPublicKey, in.AdminPublicKey) {
		t.Fatalf("admin request mismatch: %+v", out)
	}
	var older Response
	if err := json.Unmarshal([]byte(`{"version":1,"id":"old","ok":true}`), &older); err != nil || !older.OK {
		t.Fatalf("older response no longer decodes: %+v, %v", older, err)
	}
}

func TestReadWriteMessage(t *testing.T) {
	var b bytes.Buffer
	if err := WriteMessage(&b, Response{Version: ProtocolVersion, ID: "1", OK: true}); err != nil {
		t.Fatal(err)
	}
	var out Response
	if err := ReadMessage(bufio.NewReader(&b), &out); err != nil {
		t.Fatal(err)
	}
	if !out.OK || out.ID != "1" {
		t.Fatalf("unexpected response: %#v", out)
	}
}

func TestMessageFramingRejectsInvalidAndOversizeData(t *testing.T) {
	if _, err := EncodeMessage(map[string]string{"text": strings.Repeat("x", maxMessageSize)}); err == nil {
		t.Fatal("oversize message was encoded")
	}
	for _, data := range [][]byte{nil, []byte("{"), bytes.Repeat([]byte{'x'}, maxMessageSize+1)} {
		var out Response
		if err := DecodeMessage(data, &out); err == nil {
			t.Fatalf("DecodeMessage accepted %d bytes", len(data))
		}
	}
	var out Response
	if err := ReadMessage(bufio.NewReader(strings.NewReader(`{"version":1}`)), &out); err == nil {
		t.Fatal("ReadMessage accepted an unterminated frame")
	}
}

func TestClientRejectsMismatchedResponse(t *testing.T) {
	c := NewClient(TransportFunc(func(context.Context, Request) (Response, error) {
		return Response{Version: ProtocolVersion, ID: "wrong", OK: true}, nil
	}))
	if _, err := c.Status(context.Background()); err == nil {
		t.Fatal("expected mismatched response error")
	}
}

func TestClientReturnsServiceError(t *testing.T) {
	c := NewClient(TransportFunc(func(context.Context, Request) (Response, error) {
		return Response{Version: ProtocolVersion, ID: "1", Error: "not ready"}, nil
	}))
	if _, err := c.Status(context.Background()); err == nil || err.Error() != "not ready" {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestClientCopiesRestoreStatus(t *testing.T) {
	c := NewClient(TransportFunc(func(context.Context, Request) (Response, error) {
		return Response{
			Version: ProtocolVersion, ID: "1", OK: true,
			Status:       &supervisor.Status{State: supervisor.Running},
			RestoreState: "restored", RestoreMessage: "Restored 2 models", RestoreCount: 2,
		}, nil
	}))
	status, err := c.Status(context.Background())
	if err != nil || status.RestoreState != "restored" || status.RestoreMessage != "Restored 2 models" || status.RestoreCount != 2 {
		t.Fatalf("status = %#v, err = %v", status, err)
	}
}

func TestClientStatusInfoIncludesServiceDetails(t *testing.T) {
	c := NewClient(TransportFunc(func(_ context.Context, req Request) (Response, error) {
		return Response{
			Version: ProtocolVersion, ID: req.ID, OK: true,
			Status: &supervisor.Status{State: supervisor.Running, PID: 269, URL: "http://127.0.0.1:8090"},
			Binary: `C:\dev\llama-standalone\bin\llama-swap-v269.exe`, ServiceVersion: "v269", PackstringVersion: "v0.1.32",
		}, nil
	}))
	info, err := c.StatusInfo(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if info.Binary != `C:\dev\llama-standalone\bin\llama-swap-v269.exe` || info.Version != "v269" || info.PackstringVersion != "v0.1.32" || info.Status.PID != 269 || info.Status.URL != "http://127.0.0.1:8090" {
		t.Fatalf("service status info = %#v", info)
	}
}

func TestStatusMessageRoundTripsPackstringVersionAndAcceptsOlderMessage(t *testing.T) {
	in := Response{Version: ProtocolVersion, ID: "status", OK: true, ServiceVersion: "v274", PackstringVersion: "v0.1.32"}
	b, err := EncodeMessage(in)
	if err != nil {
		t.Fatal(err)
	}
	var out Response
	if err := DecodeMessage(bytes.TrimSuffix(b, []byte{'\n'}), &out); err != nil {
		t.Fatal(err)
	}
	if out.ServiceVersion != in.ServiceVersion || out.PackstringVersion != in.PackstringVersion {
		t.Fatalf("status round trip = %#v", out)
	}

	var older Response
	if err := DecodeMessage([]byte(`{"version":1,"id":"old-status","ok":true,"serviceVersion":"v269"}`), &older); err != nil {
		t.Fatal(err)
	}
	if older.PackstringVersion != "" || older.ServiceVersion != "v269" {
		t.Fatalf("older status decoded incorrectly: %#v", older)
	}
}

func TestClientLinesSinceUsesSequenceAndReturnsLines(t *testing.T) {
	var got Request
	c := NewClient(TransportFunc(func(_ context.Context, req Request) (Response, error) {
		got = req
		return Response{Version: ProtocolVersion, ID: req.ID, OK: true,
			Lines: []LogLine{{Seq: 8, Source: "proxy", Text: "line"}}, NextSeq: 8}, nil
	}))
	lines, next, err := c.LinesSince(context.Background(), 7)
	if err != nil {
		t.Fatal(err)
	}
	if got.Action != ActionLinesSince || got.Lines != 7 || len(lines) != 1 || next != 8 {
		t.Fatalf("request/response = %+v, %+v, %d", got, lines, next)
	}
}

func TestClientListDevices(t *testing.T) {
	c := NewClient(TransportFunc(func(_ context.Context, req Request) (Response, error) {
		if req.Action != ActionListDevices || req.Binary != `C:\builds\llama-server.exe` || len(req.Env) != 1 || req.Env[0] != "PATH=C:\\hip" {
			t.Fatalf("unexpected request: %+v", req)
		}
		return Response{Version: ProtocolVersion, ID: req.ID, OK: true, DeviceOutput: "raw listing"}, nil
	}))
	out, err := c.ListDevices(context.Background(), `C:\builds\llama-server.exe`, []string{"PATH=C:\\hip"})
	if err != nil || out != "raw listing" {
		t.Fatalf("listing = %q, %v", out, err)
	}
}

func TestProcessMessageRoundTrip(t *testing.T) {
	in := Response{Version: ProtocolVersion, ID: "9", OK: true, Processes: []LlamaServerProcess{{PID: 42, CommandLine: `llama-server.exe --model C:\models\m.gguf --api-key=<redacted>`}}}
	b, err := EncodeMessage(in)
	if err != nil {
		t.Fatal(err)
	}
	var out Response
	if err := DecodeMessage(bytes.TrimSuffix(b, []byte{'\n'}), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Processes) != 1 || out.Processes[0] != in.Processes[0] {
		t.Fatalf("process round trip mismatch: %#v", out.Processes)
	}
}

func TestClientListProcesses(t *testing.T) {
	c := NewClient(TransportFunc(func(_ context.Context, req Request) (Response, error) {
		if req.Action != ActionListProcesses {
			t.Fatalf("unexpected request: %+v", req)
		}
		return Response{Version: ProtocolVersion, ID: req.ID, OK: true, Processes: []LlamaServerProcess{{PID: 7, CommandLine: "llama-server.exe"}}}, nil
	}))
	got, err := c.LlamaServerProcesses(context.Background())
	if err != nil || len(got) != 1 || got[0].PID != 7 {
		t.Fatalf("processes = %+v, %v", got, err)
	}
}

func TestValidateDeviceRequest(t *testing.T) {
	for _, path := range []string{`C:\builds\llama-server.exe`, `c:/builds/LLAMA-SERVER.EXE`} {
		if err := validateDeviceRequest(path); err != nil {
			t.Errorf("valid path %q rejected: %v", path, err)
		}
	}
	for _, path := range []string{`llama-server.exe`, `C:\builds\other.exe`, `C:\builds\llama-server`} {
		if err := validateDeviceRequest(path); err == nil {
			t.Errorf("invalid path %q accepted", path)
		}
	}
}

func TestSnapshotInstalledButNotRunning(t *testing.T) {
	s := SnapshotFor(true, nil, ErrUnavailable)
	if !s.Installed || s.Connected || s.Status.State != supervisor.Stopped || s.Error != "service is installed but not running" {
		t.Fatalf("unexpected snapshot: %#v", s)
	}
}

func TestSnapshotNotInstalled(t *testing.T) {
	s := SnapshotFor(false, nil, errors.New("ignored"))
	if s.Installed || s.Connected || s.Error != "" {
		t.Fatalf("unexpected snapshot: %#v", s)
	}
}

func TestReloadCannotChangeWhatTheServiceRuns(t *testing.T) {
	current := Config{Binary: `C:\Users\u\AppData\Local\Packstring\llama-swap\llama-swap.exe`, Config: `C:\Users\u\AppData\Roaming\Packstring\config.yaml`, Listen: "127.0.0.1:8080", UserSID: "S-1-5-21-1"}
	ok := Config{Listen: "0.0.0.0:8080"}
	if err := checkReload(current, &ok); err != nil || ok.Binary != current.Binary || ok.UserSID != current.UserSID {
		t.Fatalf("listen-only reload: %+v, %v", ok, err)
	}
	same := Config{Binary: `c:\users\u\appdata\local\packstring\llama-swap\llama-swap.exe`, Config: current.Config, Listen: current.Listen}
	if err := checkReload(current, &same); err != nil {
		t.Fatalf("same paths, other case: %v", err)
	}
	for _, bad := range []Config{
		{Binary: `C:\Users\u\Downloads\evil.exe`, Listen: current.Listen},
		{Config: `C:\Users\u\other.yaml`, Listen: current.Listen},
		{Listen: current.Listen, UserSID: "S-1-5-21-2"},
	} {
		if err := checkReload(current, &bad); !errors.Is(err, ErrReloadNeedsReinstall) {
			t.Errorf("reload %+v accepted", bad)
		}
	}
}

func TestAdminListenIsLoopbackOnly(t *testing.T) {
	for _, address := range []string{"127.0.0.1:8091", "[::1]:8091"} {
		if err := validateAdminListen(address); err != nil {
			t.Errorf("loopback %q rejected: %v", address, err)
		}
	}
	for _, address := range []string{"0.0.0.0:8091", "192.168.1.20:8091", "8091", "localhost:8091", "127.0.0.1:0"} {
		if err := validateAdminListen(address); err == nil {
			t.Errorf("non-loopback %q accepted", address)
		}
	}
}

func TestLlamaSwapListenIsLoopbackOnly(t *testing.T) {
	for _, address := range []string{"127.0.0.1:8080", "[::1]:8080", "localhost:8090"} {
		if err := validateLlamaSwapListen(address); err != nil {
			t.Errorf("loopback %q rejected: %v", address, err)
		}
	}
	for _, address := range []string{"0.0.0.0:8080", "192.0.2.10:8080", "localhost:0", "127.0.0.1:0", "127.0.0.1"} {
		if err := validateLlamaSwapListen(address); err == nil {
			t.Errorf("non-loopback or dynamic %q accepted", address)
		}
	}
}
