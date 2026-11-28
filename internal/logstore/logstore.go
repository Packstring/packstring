// Package logstore keeps Packstring's operational log on disk: llama-swap's
// own output, each model's llama-server output, request logs and
// Packstring's actions, in one timeline that survives restarts.
//
// Entries are JSON Lines in daily files (packstring-2026-11-23.jsonl, then
// -2, -3... when a file reaches MaxFileBytes). Old files are deleted when
// the folder grows past MaxTotalBytes or they are older than MaxAge. Secrets
// (API keys, Hugging Face tokens, bearer headers) are redacted before
// anything is written.
package logstore

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// Sources an entry can come from.
const (
	Proxy      = "proxy"      // llama-swap's own log
	Upstream   = "upstream"   // a model's llama-server output
	HTTP       = "http"       // llama-swap's request log
	Packstring = "packstring" // what Packstring did
)

// Levels, lowest first.
const (
	Debug = "debug"
	Info  = "info"
	Warn  = "warn"
	Error = "error"
)

var levelRank = map[string]int{Debug: 0, Info: 1, Warn: 2, Error: 3}

// Entry is one log line.
type Entry struct {
	Seq    int64     `json:"seq"` // increases within one Packstring run; 0 for entries read from disk
	Time   time.Time `json:"time"`
	Source string    `json:"source"`
	Model  string    `json:"model,omitempty"`
	Level  string    `json:"level"`
	Text   string    `json:"text"`
}

// Filter selects entries. Zero values match everything.
type Filter struct {
	Sources  []string  `json:"sources"`
	Model    string    `json:"model"`
	MinLevel string    `json:"minLevel"`
	Text     string    `json:"text"` // case-insensitive substring
	From     time.Time `json:"from"`
	To       time.Time `json:"to"`
	Limit    int       `json:"limit"` // newest N; default 1000
}

func (f Filter) match(e Entry) bool {
	if len(f.Sources) > 0 && !slices.Contains(f.Sources, e.Source) {
		return false
	}
	if f.Model != "" && e.Model != f.Model {
		return false
	}
	if f.MinLevel != "" && levelRank[e.Level] < levelRank[f.MinLevel] {
		return false
	}
	if !f.From.IsZero() && e.Time.Before(f.From) {
		return false
	}
	if !f.To.IsZero() && e.Time.After(f.To) {
		return false
	}
	if f.Text != "" && !strings.Contains(strings.ToLower(e.Text), strings.ToLower(f.Text)) {
		return false
	}
	return true
}

// Store writes entries to Dir and answers queries.
type Store struct {
	Dir           string
	MaxFileBytes  int64         // default 16 MiB
	MaxTotalBytes int64         // default 200 MiB
	MaxAge        time.Duration // default 30 days
	RecentSize    int           // entries kept in memory for live tails; default 5000

	mu      sync.Mutex
	seq     int64
	recent  []Entry
	file    *os.File
	w       *bufio.Writer
	path    string
	day     string
	size    int64
	now     func() time.Time
	written int // entries since the last prune
}

// New returns a store writing to dir with default limits.
func New(dir string) *Store { return &Store{Dir: dir} }

func (s *Store) defaults() {
	if s.MaxFileBytes == 0 {
		s.MaxFileBytes = 16 << 20
	}
	if s.MaxTotalBytes == 0 {
		s.MaxTotalBytes = 200 << 20
	}
	if s.MaxAge == 0 {
		s.MaxAge = 30 * 24 * time.Hour
	}
	if s.RecentSize == 0 {
		s.RecentSize = 5000
	}
	if s.now == nil {
		s.now = time.Now
	}
}

// Add records one entry. Missing time and level are filled in; the text is
// redacted. Disk errors are swallowed: logging must never break the app.
func (s *Store) Add(e Entry) Entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.defaults()
	if e.Time.IsZero() {
		e.Time = s.now()
	}
	e.Text = Redact(strings.TrimRight(e.Text, "\r\n"))
	if e.Level == "" {
		e.Level = DetectLevel(e.Text)
	}
	s.seq++
	e.Seq = s.seq
	s.recent = append(s.recent, e)
	if over := len(s.recent) - s.RecentSize; over > 0 {
		s.recent = slices.Delete(s.recent, 0, over)
	}
	s.write(e)
	return e
}

// Since returns entries added after seq that match f (live tail), oldest first.
func (s *Store) Since(seq int64, f Filter) []Entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Entry
	for _, e := range s.recent {
		if e.Seq > seq && f.match(e) {
			out = append(out, e)
		}
	}
	return out
}

