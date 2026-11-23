package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/packstring/packstring/internal/library"
	"github.com/packstring/packstring/internal/logstore"
)

func TestHasCrashSign(t *testing.T) {
	startup := []logstore.Entry{
		{Source: logstore.Upstream, Level: logstore.Warn, Text: "W srv  server_setup: security: no API key is set"},
		{Source: logstore.Upstream, Level: logstore.Warn, Text: "W resolve_fused_ops: Flash Attention over K/V rows not supported, set to disabled"},
	}
	if hasCrashSign(startup) {
		t.Error("start-up warnings counted as a crash (an evicted model would look crashed)")
	}
	if !hasCrashSign(append(startup, logstore.Entry{Source: logstore.Upstream, Level: logstore.Error, Text: "E ggml_cuda: CUDA error"})) {
		t.Error("an error from the model wasn't counted")
	}
	if !hasCrashSign([]logstore.Entry{{Source: logstore.Proxy, Level: logstore.Warn, Text: "[WARN] <m> upstream exited"}}) {
		t.Error("a llama-swap warning wasn't counted")
	}
}

func TestFrameworkOf(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "llama-server.exe")
	if got := library.FrameworkOf(exe); got != "" {
		t.Errorf("empty folder: %q", got)
	}
	if err := os.WriteFile(filepath.Join(dir, "ggml-hip.dll"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := library.FrameworkOf(exe); got != "ROCm" {
		t.Errorf("ggml-hip.dll: %q, want ROCm", got)
	}
}
