package history

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Store is a bounded append-only JSONL store. It stores only activity and
// model transition metadata; captures are fetched from llama-swap on demand.
type Store struct {
	Dir          string
	MaxFileBytes int64
	MaxRows      int
	MaxAge       time.Duration

	mu      sync.Mutex
	file    *os.File
	path    string
	day     string
	size    int64
	rows    int
	counts  map[string]int // rows per file, read once per file and then kept up to date
	now     func() time.Time
	written int
}

func NewStore(dir string) *Store { return &Store{Dir: dir} }

func (s *Store) defaults() {
	if s.MaxFileBytes == 0 {
		s.MaxFileBytes = 1 << 20
	}
	if s.MaxRows == 0 {
		s.MaxRows = 50000
	}
	if s.MaxAge == 0 {
		s.MaxAge = 30 * 24 * time.Hour
	}
	if s.now == nil {
		s.now = time.Now
	}
}

func (s *Store) Append(line Line) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.defaults()
	if line.Kind == "" {
		if line.Activity != nil {
			line.Kind = "activity"
		} else if line.Transition != nil {
			line.Kind = "transition"
		}
	}
	b, err := json.Marshal(line)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	day := s.now().Format("2006-01-02")
	rotate := s.file != nil && (day != s.day || s.size+int64(len(b)) > s.MaxFileBytes)
	if s.file == nil || rotate || s.rows >= s.MaxRows {
		if err := s.open(day, rotate || s.rows >= s.MaxRows); err != nil {
			return err
		}
	}
	n, err := s.file.Write(b)
	s.size += int64(n)
	if err != nil {
		return err
	}
	s.rows++
	s.counts[s.path]++
	s.written++
	if s.rows > s.MaxRows || s.written >= 100 {
		s.written = 0
		s.pruneLocked()
	}
	return nil
}

func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closeLocked()
}

func (s *Store) closeLocked() error {
	if s.file == nil {
		return nil
	}
	err := s.file.Close()
	s.file = nil
	s.path = ""
	return err
}

func (s *Store) open(day string, forceNew bool) error {
	if err := os.MkdirAll(s.Dir, 0o755); err != nil {
		return err
	}
	if err := s.closeLocked(); err != nil {
		return err
	}
	start := 1
	if forceNew {
		for _, path := range s.filesLocked() {
			base := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(path), "activity-"), ".jsonl")
			if !strings.HasPrefix(base, day) {
				continue
			}
			part := 1
			if len(base) > len(day) {
				part, _ = strconv.Atoi(strings.TrimPrefix(base[len(day):], "-"))
			}
			if part >= start {
				start = part + 1
			}
		}
	}
	for i := start; ; i++ {
		name := "activity-" + day + ".jsonl"
		if i > 1 {
			name = fmt.Sprintf("activity-%s-%d.jsonl", day, i)
		}
		path := filepath.Join(s.Dir, name)
		st, err := os.Stat(path)
		if err == nil && st.Size() >= s.MaxFileBytes {
			continue
		}
		f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
		s.file, s.path, s.day, s.size = f, path, day, 0
		if st != nil {
			s.size = st.Size()
		}
		s.rows = s.countLocked(s.filesLocked())
		return nil
	}
}

var fileRE = regexp.MustCompile(`^activity-\d{4}-\d{2}-\d{2}(?:-\d+)?\.jsonl$`)

func (s *Store) filesLocked() []string {
	paths, _ := filepath.Glob(filepath.Join(s.Dir, "activity-*.jsonl"))
	paths = slices.DeleteFunc(paths, func(path string) bool { return !fileRE.MatchString(filepath.Base(path)) })
	sort.Slice(paths, func(i, j int) bool { return fileKey(paths[i]) < fileKey(paths[j]) })
	return paths
}

func fileKey(path string) string {
	base := filepath.Base(path)
	base = strings.TrimSuffix(strings.TrimPrefix(base, "activity-"), ".jsonl")
	day, part := base, "1"
	if len(base) > 10 {
		day, part = base[:10], strings.TrimPrefix(base[10:], "-")
	}
	return day + fmt.Sprintf("%06s", part)
}

// countLocked returns the rows in paths. Each file is read from disk once
// (when the store first sees it); after that Append keeps its count.
func (s *Store) countLocked(paths []string) int {
	if s.counts == nil {
		s.counts = map[string]int{}
	}
	rows := 0
	for _, path := range paths {
		n, ok := s.counts[path]
		if !ok {
			n = countFileRows(path)
			s.counts[path] = n
		}
		rows += n
	}
	return rows
}

// countFileRows counts newline-terminated rows. (Not bufio.Scanner: a row
// with a large request body can exceed its 64 KiB line limit.)
func countFileRows(path string) int {
	f, err := os.Open(path)
	if err != nil {
		return 0
	}
	defer f.Close()
	rows := 0
	buf := make([]byte, 64<<10)
	for {
		n, err := f.Read(buf)
		rows += bytes.Count(buf[:n], []byte("\n"))
		if err != nil {
			return rows
		}
	}
}

func (s *Store) removeLocked(path string) bool {
	if os.Remove(path) != nil {
		return false
	}
	delete(s.counts, path)
	return true
}

func (s *Store) pruneLocked() {
	cut := s.now().Add(-s.MaxAge)
	paths := s.filesLocked()
	for _, path := range paths {
		if path == s.path {
			continue
		}
		st, err := os.Stat(path)
		if err != nil {
			continue
		}
		if st.ModTime().Before(cut) {
			s.removeLocked(path)
		}
	}
	paths = s.filesLocked()
	s.rows = s.countLocked(paths)
	for s.rows > s.MaxRows && len(paths) > 1 {
		path := paths[0]
		if path == s.path {
			break
		}
		removed := s.counts[path]
		if s.removeLocked(path) {
			s.rows -= removed
		}
		paths = paths[1:]
	}
}

// Read returns all valid lines oldest first. Invalid lines are ignored so a
// truncated last write cannot make the history page unusable.
func (s *Store) Read() ([]Line, error) {
	s.mu.Lock()
	s.defaults()
	paths := s.filesLocked()
	s.mu.Unlock()
	var out []Line
	for _, path := range paths {
		f, err := os.Open(path)
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 64<<10), 4<<20)
		for sc.Scan() {
			var line Line
			if json.Unmarshal(sc.Bytes(), &line) == nil && line.Kind != "" {
				out = append(out, line)
			}
		}
		err = sc.Err()
		_ = f.Close()
		if err != nil {
			return out, err
		}
	}
	return out, nil
}