// LastSeq is the newest entry's sequence number.
func (s *Store) LastSeq() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.seq
}

// Flush writes buffered entries to disk.
func (s *Store) Flush() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.w != nil {
		_ = s.w.Flush()
	}
}

// Close flushes and closes the current file.
func (s *Store) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closeFile()
}

func (s *Store) closeFile() {
	if s.w != nil {
		_ = s.w.Flush()
	}
	if s.file != nil {
		_ = s.file.Close()
	}
	s.file, s.w, s.path = nil, nil, ""
}

func (s *Store) write(e Entry) {
	b, err := json.Marshal(e)
	if err != nil {
		return
	}
	b = append(b, '\n')
	day := e.Time.Format("2006-01-02")
	if s.file == nil || day != s.day || s.size+int64(len(b)) > s.MaxFileBytes {
		s.closeFile()
		if err := s.open(day); err != nil {
			return
		}
	}
	n, err := s.w.Write(b)
	s.size += int64(n)
	if err != nil {
		return
	}
	// Errors matter most when something breaks, so get them to disk now.
	if levelRank[e.Level] >= levelRank[Warn] {
		_ = s.w.Flush()
	}
	if s.written++; s.written >= 2000 {
		s.written = 0
		s.prune()
	}
}

// open picks today's newest file with room left, or a new one.
func (s *Store) open(day string) error {
	if err := os.MkdirAll(s.Dir, 0o755); err != nil {
		return err
	}
	for i := 1; ; i++ {
		name := "packstring-" + day + ".jsonl"
		if i > 1 {
			name = fmt.Sprintf("packstring-%s-%d.jsonl", day, i)
		}
		p := filepath.Join(s.Dir, name)
		st, err := os.Stat(p)
		if err == nil && st.Size() >= s.MaxFileBytes {
			continue
		}
		f, err := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
		s.file, s.w, s.path, s.day = f, bufio.NewWriterSize(f, 64<<10), p, day
		s.size = 0
		if st != nil {
			s.size = st.Size()
		}
		s.prune()
		return nil
	}
}

// logNameRE is packstring-YYYY-MM-DD.jsonl or packstring-YYYY-MM-DD-N.jsonl.
var logNameRE = regexp.MustCompile(`^packstring-\d{4}-\d{2}-\d{2}(-\d+)?\.jsonl$`)

// files lists log files oldest first. Other files in the folder (even ones
// named packstring-something.jsonl) are ignored, so fileKey can rely on the
// date being there.
func (s *Store) files() []string {
	m, _ := filepath.Glob(filepath.Join(s.Dir, "packstring-*.jsonl"))
	m = slices.DeleteFunc(m, func(p string) bool { return !logNameRE.MatchString(filepath.Base(p)) })
	sort.Slice(m, func(i, j int) bool { return fileKey(m[i]) < fileKey(m[j]) })
	return m
}

// fileKey sorts packstring-DAY.jsonl before packstring-DAY-2.jsonl ... -10.
func fileKey(p string) string {
	baseName := filepath.Base(p)
	// Tests and imported Windows journals can carry Windows paths on Linux.
	if i := strings.LastIndexAny(p, `/\\`); i >= 0 {
		baseName = p[i+1:]
	}
	base := strings.TrimSuffix(strings.TrimPrefix(baseName, "packstring-"), ".jsonl")
	day, part := base, "1"
	if len(base) > 10 {
		day, part = base[:10], strings.TrimPrefix(base[10:], "-")
	}
	return day + fmt.Sprintf("%06s", part)
}

// prune deletes files older than MaxAge, then the oldest until the folder
// fits MaxTotalBytes. The open file is never deleted.
func (s *Store) prune() {
	cut := s.now().Add(-s.MaxAge).Format("2006-01-02")
	var total int64
	type fi struct {
		path string
		size int64
	}
	var keep []fi
	for _, p := range s.files() {
		st, err := os.Stat(p)
		if err != nil {
			continue
		}
		if p != s.path && fileKey(p)[:10] < cut {
			_ = os.Remove(p)
			continue
		}
		keep = append(keep, fi{p, st.Size()})
		total += st.Size()
	}
	for _, f := range keep {
		if total <= s.MaxTotalBytes {
			break
		}
		if f.path == s.path {
			continue
		}
		if os.Remove(f.path) == nil {
			total -= f.size
		}
	}
}

