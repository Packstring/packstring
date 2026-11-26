package service

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"testing"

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
