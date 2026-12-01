package main

import (
	"context"
	"testing"

	"github.com/packstring/packstring/internal/service"
	"github.com/packstring/packstring/internal/supervisor"
)

func TestSupervisorInfoUsesServiceDetails(t *testing.T) {
	const serviceBinary = `C:\dev\llama-standalone\bin\llama-swap-v269.exe`
	oldPackstringVersion := packstringVersion
	packstringVersion = "v0.1.33"
	t.Cleanup(func() { packstringVersion = oldPackstringVersion })
	remote := service.NewClient(service.TransportFunc(func(_ context.Context, req service.Request) (service.Response, error) {
		return service.Response{
			Version: service.ProtocolVersion, ID: req.ID, OK: true,
			Status: &supervisor.Status{
				State: supervisor.Running, PID: 269, URL: "http://127.0.0.1:8090",
			},
			Binary: serviceBinary, ServiceVersion: "269", PackstringVersion: "v0.1.32",
		}, nil
	}))

	s := &SupervisorService{
		settings:         &settingsStore{s: Settings{}},
		sup:              supervisor.New(supervisor.Options{}),
		remote:           remote,
		serviceInstalled: true,
		binary:           `C:\Users\alice\AppData\Local\Programs\llama-swap\llama-swap.exe`,
		version:          "274",
	}

	info := s.info()
	if info.Binary != serviceBinary || info.Version != "v269" || info.ServicePackstringVersion != "v0.1.32" || !info.ServiceUpdateAvailable || info.URL != "http://127.0.0.1:8090" || info.PID != 269 {
		t.Fatalf("service info = %+v", info)
	}
}
