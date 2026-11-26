package service

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const (
	defaultServiceLogFileBytes int64 = 5 << 20
	serviceLogFile                   = "llama-swap.log"
	serviceLogRotated                = "llama-swap.log.1"
	serviceLogRingSize               = 4096
	maxServiceLineBytes              = 256 << 10
	maxServiceResponseBytes          = 512 << 10
)

// lineRing keeps a short live tail while the journal covers a closed GUI.
type lineRing struct {
	lines []LogLine
	next  int
	full  bool
}

func newLineRing(size int) *lineRing { return &lineRing{lines: make([]LogLine, size)} }

func (r *lineRing) add(line LogLine) {
	if len(r.lines) == 0 {
		return
	}
	r.lines[r.next] = line
	r.next = (r.next + 1) % len(r.lines)
	if r.next == 0 {
		r.full = true
	}
}

func (r *lineRing) since(seq int64) []LogLine {
	if len(r.lines) == 0 {
		return nil
	}
	count := r.next
	if r.full {
		count = len(r.lines)
	}
	start := (r.next - count + len(r.lines)) % len(r.lines)
	out := make([]LogLine, 0, count)
	for i := 0; i < count; i++ {
		line := r.lines[(start+i)%len(r.lines)]
		if line.Seq > seq {
			out = append(out, line)
		}
	}
	return out
}

// lineCapture records the service's own output before exposing it over the
// pipe. Writes are synchronous so a llama-swap crash cannot lose its last line.
type lineCapture struct {
	mu           sync.Mutex
	dir          string
	maxFileBytes int64
	nextSeq      int64
	ring         *lineRing
	file         *os.File
	size         int64
	closed       bool
}

func newLineCapture(dir string, maxFileBytes int64) (*lineCapture, error) {
	if maxFileBytes <= 0 {
		maxFileBytes = defaultServiceLogFileBytes
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	c := &lineCapture{dir: dir, maxFileBytes: maxFileBytes, ring: newLineRing(serviceLogRingSize)}
	c.nextSeq = maxServiceLogSeq(dir)
	return c, nil
}

func (c *lineCapture) add(source, level, text string, at time.Time) {
	if text == "" {
		return
	}
	if len(text) > maxServiceLineBytes {
		text = text[:maxServiceLineBytes]
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	c.nextSeq++
	line := LogLine{Seq: c.nextSeq, Time: at, Source: source, Level: level, Text: text}
	c.ring.add(line)
	c.writeLocked(line)
}

// responseLines keeps a replay below the pipe's 1 MiB message limit. The
// caller advances by the last returned sequence, so a large journal is read
// in several requests.
func responseLines(lines []LogLine) []LogLine {
	var out []LogLine
	used := 0
	for _, line := range lines {
		b, err := json.Marshal(line)
		if err != nil {
			continue
		}
		if len(out) > 0 && used+len(b)+1 > maxServiceResponseBytes {
			break
		}
		out = append(out, line)
		used += len(b) + 1
	}
	return out
}

func (c *lineCapture) writeLocked(line LogLine) {
	b, err := json.Marshal(line)
	if err != nil {
		return
	}
	b = append(b, '\n')
	if c.file == nil {
		current := filepath.Join(c.dir, serviceLogFile)
		if st, err := os.Stat(current); err == nil && st.Size() >= c.maxFileBytes {
			_ = os.Remove(filepath.Join(c.dir, serviceLogRotated))
			_ = os.Rename(current, filepath.Join(c.dir, serviceLogRotated))
		}
		f, err := os.OpenFile(current, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return
		}
		c.file = f
		if st, err := f.Stat(); err == nil {
			c.size = st.Size()
		}
	}
	if c.size+int64(len(b)) > c.maxFileBytes {
		if c.file != nil {
			_ = c.file.Close()
			c.file = nil
		}
		if c.size > 0 {
			_ = os.Remove(filepath.Join(c.dir, serviceLogRotated))
			_ = os.Rename(filepath.Join(c.dir, serviceLogFile), filepath.Join(c.dir, serviceLogRotated))
		}
		f, err := os.OpenFile(filepath.Join(c.dir, serviceLogFile), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return
		}
		c.file = f
		if st, err := f.Stat(); err == nil {
			c.size = st.Size()
		} else {
			c.size = 0
		}
	}
	n, err := c.file.Write(b)
	c.size += int64(n)
	if err != nil {
		return
	}
}

// since reads the journal so it can recover lines older than the live ring.
func (c *lineCapture) since(seq int64) []LogLine {
	c.mu.Lock()
	defer c.mu.Unlock()
	if seq >= c.nextSeq {
		return nil
	}
	// The GUI polls every second; answer from memory while the ring still
	// holds the next line, and only read the journal (up to 10 MiB) when it
	// has fallen further behind, e.g. after being closed.
	if r := c.ring.since(seq); len(r) > 0 && r[0].Seq == seq+1 {
		return r
	}
	lines, err := readServiceLog(c.dir)
	if err == nil {
		out := lines[:0]
		for _, line := range lines {
			if line.Seq > seq {
				out = append(out, line)
			}
		}
		if len(out) > 0 || c.nextSeq <= seq {
			return out
		}
	}
	return c.ring.since(seq)
}

func (c *lineCapture) next() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.nextSeq
}

func (c *lineCapture) close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	c.closed = true
	if c.file != nil {
		_ = c.file.Close()
		c.file = nil
	}
}

func serviceLogPaths(dir string) []string {
	return []string{filepath.Join(dir, serviceLogRotated), filepath.Join(dir, serviceLogFile)}
}

func readServiceLog(dir string) ([]LogLine, error) {
	var out []LogLine
	var firstErr error
	for _, path := range serviceLogPaths(dir) {
		f, err := os.Open(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 64<<10), 2<<20)
		for sc.Scan() {
			var line LogLine
			if json.Unmarshal(sc.Bytes(), &line) == nil && line.Seq > 0 {
				out = append(out, line)
			}
		}
		if err := sc.Err(); err != nil && firstErr == nil {
			firstErr = err
		}
		_ = f.Close()
	}
	// The rotated file is read first and lines are appended in sequence, so
	// out is already in order.
	return out, firstErr
}

func maxServiceLogSeq(dir string) int64 {
	lines, _ := readServiceLog(dir)
	if len(lines) == 0 {
		return 0
	}
	return lines[len(lines)-1].Seq
}
