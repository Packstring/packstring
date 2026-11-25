package configstore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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

// Version describes one saved config version.
type Version struct {
	ID   string    `json:"id"`
	Time time.Time `json:"time"`
	Size int64     `json:"size"`
	Name string    `json:"name,omitempty"`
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
	d, _, err := s.SaveWithBackup(text, baseHash)
	return d, err
}

// SaveWithBackup writes text and returns the automatic backup it made.
// The backup ID lets a caller offer an exact rollback after a later failure.
func (s *Store) SaveWithBackup(text, baseHash string) (Doc, string, error) {
	cur, err := os.ReadFile(s.Path)
	exists := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return Doc{}, "", err
	}
	if exists && baseHash != "" && HashText(string(cur)) != baseHash {
		return Doc{}, "", ErrConflict
	}
	if exists && string(cur) == text {
		d, err := s.Load() // nothing to do
		return d, "", err
	}
	backupID := ""
	if exists {
		var backupErr error
		backupID, backupErr = s.backup(cur)
		if backupErr != nil {
			return Doc{}, "", fmt.Errorf("backup: %w", backupErr)
		}
	}
	if err := writeAtomic(s.Path, []byte(text)); err != nil {
		return Doc{}, "", err
	}
	d, err := s.Load()
	return d, backupID, err
}

func (s *Store) backupDir() string {
	return filepath.Join(filepath.Dir(s.Path), "backups")
}

func (s *Store) base() string {
	return strings.TrimSuffix(filepath.Base(s.Path), filepath.Ext(s.Path))
}

func (s *Store) ext() string { return filepath.Ext(s.Path) }

func (s *Store) metadataPath() string {
	return filepath.Join(s.backupDir(), ".packstring-history.json")
}

func (s *Store) namedPrefix() string { return s.base() + "-snapshot-" }

func (s *Store) isAutomaticID(id string) bool {
	return strings.HasPrefix(id, s.base()+"-") && !strings.HasPrefix(id, s.namedPrefix()) && strings.HasSuffix(id, s.ext())
}

func (s *Store) isNamedID(id string) bool {
	return strings.HasPrefix(id, s.namedPrefix()) && strings.HasSuffix(id, s.ext())
}

func (s *Store) isVersionID(id string) bool {
	return s.isAutomaticID(id) || s.isNamedID(id)
}

// validateID keeps callers inside the backups directory even on platforms
// where the other platform's separator is just an ordinary character.
func validateID(id string) error {
	if id == "" || id == "." || id == ".." || strings.Contains(id, "..") ||
		strings.ContainsAny(id, `/\\`) || strings.ContainsRune(id, 0) || filepath.Base(id) != id {
		return fmt.Errorf("invalid backup id %q", id)
	}
	return nil
}

func (s *Store) versionPath(id string) (string, error) {
	if err := validateID(id); err != nil {
		return "", err
	}
	if !s.isVersionID(id) {
		return "", fmt.Errorf("unknown backup id %q", id)
	}
	return filepath.Join(s.backupDir(), id), nil
}

func (s *Store) metadata() (map[string]string, error) {
	b, err := os.ReadFile(s.metadataPath())
	if errors.Is(err, os.ErrNotExist) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, err
	}
	var names map[string]string
	if err := json.Unmarshal(b, &names); err != nil {
		return nil, fmt.Errorf("read history metadata: %w", err)
	}
	if names == nil {
		names = map[string]string{}
	}
	return names, nil
}

func (s *Store) writeMetadata(names map[string]string) error {
	if err := os.MkdirAll(s.backupDir(), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(names, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(s.metadataPath(), append(b, '\n'))
}

// stamp names a version by local time, as earlier releases did: pruning sorts
// by name, so switching zone (to UTC, say) would make new backups sort older
// than existing ones and be pruned first.
func stamp() string { return time.Now().Format("20060102-150405.000000000") }

func (s *Store) backup(content []byte) (string, error) {
	dir := s.backupDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	ts := stamp() // one stamp, so the -n suffix is what separates collisions
	name := fmt.Sprintf("%s-%s%s", s.base(), ts, s.ext())
	path := filepath.Join(dir, name)
	for n := 1; ; n++ {
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			break
		} else if err != nil {
			return "", err
		}
		name = fmt.Sprintf("%s-%s-%d%s", s.base(), ts, n, s.ext())
		path = filepath.Join(dir, name)
	}
	if err := os.WriteFile(path, content, 0o644); err != nil {
		return "", err
	}
	if err := s.pruneBackups(); err != nil {
		return "", err
	}
	return name, nil
}

// Backups lists backup files, newest first.
func (s *Store) Backups() ([]string, error) {
	// ReadDir, not Glob: a config name with [ ] * ? would be read as a pattern.
	entries, err := os.ReadDir(s.backupDir())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() && s.isAutomaticID(e.Name()) {
			out = append(out, filepath.Join(s.backupDir(), e.Name()))
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(out))) // timestamp names sort chronologically
	return out, nil
}

