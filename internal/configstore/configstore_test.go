package configstore

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func readExample(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("testdata/config.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// changedLines returns how many lines differ between a and b, ignoring the
// common prefix and suffix (i.e. the size of the edited region in each).
func changedLines(a, b string) (int, int) {
	la, lb := strings.Split(a, "\n"), strings.Split(b, "\n")
	p := 0
	for p < len(la) && p < len(lb) && la[p] == lb[p] {
		p++
	}
	s := 0
	for s < len(la)-p && s < len(lb)-p && la[len(la)-1-s] == lb[len(lb)-1-s] {
		s++
	}
	return len(la) - p - s, len(lb) - p - s
}

func TestExampleConfigIsValid(t *testing.T) {
	if probs := Validate([]byte(readExample(t))); len(probs) != 0 {
		t.Fatalf("upstream example should validate cleanly, got %d problems, first: %+v", len(probs), probs[0])
	}
}

func TestValidateReportsLines(t *testing.T) {
	src := "healthCheckTimeout: 300\n\nmodels:\n  qwen:\n    ttl: 60\n"
	probs := Validate([]byte(src))
	if len(probs) == 0 {
		t.Fatal("missing cmd should be reported")
	}
	if probs[0].Line != 4 || probs[0].Path != "/models/qwen" {
		t.Errorf("got %+v, want line 4 at /models/qwen", probs[0])
	}

	probs = Validate([]byte("models:\n  a: [unclosed\n"))
	if len(probs) != 1 || probs[0].Source != "yaml" || probs[0].Line == 0 {
		t.Errorf("yaml error: %+v", probs)
	}

	probs = Validate([]byte("healthCheckTimeout: soon\nmodels: {}\n"))
	if len(probs) == 0 || probs[0].Line != 1 {
		t.Errorf("wrong type should point at line 1: %+v", probs)
	}
}

func TestSetValueEveryExampleModel(t *testing.T) {
	src := readExample(t)
	models, err := Models(src)
	if err != nil || len(models) == 0 {
		t.Fatalf("models: %v (%d)", err, len(models))
	}
	unsafe := 0
	for _, m := range models {
		// TTL: replaces an existing scalar or inserts a new key.
		out, err := SetValue(src, []string{"models", m.ID, "ttl"}, 123)
		if errors.Is(err, ErrUnsafeEdit) {
			unsafe++
			continue
		}
		if err != nil {
			t.Fatalf("%s ttl: %v", m.ID, err)
		}
		if del, add := changedLines(src, out); del > 1 || add > 1 {
			t.Errorf("%s ttl: edit touched %d/%d lines", m.ID, del, add)
		}
		if p := Validate([]byte(out)); len(p) != 0 {
			t.Errorf("%s ttl: result invalid: %+v", m.ID, p[0])
		}

		// cmd: multi-line replacement (cmd is often a block scalar).
		newCmd := "llama-server --port ${PORT}\n  -m /models/" + m.ID + ".gguf\n"
		out, err = SetValue(src, []string{"models", m.ID, "cmd"}, newCmd)
		if errors.Is(err, ErrUnsafeEdit) {
			unsafe++
			continue
		}
		if err != nil {
			t.Fatalf("%s cmd: %v", m.ID, err)
		}
		got, _ := Models(out)
		for _, g := range got {
			if g.ID == m.ID && g.Cmd != newCmd {
				t.Errorf("%s cmd = %q, want %q", m.ID, g.Cmd, newCmd)
			}
		}
	}
	t.Logf("%d models; %d edits fell back to the raw editor", len(models), unsafe)
	if unsafe > len(models)/4 {
		t.Errorf("too many unsafe edits: %d", unsafe)
	}
}

func TestSetValueKeepsCommentsAndStyle(t *testing.T) {
	src := "models:\n  a:\n    cmd: llama-server -m a.gguf   # main model\n    ttl: 60 # seconds\n    name: \"Model A\"\n"
	out, err := SetValue(src, []string{"models", "a", "ttl"}, 300)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "    ttl: 300 # seconds\n") {
		t.Errorf("comment lost:\n%s", out)
	}
	out, err = SetValue(out, []string{"models", "a", "name"}, "Model B")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `name: "Model B"`) {
		t.Errorf("quote style lost:\n%s", out)
	}
	out, err = SetValue(out, []string{"models", "a", "cmd"}, "llama-server -m b.gguf")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "cmd: llama-server -m b.gguf   # main model\n") {
		t.Errorf("cmd comment lost:\n%s", out)
	}
}

