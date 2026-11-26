package history

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStoreRotatesAndCapsRows(t *testing.T) {
	dir := t.TempDir()
	s := NewStore(dir)
	s.MaxFileBytes = 180
	s.MaxRows = 3
	s.MaxAge = 100 * 365 * 24 * time.Hour
	s.now = func() time.Time { return time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC) }
	for i := int64(1); i <= 9; i++ {
		if err := s.Append(Line{Kind: "activity", Key: ActivityKey("run", i), RunID: "run", Activity: &Activity{ID: i}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	lines, err := s.Read()
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) > 3 {
		t.Fatalf("stored %d rows, want at most 3", len(lines))
	}
	files, _ := filepath.Glob(filepath.Join(dir, "activity-*.jsonl"))
	if len(files) < 2 {
		t.Fatalf("files = %v, want rotation", files)
	}
	for _, file := range files {
		if _, err := os.Stat(file); err != nil {
			t.Fatal(err)
		}
	}
}

// Rows already on disk are counted once when the store opens (a restart),
// including a row longer than bufio.Scanner's 64 KiB limit, and the cap
// still holds across the restart.
func TestStoreCountsExistingRowsOnce(t *testing.T) {
	dir := t.TempDir()
	body := strings.Repeat("x", 100<<10)
	old := filepath.Join(dir, "activity-2026-11-24.jsonl")
	if err := os.WriteFile(old, []byte(`{"kind":"activity","key":"a","activity":{"id":1,"req":"`+body+`"}}`+"\n"+`{"kind":"activity","key":"b","activity":{"id":2}}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := countFileRows(old); got != 2 {
		t.Fatalf("countFileRows = %d, want 2", got)
	}
	s := NewStore(dir)
	s.MaxRows = 3
	s.MaxAge = 100 * 365 * 24 * time.Hour
	s.now = func() time.Time { return time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { s.Close() })
	for i := int64(3); i <= 4; i++ {
		if err := s.Append(Line{Kind: "activity", Key: ActivityKey("run", i), RunID: "run", Activity: &Activity{ID: i}}); err != nil {
			t.Fatal(err)
		}
	}
	// 2 old + 2 new > 3: the old file goes, its count with it.
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatalf("old file should be pruned, stat err = %v", err)
	}
	if s.rows != 2 {
		t.Fatalf("rows = %d, want 2", s.rows)
	}
	if _, ok := s.counts[old]; ok {
		t.Fatal("pruned file still counted")
	}
}
