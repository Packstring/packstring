package main

import (
	"context"
	"testing"

	"github.com/packstring/packstring/internal/service"
)

func TestCalibrationServersUsesServiceSource(t *testing.T) {
	client := service.NewClient(service.TransportFunc(func(_ context.Context, req service.Request) (service.Response, error) {
		if req.Action != service.ActionListProcesses {
			t.Fatalf("unexpected service action: %s", req.Action)
		}
		return service.Response{Version: service.ProtocolVersion, ID: req.ID, OK: true,
			Processes: []service.LlamaServerProcess{{PID: 42, CommandLine: `llama-server.exe --model C:\models\service.gguf --api-key=<redacted>`}}}, nil
	}))
	s := &LanesService{sup: &SupervisorService{remote: client}}
	got, err := s.calibrationServers(context.Background(), 999)
	if err != nil {
		t.Fatal(err)
	}
	cmd, ok := got[42]
	if !ok || cmd.Model != `C:\models\service.gguf` {
		t.Fatalf("service calibration processes = %#v", got)
	}
}