func TestSetValueQuotesWhenNeeded(t *testing.T) {
	src := "models:\n  a:\n    cmd: x\n    name: plain\n"
	for _, v := range []string{"yes", "123", "a: b", "#hash", " padded", "with \"quotes\""} {
		out, err := SetValue(src, []string{"models", "a", "name"}, v)
		if err != nil {
			t.Fatalf("%q: %v", v, err)
		}
		m, _ := Models(out)
		if m[0].Name != v {
			t.Errorf("%q round-tripped as %q", v, m[0].Name)
		}
	}
}

func TestAddModelToStarterConfig(t *testing.T) {
	src := "# llama-swap configuration, created by Packstring.\n\nhealthCheckTimeout: 300\n\nmodels: {}\n"
	type model struct {
		Cmd string `yaml:"cmd"`
		TTL int    `yaml:"ttl,omitempty"`
	}
	out, err := AddMapping(src, []string{"models"}, "qwen3-8b", model{Cmd: "llama-server --port ${PORT}\n-m qwen.gguf\n", TTL: 600})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "# llama-swap configuration, created by Packstring.\n\nhealthCheckTimeout: 300\n\nmodels:\n  qwen3-8b:\n") {
		t.Errorf("unexpected layout:\n%s", out)
	}
	if p := Validate([]byte(out)); len(p) != 0 {
		t.Fatalf("invalid: %+v\n%s", p, out)
	}
	// A second model goes after the first, at the same indentation.
	out, err = AddMapping(out, []string{"models"}, "coder", model{Cmd: "llama-server -m coder.gguf"})
	if err != nil {
		t.Fatal(err)
	}
	ms, _ := Models(out)
	if len(ms) != 2 || ms[1].ID != "coder" {
		t.Fatalf("models: %+v\n%s", ms, out)
	}
	if _, err := AddMapping(out, []string{"models"}, "coder", model{Cmd: "x"}); err == nil {
		t.Error("adding a duplicate should fail")
	}
}

func TestCRLFIsPreserved(t *testing.T) {
	src := "models:\r\n  a:\r\n    cmd: x\r\n    ttl: 1\r\n"
	out, err := SetValue(src, []string{"models", "a", "ttl"}, 2)
	if err != nil {
		t.Fatal(err)
	}
	if out != "models:\r\n  a:\r\n    cmd: x\r\n    ttl: 2\r\n" {
		t.Errorf("got %q", out)
	}
	out, err = SetValue(out, []string{"models", "a", "name"}, "A")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(out, "\r\n") != strings.Count(out, "\n") {
		t.Errorf("mixed line endings: %q", out)
	}
}

func TestStoreSaveBackupsAndConflicts(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	orig := readExample(t)
	os.WriteFile(path, []byte(orig), 0o644)
	s := New(path)
	s.KeepBackup = 3

	d, err := s.Load()
	if err != nil || d.Text != orig {
		t.Fatalf("load: %v", err)
	}

	// Saving unchanged text is a no-op and byte-identical.
	d2, err := s.Save(d.Text, d.Hash)
	if err != nil || d2.Text != orig {
		t.Fatalf("no-op save: %v", err)
	}
	if b, _ := s.Backups(); len(b) != 0 {
		t.Errorf("no-op save made a backup")
	}

	// A real save writes a backup of the previous content.
	edited := strings.Replace(orig, "healthCheckTimeout", "healthCheckTimeout", 1) + "\n# edited\n"
	d3, err := s.Save(edited, d.Hash)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); string(got) != edited {
		t.Fatal("file content differs from what was saved")
	}
	b, _ := s.Backups()
	if len(b) != 1 {
		t.Fatalf("backups = %d", len(b))
	}
	if bk, _ := os.ReadFile(b[0]); string(bk) != orig {
		t.Error("backup doesn't hold the previous content")
	}

	// Someone edits the file in Notepad; our stale save must be refused.
	os.WriteFile(path, []byte(edited+"# notepad\n"), 0o644)
	if _, err := s.Save(edited+"# mine\n", d3.Hash); !errors.Is(err, ErrConflict) {
		t.Fatalf("err = %v, want ErrConflict", err)
	}

	// Backups are pruned to KeepBackup.
	cur, _ := s.Load()
	for i := 0; i < 5; i++ {
		time.Sleep(2 * time.Millisecond)
		cur, err = s.Save(cur.Text+"#\n", cur.Hash)
		if err != nil {
			t.Fatal(err)
		}
	}
	if b, _ := s.Backups(); len(b) != 3 {
		t.Errorf("backups after prune = %d, want 3", len(b))
	}
}

