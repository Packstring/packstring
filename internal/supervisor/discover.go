package supervisor

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

func exeName() string {
	if runtime.GOOS == "windows" {
		return "llama-swap.exe"
	}
	return "llama-swap"
}

// ErrNotFound means no llama-swap binary was found in any known location.
var ErrNotFound = errors.New("llama-swap not found")

// Discover finds llama-swap, in this order:
//  1. the explicit path from settings (if non-empty, it must exist)
//  2. PATH
//  3. winget's package folder (%LOCALAPPDATA%\Microsoft\WinGet\Packages\*llama-swap*)
//  4. %LOCALAPPDATA%\Programs\llama-swap
//  5. a bin\ folder next to this app's executable
func Discover(explicit string) (string, error) {
	if explicit != "" {
		if _, err := os.Stat(explicit); err != nil {
			return "", err
		}
		return explicit, nil
	}
	if p, err := exec.LookPath(exeName()); err == nil {
		return p, nil
	}
	for _, p := range candidates() {
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
	}
	return "", ErrNotFound
}

func candidates() []string {
	var out []string
	if la := os.Getenv("LOCALAPPDATA"); la != "" {
		matches, _ := filepath.Glob(filepath.Join(la, "Microsoft", "WinGet", "Packages", "*llama-swap*", exeName()))
		out = append(out, matches...)
		out = append(out, filepath.Join(la, "Microsoft", "WinGet", "Links", exeName()))
		out = append(out, filepath.Join(la, "Programs", "llama-swap", exeName())) // manual unzip / future Packstring download
	}
	if self, err := os.Executable(); err == nil {
		out = append(out, filepath.Join(filepath.Dir(self), "bin", exeName()))
	}
	return out
}

var versionRe = regexp.MustCompile(`version:\s*(\S+)`)

// Version runs `llama-swap -version` and returns the version string (e.g. "274").
func Version(binary string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "-version")
	hideWindow(cmd)
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	if m := versionRe.FindStringSubmatch(string(out)); m != nil {
		return m[1], nil
	}
	return strings.TrimSpace(string(out)), nil
}
