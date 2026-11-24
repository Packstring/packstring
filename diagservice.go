package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"

	"github.com/packstring/packstring/internal/diagbundle"
)

const (
	packstringVersion = "dev"
	diagnosticLogCap  = 20 << 20
)

var diagnosticLogNameRE = regexp.MustCompile(`^packstring-(\d{4}-\d{2}-\d{2})(?:-(\d+))?\.jsonl$`)

// These references stay on LogService so exporting uses the same live service
// data as the rest of the app, while diagbundle itself remains platform-free.
func (l *LogService) diagnosticInput() diagbundle.Input {
	in := diagbundle.Input{UserHome: userHome()}
	if l.store != nil {
		l.store.Flush()
		in.Logs, in.Missing = diagnosticLogs(l.store.Dir, time.Now(), in.Missing)
	} else {
		in.Missing = append(in.Missing, "logs/ (not available)")
	}

	if l.sup != nil {
		configPath := l.sup.Info().Config
		in.Config, in.Missing = diagnosticFile(configPath, "config.yaml", in.Missing)
	} else {
		in.Missing = append(in.Missing, "config.yaml (not available)")
	}
	if l.settings != nil {
		in.Settings, in.Missing = diagnosticFile(l.settings.path, "settings.json", in.Missing)
		in.Settings = withoutHFUser(in.Settings)
	} else {
		in.Missing = append(in.Missing, "settings.json (not available)")
	}

	system := diagbundle.SystemInfo{PackstringVersion: packstringVersion, OS: runtime.GOOS + "/" + runtime.GOARCH, WindowsBuild: windowsBuild()}
	if l.sup != nil {
		system.LlamaSwapVersion = l.sup.Info().Version
	}
	if l.gpus != nil {
		gpus, err := l.gpus.List()
		if err != nil {
			system.GPUError = err.Error()
		} else {
			for _, g := range gpus {
				system.GPUs = append(system.GPUs, diagbundle.GPU{Name: g.Name, Vendor: g.Vendor, VRAMMiB: g.TotalMiB})
			}
		}
	} else {
		system.GPUError = "GPU service not available"
	}
	if l.models != nil {
		for _, b := range l.models.Backends() {
			backend := diagbundle.Backend{Path: b.Path, Version: b.Version, Error: b.Error}
			for _, d := range b.Devices {
				backend.Devices = append(backend.Devices, diagbundle.Device{
					Name: d.Name, Description: d.Description, TotalMiB: d.TotalMiB, FreeMiB: d.FreeMiB,
				})
			}
			if !b.Checked && backend.Error == "" {
				backend.Error = "device check not completed"
			}
			system.Backends = append(system.Backends, backend)
		}
	} else {
		in.Missing = append(in.Missing, "llama.cpp builds (not available)")
	}
	in.System = system
	return in
}

// ExportBundle asks for a destination and writes a redacted diagnostic ZIP.
func (l *LogService) ExportBundle() (string, error) {
	name := "packstring-diagnostics-" + time.Now().Format("20060102-150405") + ".zip"
	path, err := application.Get().Dialog.SaveFile().
		SetMessage("Choose where to save the diagnostic bundle").SetFilename(name).
		AddFilter("ZIP archive", "*.zip").PromptForSingleSelection()
	if err != nil || path == "" {
		return "", err
	}
	f, err := os.Create(path)
	if err != nil {
		return "", err
	}
	ok := false
	defer func() {
		if !ok { // don't leave a half-written zip behind
			_ = f.Close()
			_ = os.Remove(path)
		}
	}()
	if err := diagbundle.Write(f, l.diagnosticInput()); err != nil {
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	ok = true
	return path, nil
}

// withoutHFUser blanks the Hugging Face account name in settings.json: the
// bundle is meant to be shared, and the name identifies the user. (The token
// itself is never in settings; it lives encrypted in hf-token.bin.)
func withoutHFUser(b []byte) []byte {
	var m map[string]any
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber() // keep numbers exactly as written, not as float64
	if len(b) == 0 || dec.Decode(&m) != nil {
		return b
	}
	if u, ok := m["hfUser"].(string); !ok || u == "" {
		return b
	}
	m["hfUser"] = "<redacted>"
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false) // keep "<redacted>" readable, not <redacted>
	enc.SetIndent("", "  ")
	if err := enc.Encode(m); err != nil {
		return b
	}
	return out.Bytes()
}

func diagnosticFile(path, name string, missing []string) ([]byte, []string) {
	if path == "" {
		return nil, append(missing, name+" (not available)")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, append(missing, name+" (not available)")
	}
	return b, missing
}

type diagnosticLog struct {
	name string
	date string
	part int
}

func diagnosticLogs(dir string, now time.Time, missing []string) ([]diagbundle.LogFile, []string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, append(missing, "logs/ (not available)")
	}
	cutoff := now.Add(-72 * time.Hour).Format("2006-01-02")
	var files []diagnosticLog
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		m := diagnosticLogNameRE.FindStringSubmatch(entry.Name())
		if m == nil || m[1] < cutoff {
			continue
		}
		part := 1
		if m[2] != "" {
			part, _ = strconv.Atoi(m[2])
		}
		files = append(files, diagnosticLog{name: entry.Name(), date: m[1], part: part})
	}
	sort.Slice(files, func(i, j int) bool {
		if files[i].date != files[j].date {
			return files[i].date > files[j].date
		}
		return files[i].part > files[j].part
	})

	var out []diagbundle.LogFile
	remaining := diagnosticLogCap
	for _, file := range files {
		if remaining == 0 {
			break
		}
		b, err := readTail(filepath.Join(dir, file.name), remaining)
		if err != nil {
			missing = append(missing, "logs/"+file.name+" (not available)")
			continue
		}
		out = append(out, diagbundle.LogFile{Name: file.name, Data: b})
		remaining -= len(b)
	}
	return out, missing
}

// readTail reads at most max bytes from the end of a file, without loading
// the rest of it.
func readTail(path string, max int) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	off := st.Size() - int64(max)
	if off < 0 {
		off = 0
	}
	if _, err := f.Seek(off, io.SeekStart); err != nil {
		return nil, err
	}
	return io.ReadAll(io.LimitReader(f, int64(max)))
}

func userHome() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(home)
}