// Query returns the newest f.Limit entries matching f, oldest first, read
// from disk (so it covers earlier runs too).
func (s *Store) Query(f Filter) ([]Entry, error) {
	s.Flush()
	s.mu.Lock()
	s.defaults()
	files := s.files()
	s.mu.Unlock()
	limit := f.Limit
	if limit <= 0 {
		limit = 1000
	}
	var out []Entry // newest first while collecting
	for i := len(files) - 1; i >= 0 && len(out) < limit; i-- {
		if !f.From.IsZero() && fileKey(files[i])[:10] < f.From.Format("2006-01-02") {
			break
		}
		es, err := readFile(files[i])
		if err != nil {
			continue
		}
		for j := len(es) - 1; j >= 0 && len(out) < limit; j-- {
			if f.match(es[j]) {
				out = append(out, es[j])
			}
		}
	}
	slices.Reverse(out)
	return out, nil
}

func readFile(p string) ([]Entry, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []Entry
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	for sc.Scan() {
		var e Entry
		if json.Unmarshal(sc.Bytes(), &e) == nil {
			e.Seq = 0
			out = append(out, e)
		}
	}
	return out, sc.Err()
}

// Models lists the model IDs seen in the newest files (for the UI filter).
func (s *Store) Models() []string {
	seen := map[string]bool{}
	s.mu.Lock()
	for _, e := range s.recent {
		if e.Model != "" {
			seen[e.Model] = true
		}
	}
	s.mu.Unlock()
	if es, err := s.Query(Filter{Limit: 20000, From: time.Now().Add(-7 * 24 * time.Hour)}); err == nil {
		for _, e := range es {
			if e.Model != "" {
				seen[e.Model] = true
			}
		}
	}
	out := make([]string, 0, len(seen))
	for m := range seen {
		out = append(out, m)
	}
	sort.Strings(out)
	return out
}

var (
	// llama-swap: "[INFO] ...", "[WARN] ...". llama-server: "0.01.640 I srv ...".
	bracketRE  = regexp.MustCompile(`^\[(DEBUG|INFO|WARN|WARNING|ERROR|FATAL)\]`)
	llamaLvlRE = regexp.MustCompile(`^\d+\.\d+\.\d+\.\d+ ([DIWE]) `)
	errorWords = regexp.MustCompile(`(?i)\b(error|fatal|failed|failure|exception|panic|out of memory|cudaMalloc|unable to allocate)\b`)
)

// DetectLevel guesses a line's level from llama-swap's and llama-server's
// markers, then from words like "error" or "failed".
func DetectLevel(line string) string {
	if m := bracketRE.FindStringSubmatch(line); m != nil {
		switch m[1] {
		case "DEBUG":
			return Debug
		case "WARN", "WARNING":
			return Warn
		case "ERROR", "FATAL":
			return Error
		}
		return Info
	}
	if m := llamaLvlRE.FindStringSubmatch(line); m != nil {
		switch m[1] {
		case "D":
			return Debug
		case "W":
			return Warn
		case "E":
			return Error
		}
		return Info
	}
	if errorWords.MatchString(line) {
		return Error
	}
	return Info
}

var redactions = []struct {
	re   *regexp.Regexp
	with string
}{
	{regexp.MustCompile(`(?i)(--api-key[ =]+)("[^"]*"|\S+)`), `$1<redacted>`},
	{regexp.MustCompile(`(?i)(authorization:\s*bearer\s+)\S+`), `$1<redacted>`},
	{regexp.MustCompile(`(?i)(bearer\s+)[A-Za-z0-9._~+/=-]{16,}`), `$1<redacted>`},
	{regexp.MustCompile(`\bhf_[A-Za-z0-9]{20,}\b`), `hf_<redacted>`},
	{regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{20,}\b`), `sk-<redacted>`},
}

var commandSecretFlag = regexp.MustCompile(`(?i)(--(?:api-key|api_key|hf-token|token|password|auth-token))(\s*=\s*|\s+)("[^"]*"|'[^']*'|\S+)`)

// Redact removes API keys, Hugging Face tokens and bearer tokens from line.
func Redact(line string) string {
	for _, r := range redactions {
		line = r.re.ReplaceAllString(line, r.with)
	}
	return line
}

// RedactCommandLine removes values of credential-bearing command flags.
func RedactCommandLine(line string) string {
	return commandSecretFlag.ReplaceAllString(line, `${1}${2}<redacted>`)
}
