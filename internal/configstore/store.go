package configstore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Doc is a loaded config file.
type Doc struct {
	Path    string    `json:"path"`
	Text    string    `json:"text"`
	Hash    string    `json:"hash"` // sha256 of Text; pass back to Save to detect conflicts
	ModTime time.Time `json:"modTime"`
}

// Store reads and writes one config file.
type Store struct {
	Path       string
	KeepBackup int // number of backups kept; default 10
}

// New returns a Store for path.
func New(path string) *Store { return &Store{Path: path, KeepBackup: 10} }

// ErrConflict means the file changed on disk after it was loaded.
var ErrConflict = errors.New("config.yaml was changed outside Packstring since it was loaded")

// HashText returns the hash used for conflict detection.
func HashText(text string) string {
	h := sha256.Sum256([]byte(text))
	return hex.EncodeToString(h[:])
}

// Load reads the file.
func (s *Store) Load() (Doc, error) {
	b, err := os.ReadFile(s.Path)
	if err != nil {
		return Doc{}, err
	}
	fi, err := os.Stat(s.Path)
	if err != nil {
		return Doc{}, err
	}
	t := string(b)
	return Doc{Path: s.Path, Text: t, Hash: HashText(t), ModTime: fi.ModTime()}, nil
}

// Save writes text exactly as given. baseHash is the Hash of the Doc the
// edit started from; if the file on disk no longer matches it, Save returns
// ErrConflict and writes nothing. Pass "" to skip the check (e.g. "keep mine").
func (s *Store) Save(text, baseHash string) (Doc, error) {
	cur, err := os.ReadFile(s.Path)
	exists := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return Doc{}, err
	}
	if exists && baseHash != "" && HashText(string(cur)) != baseHash {
		return Doc{}, ErrConflict
	}
	if exists && string(cur) == text {
		return s.Load() // nothing to do
	}
	if exists {
		if err := s.backup(cur); err != nil {
			return Doc{}, fmt.Errorf("backup: %w", err)
		}
	}
	if err := writeAtomic(s.Path, []byte(text)); err != nil {
		return Doc{}, err
	}
	return s.Load()
}

func (s *Store) backupDir() string {
	return filepath.Join(filepath.Dir(s.Path), "backups")
}

func (s *Store) backup(content []byte) error {
	dir := s.backupDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	base := strings.TrimSuffix(filepath.Base(s.Path), filepath.Ext(s.Path))
	name := fmt.Sprintf("%s-%s%s", base, time.Now().Format("20060102-150405.000"), filepath.Ext(s.Path))
	if err := os.WriteFile(filepath.Join(dir, name), content, 0o644); err != nil {
		return err
	}
	return s.pruneBackups(base)
}

// Backups lists backup files, newest first.
func (s *Store) Backups() ([]string, error) {
	base := strings.TrimSuffix(filepath.Base(s.Path), filepath.Ext(s.Path))
	m, err := filepath.Glob(filepath.Join(s.backupDir(), base+"-*"+filepath.Ext(s.Path)))
	if err != nil {
		return nil, err
	}
	sort.Sort(sort.Reverse(sort.StringSlice(m))) // timestamp names sort chronologically
	return m, nil
}

func (s *Store) pruneBackups(string) error {
	keep := s.KeepBackup
	if keep <= 0 {
		keep = 10
	}
	all, err := s.Backups()
	if err != nil {
		return err
	}
	for _, old := range all[min(keep, len(all)):] {
		_ = os.Remove(old)
	}
	return nil
}

func writeAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".config-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err := f.Write(data); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// Watch polls the file and calls fn with the new Doc whenever its content
// changes (from any source, including our own saves). It returns when ctx ends.
func (s *Store) Watch(ctx context.Context, interval time.Duration, fn func(Doc)) {
	if interval <= 0 {
		interval = 2 * time.Second
	}
	last := ""
	if d, err := s.Load(); err == nil {
		last = d.Hash
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			d, err := s.Load()
			if err != nil || d.Hash == last {
				continue
			}
			// Editors often truncate then write, so wait until two reads agree
			// before reporting, to avoid handing out a half-written file.
			time.Sleep(150 * time.Millisecond)
			d2, err := s.Load()
			if err != nil || d2.Hash != d.Hash {
				continue
			}
			last = d.Hash
			fn(d)
		}
	}
}
