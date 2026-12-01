package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/packstring/packstring/internal/builds"
	"github.com/packstring/packstring/internal/configstore"
	"github.com/packstring/packstring/internal/lanes"
)

// buildsRoot is where downloaded llama.cpp builds live:
// %LOCALAPPDATA%\Packstring\builds.
func buildsRoot() string {
	dir, err := os.UserCacheDir() // %LOCALAPPDATA% on Windows
	if err != nil {
		dir = os.TempDir()
	}
	return filepath.Join(dir, "Packstring", "builds")
}

// Download is one build download, for the progress display.
type Download struct {
	Tag      string `json:"tag"`
	Flavor   string `json:"flavor"`
	Label    string `json:"label"`
	Done     int64  `json:"done"`
	Total    int64  `json:"total"`
	Stage    string `json:"stage"`
	State    string `json:"state"` // running | done | failed | cancelled
	Error    string `json:"error"`
	Path     string `json:"path"` // llama-server.exe when done
	Started  int64  `json:"started"`
	Finished int64  `json:"finished"`
	cancel   context.CancelFunc
}

var downloadClient = &http.Client{Timeout: 60 * time.Minute}

// LatestBuilds asks GitHub for the newest official llama.cpp build and the
// Windows x64 flavors it has (cached for 10 minutes).
func (m *ModelsService) LatestBuilds() (builds.Release, error) {
	m.mu.Lock()
	if m.latest != nil && time.Since(m.latestAt) < 10*time.Minute {
		r := *m.latest
		m.mu.Unlock()
		return r, nil
	}
	m.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	rel, err := builds.Latest(ctx, downloadClient, builds.DefaultAPI)
	if err != nil {
		return builds.Release{}, err
	}
	m.mu.Lock()
	m.latest, m.latestAt = &rel, time.Now()
	m.mu.Unlock()
	return rel, nil
}

// InstallBuild starts downloading one flavor of the latest release. Progress
// shows in Downloads().
func (m *ModelsService) InstallBuild(flavorID string) error {
	rel, err := m.LatestBuilds()
	if err != nil {
		return err
	}
	var f *builds.Flavor
	for i := range rel.Flavors {
		if rel.Flavors[i].ID == flavorID {
			f = &rel.Flavors[i]
		}
	}
	if f == nil {
		return fmt.Errorf("%s has no %s build", rel.Tag, flavorID)
	}
	key := rel.Tag + "-" + f.ID
	ctx, cancel := context.WithCancel(context.Background())
	m.mu.Lock()
	if d, ok := m.downloads[key]; ok && d.State == "running" {
		cancel()
		m.mu.Unlock()
		return nil
	}
	d := &Download{Tag: rel.Tag, Flavor: f.ID, Label: f.Label, State: "running", Stage: "starting", Started: time.Now().Unix(), cancel: cancel}
	for _, a := range f.Assets {
		d.Total += a.Size
	}
	m.downloads[key] = d
	m.mu.Unlock()

	go func() {
		defer cancel()
		exe, err := builds.Install(ctx, downloadClient, buildsRoot(), rel.Tag, *f,
			func(done, total int64, stage string) {
				m.mu.Lock()
				d.Done, d.Total, d.Stage = done, total, stage
				m.mu.Unlock()
			}, true)
		m.mu.Lock()
		defer m.mu.Unlock()
		d.cancel = nil
		d.Finished = time.Now().Unix()
		if err != nil {
			if ctx.Err() != nil {
				d.State, d.Error = "cancelled", "cancelled"
			} else {
				d.State, d.Error = "failed", err.Error()
			}
			return
		}
		d.State, d.Path, d.Done, d.Stage = "done", exe, d.Total, "installed"
	}()
	return nil
}

// CancelBuildDownload stops a running build download. Its temporary install
// folder is removed by builds.Install when cancellation unwinds it.
func (m *ModelsService) CancelBuildDownload(flavorID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, d := range m.downloads {
		if d.Flavor == flavorID && d.cancel != nil && d.State == "running" {
			d.cancel()
		}
	}
}

// ServiceShutdown cancels build downloads when the app quits.
func (m *ModelsService) ServiceShutdown() error {
	m.CancelQuickTune()
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, d := range m.downloads {
		if d.cancel != nil && d.State == "running" {
			d.cancel()
		}
	}
	return nil
}

// Downloads lists build downloads started this session.
func (m *ModelsService) Downloads() []Download {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Download, 0, len(m.downloads))
	for _, d := range m.downloads {
		out = append(out, *d)
	}
	return out
}

// RemoveBuild deletes a build Packstring downloaded. It refuses while a
// model in config.yaml still uses it.
func (m *ModelsService) RemoveBuild(exe string) error {
	root := buildsRoot()
	if !slices.ContainsFunc(builds.Installed(root), func(p string) bool {
		return strings.EqualFold(filepath.Clean(p), filepath.Clean(exe))
	}) {
		return errors.New("not a Packstring-installed build")
	}
	if d, err := m.loadConfig(); err == nil {
		if users := buildUsers(d.Text, exe); len(users) > 0 {
			return errors.New("still used by " + strings.Join(users, ", ") + "; remove or move those models first")
		}
	}
	dir := filepath.Dir(exe)
	if err := recycleBuild(dir); err != nil {
		return err
	}
	m.mu.Lock()
	delete(m.builds, exe)
	m.mu.Unlock()
	return nil
}

// buildUsers returns model IDs whose expanded llama-server command uses exe.
// Keep this separate so removal and its safety test use the same rule.
func buildUsers(text, exe string) []string {
	ms, _ := configstore.Models(text)
	g := configstore.GlobalMacros(text)
	var users []string
	for _, s := range ms {
		c := lanes.Parse(lanes.Expand(s.Cmd, s.ID, s.Macros, g))
		if c.LlamaServer && strings.EqualFold(filepath.Clean(c.Binary), filepath.Clean(exe)) {
			users = append(users, s.ID)
		}
	}
	return users
}

// folderSize counts regular files without following directory symlinks.
func folderSize(root string) (int64, error) {
	var total int64
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.Mode().IsRegular() {
			total += info.Size()
		}
		return nil
	})
	return total, err
}
