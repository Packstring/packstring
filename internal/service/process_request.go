package service

import (
	"regexp"
	"sort"
	"strings"

	"github.com/packstring/packstring/internal/procs"
)

var secretFlagValue = regexp.MustCompile(`(?i)(--(?:api-key|api_key|hf-token|token|password|auth-token))(=|\s+)("[^"]*"|'[^']*'|\S+)`)

// RedactCommandLine removes values of flags that commonly carry credentials.
// Keep the rest of the command intact so the GUI can still parse --model.
func RedactCommandLine(commandLine string) string {
	return secretFlagValue.ReplaceAllStringFunc(commandLine, func(match string) string {
		parts := secretFlagValue.FindStringSubmatch(match)
		if len(parts) != 4 {
			return match
		}
		return parts[1] + parts[2] + "<redacted>"
	})
}

// ownedLlamaServers filters a process snapshot to llama-server descendants.
// Keeping this pure makes the ownership and redaction rules testable without
// requiring a Windows process table.
func ownedLlamaServers(all map[int]procs.Proc, root int, commandLine func(int) string) []LlamaServerProcess {
	// No llama-swap PID means nothing is owned; never walk from PID 0.
	if commandLine == nil || root <= 0 {
		return nil
	}
	servers := make([]LlamaServerProcess, 0)
	for pid, p := range all {
		if !strings.EqualFold(p.Exe, "llama-server.exe") || !procs.IsDescendant(all, pid, root) {
			continue
		}
		line := commandLine(pid)
		if line == "" {
			continue
		}
		servers = append(servers, LlamaServerProcess{PID: pid, CommandLine: RedactCommandLine(line)})
	}
	sort.Slice(servers, func(i, j int) bool { return servers[i].PID < servers[j].PID })
	return servers
}

func listOwnedLlamaServers(root int) ([]LlamaServerProcess, error) {
	all, err := procs.Snapshot()
	if err != nil {
		return nil, err
	}
	return ownedLlamaServers(all, root, procs.CommandLine), nil
}
