// Package diagbundle writes the redacted files used for Packstring bug reports.
package diagbundle

import (
	"archive/zip"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"

	"github.com/packstring/packstring/internal/logstore"
)

const maxLogBytes = 20 << 20

// LogFile is one already-read persistent log file. Logs must be ordered newest
// first; Write applies the bundle-wide size cap in that order.
type LogFile struct {
	Name string
	Data []byte
}

// GPU is the small, shareable subset of GPU information needed in a report.
type GPU struct {
	Name    string
	Vendor  string
	VRAMMiB int
}

// Device is one line reported by a llama.cpp build's --list-devices command.
type Device struct {
	Name        string
	Description string
	TotalMiB    int
	FreeMiB     int
}

// Backend is one llama.cpp build and the devices it reported.
type Backend struct {
	Path    string
	Version string
	Devices []Device
	Error   string
}

// SystemInfo is rendered into system.txt. Empty fields are written as
// "not available" so a partial diagnostic is still useful.
type SystemInfo struct {
	PackstringVersion string
	OS                string
	WindowsBuild      string
	GPUs              []GPU
	GPUError          string
	LlamaSwapVersion  string
	Backends          []Backend
}

// Input contains data collected by the app. The package deliberately accepts
// contents rather than paths so it can be tested without Windows services.
type Input struct {
	Logs     []LogFile
	Config   []byte
	Settings []byte
	System   SystemInfo
	UserHome string
	Missing  []string
}

// Write writes a diagnostic bundle to w. Log files are expected newest first;
// if the cap cuts a file, its newest tail is retained.
func Write(w io.Writer, in Input) error {
	z := zip.NewWriter(w)
	used := 0
	truncated := false
	for _, log := range in.Logs {
		if used >= maxLogBytes {
			truncated = true
			break
		}
		data := log.Data
		if len(data) > maxLogBytes-used {
			data = data[len(data)-(maxLogBytes-used):]
			truncated = true
		}
		name := "logs/" + archiveName(log.Name)
		if err := writeText(z, name, string(data), in.UserHome); err != nil {
			return err
		}
		used += len(data)
	}

	if err := writeText(z, "config.yaml", string(in.Config), in.UserHome); err != nil {
		return err
	}
	if err := writeText(z, "settings.json", string(in.Settings), in.UserHome); err != nil {
		return err
	}
	if err := writeText(z, "system.txt", renderSystem(in.System), in.UserHome); err != nil {
		return err
	}
	readme := renderREADME(in, truncated)
	if err := writeText(z, "README.txt", readme, in.UserHome); err != nil {
		return err
	}
	return z.Close()
}

func writeText(z *zip.Writer, name, text, home string) error {
	f, err := z.Create(name)
	if err != nil {
		return err
	}
	_, err = io.WriteString(f, redact(text, home))
	return err
}

func archiveName(name string) string {
	name = strings.TrimRight(strings.ReplaceAll(name, "\\", "/"), "/")
	if i := strings.LastIndexByte(name, '/'); i >= 0 {
		name = name[i+1:]
	}
	if name == "" {
		return "log.jsonl"
	}
	return name
}

var windowsSlash = regexp.MustCompile(`[\\/]`)
var sensitiveAssignment = regexp.MustCompile(`(?i)(^|[{},\s])(["']?(?:api[-_]?key|hf[-_]?token|access[-_]?token|auth(?:orization)?|password|secret|token|hfuser)["']?\s*[:=]\s*)(?:"[^"]*"|'[^']*'|[^,\r\n}]+)`)

