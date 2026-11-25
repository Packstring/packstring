package history

import (
	"os"
	"path/filepath"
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
