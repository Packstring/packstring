package service

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLineRingSince(t *testing.T) {
	r := newLineRing(2)
	for i, text := range []string{"one", "two", "three"} {
		r.add(LogLine{Seq: int64(i + 1), Text: text})
	}
	if got := r.since(0); len(got) != 2 || got[0].Text != "two" || got[1].Text != "three" {
		t.Fatalf("since(0) = %+v, want the retained tail", got)
	}
	if got := r.since(2); len(got) != 1 || got[0].Text != "three" {
		t.Fatalf("since(2) = %+v, want the newest line", got)
	}
}

func TestLineCapturePersistsSequenceAndDeduplicatesSince(t *testing.T) {
	dir := t.TempDir()
	at := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)
	c, err := newLineCapture(dir, 1024)
	if err != nil {
		t.Fatal(err)
	}
	c.add("proxy", "warn", "[WARN] <m> upstream process exited unexpectedly", at)
	c.add("packstring", "error", "llama-swap exited with code 1", at.Add(time.Second))
	if got := c.since(1); len(got) != 1 || got[0].Seq != 2 {
		t.Fatalf("since(1) = %+v", got)
	}
	c.close()

	c, err = newLineCapture(dir, 1024)
	if err != nil {
		t.Fatal(err)
	}
	defer c.close()
	c.add("proxy", "", "new", at.Add(2*time.Second))
	if got := c.next(); got != 3 {
		t.Errorf("sequence after reopening = %d, want 3", got)
	}
	if got := c.since(2); len(got) != 1 || got[0].Text != "new" {
		t.Fatalf("reopened since(2) = %+v", got)
	}
}

func TestLineCaptureSinceUsesRingWhenItCovers(t *testing.T) {
	dir := t.TempDir()
	c, err := newLineCapture(dir, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer c.close()
	for i := 0; i < 3; i++ {
		c.add("proxy", "", "line", time.Unix(int64(i), 0))
	}
	// Remove the journal: a covered request must not need it.
	c.mu.Lock()
	_ = c.file.Close()
	c.file = nil
	c.mu.Unlock()
	if err := os.Remove(filepath.Join(dir, serviceLogFile)); err != nil {
		t.Fatal(err)
	}
	if got := c.since(1); len(got) != 2 || got[0].Seq != 2 {
		t.Fatalf("since(1) = %+v, want seq 2 and 3 from the ring", got)
	}
	if got := c.since(3); len(got) != 0 {
		t.Fatalf("since(3) = %+v, want nothing", got)
	}
}

func TestLineCaptureRotatesAtTwoFiles(t *testing.T) {
	dir := t.TempDir()
	c, err := newLineCapture(dir, 220)
	if err != nil {
		t.Fatal(err)
	}
	defer c.close()
	for i := 0; i < 20; i++ {
		c.add("proxy", "", strings.Repeat("x", 45), time.Unix(int64(i), 0))
	}
	files, err := filepath.Glob(filepath.Join(dir, "llama-swap.log*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 {
		t.Fatalf("rotated files = %v, want current plus one backup", files)
	}
	var total int64
	for _, path := range files {
		st, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if st.Size() > 220 {
			t.Errorf("%s is %d bytes, over cap", path, st.Size())
		}
		total += st.Size()
	}
	if total > 440 {
		t.Errorf("rotated logs total %d bytes, over two-file cap", total)
	}
	lines, _ := readServiceLog(dir)
	if got := len(lines); got == 0 {
		t.Fatal("rotation left no readable lines")
	}
}