func redact(text, home string) string {
	text = logstore.Redact(text)
	// Config and settings can contain secret-shaped fields that do not pass
	// through the log formatter. Redact their values before writing the zip.
	text = sensitiveAssignment.ReplaceAllString(text, `${1}${2}<redacted>`)
	if home == "" {
		return text
	}
	home = strings.TrimRight(home, `/\\`)
	if home == "" {
		return text
	}
	// A Windows path can use either separator even when it came from a
	// different tool, so build the home matcher with both spellings allowed.
	parts := windowsSlash.Split(home, -1)
	// A drive or filesystem root (C:\, /) is not a home folder: redacting it
	// would replace every "C:" in the bundle.
	if len(parts) < 2 || strings.HasSuffix(parts[len(parts)-1], ":") {
		return text
	}
	quoted := make([]string, len(parts))
	for i, part := range parts {
		quoted[i] = regexp.QuoteMeta(part)
	}
	// End at anything that can't continue a folder name (a separator, a quote,
	// a comma, a space...), so "C:\\Users\\alice" in JSON is caught too, but
	// C:\Users\alicedie is not mistaken for C:\Users\alice.
	homeRE := regexp.MustCompile(`(?i)` + strings.Join(quoted, `[\\/]+`) + `([^A-Za-z0-9._$-]|$)`)
	text = homeRE.ReplaceAllString(text, `%USERPROFILE%$1`)

	if user := parts[len(parts)-1]; user != "" {
		// Only replace a username as a complete path component. This avoids
		// redacting ordinary prose while covering paths outside the home root.
		userRE := regexp.MustCompile(`(?i)(^|[\\/]+)` + regexp.QuoteMeta(user) + `([^A-Za-z0-9._$-]|$)`)
		text = userRE.ReplaceAllString(text, `$1%USERNAME%$2`)
	}
	return text
}

func renderSystem(s SystemInfo) string {
	var b strings.Builder
	line := func(label, value string) {
		if value == "" {
			value = "not available"
		}
		fmt.Fprintf(&b, "%s: %s\n", label, value)
	}
	line("Packstring", s.PackstringVersion)
	line("OS", s.OS)
	line("Windows build", s.WindowsBuild)
	line("llama-swap", s.LlamaSwapVersion)
	b.WriteString("GPUs:\n")
	if len(s.GPUs) == 0 {
		if s.GPUError != "" {
			fmt.Fprintf(&b, "  not available (%s)\n", s.GPUError)
		} else {
			b.WriteString("  none detected\n")
		}
	}
	for _, g := range s.GPUs {
		name := g.Name
		if name == "" {
			name = "unknown"
		}
		fmt.Fprintf(&b, "  %s (%s, %d MiB VRAM", name, valueOr(g.Vendor, "vendor unknown"), g.VRAMMiB)
		b.WriteString(")\n")
	}
	b.WriteString("llama.cpp builds:\n")
	if len(s.Backends) == 0 {
		b.WriteString("  not available\n")
	}
	for _, backend := range s.Backends {
		fmt.Fprintf(&b, "  Path: %s\n", valueOr(backend.Path, "not available"))
		fmt.Fprintf(&b, "  Version: %s\n", valueOr(backend.Version, "not available"))
		if backend.Error != "" {
			fmt.Fprintf(&b, "  --list-devices: %s\n", backend.Error)
		} else if len(backend.Devices) == 0 {
			b.WriteString("  --list-devices: not available\n")
		} else {
			b.WriteString("  --list-devices:\n")
			for _, d := range backend.Devices {
				fmt.Fprintf(&b, "    %s: %s (%d MiB, %d MiB free)\n", d.Name, d.Description, d.TotalMiB, d.FreeMiB)
			}
		}
	}
	return b.String()
}

func renderREADME(in Input, truncated bool) string {
	var b strings.Builder
	b.WriteString("Packstring diagnostic bundle\n\n")
	b.WriteString("Contents:\n")
	b.WriteString("- logs/: persistent Packstring logs from the last three days, newest first (maximum 20 MiB)\n")
	b.WriteString("- config.yaml: the current llama-swap configuration\n")
	b.WriteString("- settings.json: Packstring settings\n")
	b.WriteString("- system.txt: Packstring, Windows, GPU, llama-swap, and llama.cpp details\n\n")
	b.WriteString("Redacted:\n")
	b.WriteString("- API keys, bearer tokens, Hugging Face tokens, and secret command arguments\n")
	b.WriteString("- The user profile path and username when they occur in paths\n")
	b.WriteString("- The Hugging Face token is stored separately and is never included\n")
	if truncated {
		b.WriteString("\nThe logs reached the 20 MiB limit; only the newest available data is included.\n")
	}
	missing := append([]string(nil), in.Missing...)
	sort.Strings(missing)
	if len(missing) > 0 {
		b.WriteString("\nNot available:\n")
		for _, item := range missing {
			fmt.Fprintf(&b, "- %s\n", item)
		}
	}
	return b.String()
}

func valueOr(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}