func TestHistorySnapshotsAndIDs(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	orig := "models: {}\n"
	if err := os.WriteFile(path, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	s := New(path)
	s.KeepBackup = 2

	snap, err := s.Snapshot("Before the edit")
	if err != nil {
		t.Fatal(err)
	}
	if snap.Name != "Before the edit" || !s.isNamedID(snap.ID) {
		t.Fatalf("snapshot = %+v", snap)
	}
	if got, err := s.Read(snap.ID); err != nil || string(got) != orig {
		t.Fatalf("read snapshot: %q, %v", got, err)
	}
	time.Sleep(2 * time.Millisecond)

	cur, err := s.Load()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		cur, err = s.Save(cur.Text+"# edit\n", cur.Hash)
		if err != nil {
			t.Fatal(err)
		}
	}
	versions, err := s.History()
	if err != nil {
		t.Fatal(err)
	}
	if len(versions) != 3 {
		t.Fatalf("history length = %d, want named snapshot plus two backups: %+v", len(versions), versions)
	}
	if versions[len(versions)-1].Name != snap.Name {
		t.Errorf("history names = %+v, want snapshot last by time", versions)
	}
	for _, v := range versions[:2] {
		if v.Name != "" || v.Size == 0 {
			t.Errorf("automatic version = %+v", v)
		}
	}

	if err := s.Rename(snap.ID, "Renamed"); err != nil {
		t.Fatal(err)
	}
	versions, err = s.History()
	if err != nil || versions[len(versions)-1].Name != "Renamed" {
		t.Fatalf("renamed history = %+v, %v", versions, err)
	}
	if err := s.Delete(snap.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Read(snap.ID); err == nil {
		t.Error("deleted snapshot is still readable")
	}

	for _, id := range []string{"../config.yaml", `..\config.yaml`, "..hidden", "a/b", "config.yaml"} {
		if _, err := s.Read(id); err == nil {
			t.Errorf("Read(%q) succeeded", id)
		}
	}
	safe, err := s.Snapshot("Release / 1 ..")
	if err != nil || strings.ContainsAny(safe.ID, `/\\`) || strings.Contains(safe.ID, "..") {
		t.Fatalf("unsafe snapshot id: %+v, %v", safe, err)
	}
	found := false
	for _, v := range mustHistory(t, s) {
		if v.ID == safe.ID && v.Name == "Release / 1 .." {
			found = true
		}
	}
	if !found {
		t.Error("snapshot display name was not retained safely")
	}
	if err := s.Rename(filepath.Base(mustFirstBackup(t, s)), "name"); err == nil {
		t.Error("renamed an automatic backup")
	}
}

func mustHistory(t *testing.T, s *Store) []Version {
	t.Helper()
	h, err := s.History()
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func mustFirstBackup(t *testing.T, s *Store) string {
	t.Helper()
	b, err := s.Backups()
	if err != nil || len(b) == 0 {
		t.Fatalf("backups: %v (%d)", err, len(b))
	}
	return b[0]
}

func TestWatchSeesExternalChange(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	os.WriteFile(path, []byte("models: {}\n"), 0o644)
	s := New(path)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	got := make(chan Doc, 1)
	go s.Watch(ctx, 50*time.Millisecond, func(d Doc) { got <- d })
	time.Sleep(100 * time.Millisecond)
	os.WriteFile(path, []byte("models: {}\n# changed\n"), 0o644)
	select {
	case d := <-got:
		if !strings.Contains(d.Text, "# changed") {
			t.Errorf("text = %q", d.Text)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("change not seen")
	}
}

// Runs only when a real llama-swap is installed.
func TestValidateWithRealLlamaSwap(t *testing.T) {
	bin := os.Getenv("LLAMA_SWAP_BIN")
	if bin == "" {
		bin = filepath.Join(os.Getenv("LOCALAPPDATA"), "Programs", "llama-swap", "llama-swap.exe")
	}
	if _, err := exec.LookPath(bin); err != nil {
		t.Skip("llama-swap not installed")
	}

	// The upstream example contains placeholders (a Tailcat token, a cmd
	// without ${PORT}) that llama-swap -validate rejects, so use a realistic
	// dual-GPU config, edit it with our editor, and require llama-swap to
	// accept the result.
	b, err := os.ReadFile("testdata/dual-gpu.yaml")
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	if p := Validate(b); len(p) != 0 {
		t.Fatalf("schema: %+v", p)
	}
	probs, err := ValidateWithBinary(context.Background(), bin, b)
	if err != nil || len(probs) != 0 {
		t.Fatalf("dual-gpu.yaml should pass llama-swap -validate: %v %+v", err, probs)
	}

	edited, err := SetValue(src, []string{"models", "chat-qwen3-32b", "ttl"}, 600)
	if err != nil {
		t.Fatal(err)
	}
	edited, err = SetValue(edited, []string{"models", "coder-qwen3-14b", "cmd"},
		"${cuda} --port ${PORT} --device CUDA0 -m ${models}/coder.gguf\n-ngl 999\n")
	if err != nil {
		t.Fatal(err)
	}
	type model struct {
		Cmd string `yaml:"cmd"`
		TTL int    `yaml:"ttl"`
	}
	edited, err = AddMapping(edited, []string{"models"}, "chat-llama-70b", model{
		Cmd: "${vulkan} --port ${PORT} --device Vulkan0,Vulkan1 -sm layer -ts 60,40 -m ${models}/llama-70b.gguf",
		TTL: 900,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(edited, "    ttl: 600 # unload after 30 min idle") {
		t.Errorf("inline comment lost:\n%s", edited)
	}
	if !strings.Contains(edited, "# --- 4070 Ti SUPER lane (CUDA build) ---") {
		t.Error("section comment lost")
	}
	probs, err = ValidateWithBinary(context.Background(), bin, []byte(edited))
	if err != nil || len(probs) != 0 {
		t.Errorf("edited config should pass llama-swap -validate: %v %+v\n%s", err, probs, edited)
	}

	// And llama-swap's own semantic checks surface as problems.
	probs, err = ValidateWithBinary(context.Background(), bin, []byte("models:\n  a:\n    cmd: llama-server -m x.gguf\n"))
	if err != nil || len(probs) != 1 {
		t.Fatalf("broken config should fail: %v %+v", err, probs)
	}
	t.Logf("llama-swap says: %s", probs[0].Message)
}

// Backups made by earlier releases (local time, millisecond names) must not
// outrank new ones when pruning, or the newest backup is the one deleted.
func TestPruneKeepsNewBackupAfterUpgrade(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte("a: 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := New(path)
	s.KeepBackup = 2
	if err := os.MkdirAll(s.backupDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	for i, ago := range []time.Duration{2 * time.Minute, time.Minute} {
		name := "config-" + time.Now().Add(-ago).Format("20060102-150405.000") + ".yaml"
		if err := os.WriteFile(filepath.Join(s.backupDir(), name), []byte{byte('0' + i)}, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Save("a: 2\n", ""); err != nil {
		t.Fatal(err)
	}
	all, err := s.Backups()
	if err != nil || len(all) != 2 {
		t.Fatalf("Backups = %v, %v; want 2", all, err)
	}
	if b, _ := os.ReadFile(all[0]); string(b) != "a: 1\n" {
		t.Errorf("newest backup holds %q, want the config before the save", b)
	}
}

// Glob metacharacters in the config's name must not hide its backups.
func TestBackupsWithBracketsInName(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config[1].yaml")
	if err := os.WriteFile(path, []byte("a: 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := New(path)
	if _, err := s.Save("a: 2\n", ""); err != nil {
		t.Fatal(err)
	}
	if all, err := s.Backups(); err != nil || len(all) != 1 {
		t.Errorf("Backups = %v, %v; want 1", all, err)
	}
}

// A snapshot whose file was deleted by hand can still be removed from the list.
func TestDeleteSnapshotWithMissingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("a: 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := New(path)
	v, err := s.Snapshot("good")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(s.backupDir(), v.ID)); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(v.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	names, err := s.metadata()
	if err != nil || names[v.ID] != "" {
		t.Errorf("metadata still names %s: %v, %v", v.ID, names, err)
	}
}
