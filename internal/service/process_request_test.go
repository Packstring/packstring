package service

import (
	"strings"
	"testing"

	"github.com/packstring/packstring/internal/procs"
)

func TestRedactCommandLine(t *testing.T) {
	raw := `llama-server.exe --model "C:\models\m.gguf" --api-key=top-secret --hf-token "hf-secret" --ctx-size 8192 --password 'pass word' --token = spaced-secret`
	got := RedactCommandLine(raw)
	for _, secret := range []string{"top-secret", "hf-secret", "pass word", "spaced-secret"} {
		if strings.Contains(got, secret) {
			t.Fatalf("secret %q survived: %q", secret, got)
		}
	}
	for _, marker := range []string{"--api-key=<redacted>", "--hf-token <redacted>", "--password <redacted>", "--token = <redacted>", "--model \"C:\\models\\m.gguf\"", "--ctx-size 8192"} {
		if !strings.Contains(got, marker) {
			t.Fatalf("redacted command line lacks %q: %q", marker, got)
		}
	}
}

func TestOwnedLlamaServersOnlyReturnsOwnedServers(t *testing.T) {
	all := map[int]procs.Proc{
		1: {PID: 1, Exe: "llama-swap.exe"},
		2: {PID: 2, Parent: 1, Exe: "llama-server.exe"},
		3: {PID: 3, Parent: 9, Exe: "llama-server.exe"},
		4: {PID: 4, Parent: 1, Exe: "other.exe"},
	}
	got := ownedLlamaServers(all, 1, func(pid int) string {
		return map[int]string{2: `llama-server.exe --model m.gguf --api-key secret`, 3: "other"}[pid]
	})
	if len(got) != 1 || got[0].PID != 2 || strings.Contains(got[0].CommandLine, "secret") {
		t.Fatalf("owned servers = %+v", got)
	}
}

func TestOwnedLlamaServersWithoutLlamaSwap(t *testing.T) {
	all := map[int]procs.Proc{2: {PID: 2, Parent: 0, Exe: "llama-server.exe"}}
	if got := ownedLlamaServers(all, 0, func(int) string { return "llama-server.exe --model m.gguf" }); len(got) != 0 {
		t.Fatalf("owned servers with no llama-swap = %+v", got)
	}
}
