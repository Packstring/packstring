package main

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestBuildUsers(t *testing.T) {
	exe := `C:\Users\me\AppData\Local\Packstring\builds\b12627-cuda-12.4\llama-server.exe`
	text := "" + `
macros:
  SERVER: '` + exe + `'
models:
  used:
    cmd: "${SERVER} --model model.gguf"
  other:
    cmd: "C:\\tools\\llama-server.exe --model model.gguf"
  not-server:
    cmd: "C:\\tools\\other.exe --model model.gguf"
`
	if got := buildUsers(text, exe); !reflect.DeepEqual(got, []string{"used"}) {
		t.Fatalf("buildUsers = %v, want [used]", got)
	}
}

func TestFolderSize(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "nested"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "one.dll"), []byte("1234"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "nested", "two.dll"), []byte("123456"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := folderSize(dir)
	if err != nil || got != 10 {
		t.Fatalf("folderSize = %d, %v; want 10", got, err)
	}
}

func TestModelDownloadPauseResumeState(t *testing.T) {
	cancelled := false
	job := &ModelDownload{State: "running", cancel: func() { cancelled = true }}
	pauseModelDownload(job)
	if job.State != "paused" || !cancelled {
		t.Fatalf("pause = state %q, cancelled %v", job.State, cancelled)
	}
	ctx, cancel := context.WithCancel(context.Background())
	resumeModelDownload(job, ctx, cancel)
	if job.State != "running" || job.Error != "" || job.ctx != ctx {
		t.Fatalf("resume = state %q, error %q, ctx replaced %v", job.State, job.Error, job.ctx == ctx)
	}
	cancel()
}
