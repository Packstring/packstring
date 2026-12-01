package diagbundle

import (
	"archive/zip"
	"bytes"
	"io"
	"strings"
	"testing"
)

func TestWriteRedactsSensitiveData(t *testing.T) {
	const home = `C:\Users\alice`
	in := Input{
		UserHome: home,
		Logs:     []LogFile{{Name: `packstring-2026-11-24.jsonl`, Data: []byte(`cmd --api-key secret Authorization: Bearer abcdefghijklmnop hf_AbCdEfGhIjKlMnOpQrStUvWx C:\Users\alice\models\a.gguf`)}},
		Config:   []byte("model: C:\\Users\\alice\\model.gguf\nkey: --api-key secret\napiKey: config-secret\nhfUser: private-user\n"),
		Settings: []byte(`{"modelDir":"C:\\Users\\alice\\models","token":"hf_AbCdEfGhIjKlMnOpQrStUvWx","password":"settings-secret","API_KEY":"json-secret"}`),
		System: SystemInfo{
			OS:       `windows C:\Users\alice`,
			Backends: []Backend{{Path: `C:\Users\alice\llama-server.exe`}},
		},
	}
	var buf bytes.Buffer
	if err := Write(&buf, in); err != nil {
		t.Fatal(err)
	}
	z, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatal(err)
	}
	var all strings.Builder
	var names []string
	for _, file := range z.File {
		names = append(names, file.Name)
		opened, err := file.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(opened)
		_ = opened.Close()
		if err != nil {
			t.Fatal(err)
		}
		all.Write(data)
	}
	got := all.String()
	for _, secret := range []string{"hf_AbCdEfGhIjKlMnOpQrStUvWx", "--api-key secret", "Bearer abcdefghijklmnop", "config-secret", "private-user", "settings-secret", "json-secret", home, `C:/Users/alice`} {
		if strings.Contains(got, secret) {
			t.Errorf("bundle contains %q", secret)
		}
	}
	for _, want := range []string{"%USERPROFILE%", "<redacted>"} {
		if !strings.Contains(got, want) {
			t.Errorf("bundle does not contain %q", want)
		}
	}
	if !strings.Contains(strings.Join(names, "\n"), "README.txt") {
		t.Error("bundle has no README.txt")
	}
}

// A home path followed by a quote, comma or space (as in JSON, or prose)
// used to slip through; a longer folder name that merely starts the same
// (Freddie) must not be touched.
func TestRedactHomeAtAnyBoundary(t *testing.T) {
	const home = `C:\Users\alice`
	cases := map[string]string{
		`{"dir":"C:\\Users\\alice"}`:       `{"dir":"%USERPROFILE%"}`,
		`home C:\Users\alice, then more`:   `home %USERPROFILE%, then more`,
		`at C:/Users/alice done`:           `at %USERPROFILE% done`,
		`D:\data\alice\x`:                  `D:\data\%USERNAME%\x`,
		`C:\Users\alicedie\x and Fredrick`: `C:\Users\alicedie\x and Fredrick`,
	}
	for in, want := range cases {
		if got := redact(in, home); got != want {
			t.Errorf("redact(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestWriteCapsLogsNewestFirst(t *testing.T) {
	newest := []byte(strings.Repeat("new", 4<<20))
	old := []byte(strings.Repeat("old", 4<<20))
	in := Input{Logs: []LogFile{
		{Name: "new.jsonl", Data: newest},
		{Name: "old.jsonl", Data: old},
	}}
	var buf bytes.Buffer
	if err := Write(&buf, in); err != nil {
		t.Fatal(err)
	}
	z, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatal(err)
	}
	var total int
	for _, file := range z.File {
		if !strings.HasPrefix(file.Name, "logs/") {
			continue
		}
		total += int(file.UncompressedSize64)
	}
	if total != maxLogBytes {
		t.Fatalf("log size = %d, want %d", total, maxLogBytes)
	}
	if len(z.File) < 2 || z.File[0].Name != "logs/new.jsonl" || z.File[1].Name != "logs/old.jsonl" {
		t.Errorf("log order = %v", z.File)
	}
}

// A drive or filesystem root as "home" must not redact every "C:" or path.
func TestRedactIgnoresRootHome(t *testing.T) {
	const in = `C:\models\a.gguf and /var/log`
	for _, home := range []string{`C:\`, `C:`, `/`, `\`} {
		if got := redact(in, home); got != in {
			t.Errorf("redact with home %q = %q, want it unchanged", home, got)
		}
	}
}