func (s *Store) pruneBackups() error {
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

// History lists automatic backups and named snapshots, newest first.
func (s *Store) History() ([]Version, error) {
	entries, err := os.ReadDir(s.backupDir())
	if errors.Is(err, os.ErrNotExist) {
		return []Version{}, nil
	}
	if err != nil {
		return nil, err
	}
	names, err := s.metadata()
	if err != nil {
		return nil, err
	}
	versions := make([]Version, 0, len(entries))
	for _, entry := range entries {
		id := entry.Name()
		if !s.isVersionID(id) {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue // pruned or deleted since ReadDir
		}
		if !info.Mode().IsRegular() {
			continue
		}
		versions = append(versions, Version{ID: id, Time: info.ModTime(), Size: info.Size(), Name: names[id]})
	}
	sort.SliceStable(versions, func(i, j int) bool {
		if versions[i].Time.Equal(versions[j].Time) {
			return versions[i].ID > versions[j].ID
		}
		return versions[i].Time.After(versions[j].Time)
	})
	return versions, nil
}

// Read returns one saved version. id is only an item name, never a path.
func (s *Store) Read(id string) ([]byte, error) {
	path, err := s.versionPath(id)
	if err != nil {
		return nil, err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("backup %q is not a regular file", id)
	}
	return os.ReadFile(path)
}

func validateSnapshotName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || strings.ContainsRune(name, 0) || strings.ContainsAny(name, "\r\n") {
		return "", errors.New("snapshot name must not be empty or contain line breaks")
	}
	return name, nil
}

// Snapshot saves the current config as a named version without changing it.
func (s *Store) Snapshot(name string) (Version, error) {
	name, err := validateSnapshotName(name)
	if err != nil {
		return Version{}, err
	}
	content, err := os.ReadFile(s.Path)
	if err != nil {
		return Version{}, err
	}
	if err := os.MkdirAll(s.backupDir(), 0o755); err != nil {
		return Version{}, err
	}
	ts := stamp()
	id := fmt.Sprintf("%s%s%s", s.namedPrefix(), ts, s.ext())
	path := filepath.Join(s.backupDir(), id)
	for n := 1; ; n++ {
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			break
		} else if err != nil {
			return Version{}, err
		}
		id = fmt.Sprintf("%s%s-%d%s", s.namedPrefix(), ts, n, s.ext())
		path = filepath.Join(s.backupDir(), id)
	}
	if err := os.WriteFile(path, content, 0o644); err != nil {
		return Version{}, err
	}
	names, err := s.metadata()
	if err != nil {
		_ = os.Remove(path)
		return Version{}, err
	}
	names[id] = name
	if err := s.writeMetadata(names); err != nil {
		_ = os.Remove(path)
		return Version{}, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return Version{}, err
	}
	return Version{ID: id, Time: info.ModTime(), Size: info.Size(), Name: name}, nil
}

// Rename changes the display name of a named snapshot.
func (s *Store) Rename(id, name string) error {
	name, err := validateSnapshotName(name)
	if err != nil {
		return err
	}
	if err := validateID(id); err != nil {
		return err
	}
	if !s.isNamedID(id) {
		return fmt.Errorf("%q is not a named snapshot", id)
	}
	if _, err := s.Read(id); err != nil {
		return err
	}
	names, err := s.metadata()
	if err != nil {
		return err
	}
	names[id] = name
	return s.writeMetadata(names)
}

// Delete removes a named snapshot. Automatic backups cannot be deleted here.
func (s *Store) Delete(id string) error {
	if err := validateID(id); err != nil {
		return err
	}
	if !s.isNamedID(id) {
		return fmt.Errorf("%q is not a named snapshot", id)
	}
	path, err := s.versionPath(id)
	if err != nil {
		return err
	}
	// Already gone (deleted by hand)? Still drop its name from the metadata.
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	names, err := s.metadata()
	if err != nil {
		return err
	}
	delete(names, id)
	return s.writeMetadata(names)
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
