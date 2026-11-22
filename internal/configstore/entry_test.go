package configstore

import (
	"strings"
	"testing"
)

const moveSrc = `# my models
models:
  chat:
    # pinned to the 4070
    cmd: |
      C:\cuda\llama-server.exe --port ${PORT}
      -m D:\m.gguf --device CUDA0
    env:
    - "PATH=C:\\lms\\vendor;${env.PATH}"
    capacities: {rtx: 3000}
    ttl: 300 # keep
  other:
    cmd: x --port ${PORT}
`

func TestReplaceEntry(t *testing.T) {
	out, err := ReplaceEntry(moveSrc, []string{"models", "chat", "capacities"}, map[string]int{"xtx": 3100})
	if err != nil {
		t.Fatal(err)
	}
	out, err = ReplaceEntry(out, []string{"models", "chat", "env"}, []string{"A=1"})
	if err != nil {
		t.Fatal(err)
	}
	for _, keep := range []string{"# my models", "# pinned to the 4070", "ttl: 300 # keep", "other:"} {
		if !strings.Contains(out, keep) {
			t.Errorf("lost %q:\n%s", keep, out)
		}
	}
	ms, _ := Models(out)
	if ms[0].Capacities["xtx"] != 3100 || len(ms[0].Capacities) != 1 || len(ms[0].Env) != 1 || ms[0].Env[0] != "A=1" || ms[0].TTL != 300 {
		t.Errorf("model = %+v\n%s", ms[0], out)
	}
}

func TestDeleteEntry(t *testing.T) {
	out, err := DeleteEntry(moveSrc, []string{"models", "chat", "env"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "vendor") || !strings.Contains(out, "capacities") {
		t.Errorf("delete went wrong:\n%s", out)
	}
	if same, err := DeleteEntry(out, []string{"models", "chat", "env"}); err != nil || same != out {
		t.Error("deleting a missing key should be a no-op")
	}
	if _, err := DeleteEntry(moveSrc, []string{"models", "other", "cmd"}); err == nil {
		t.Error("removing a model's only key should be refused")
	}
}

func TestReplaceEntryAddsMissing(t *testing.T) {
	out, err := ReplaceEntry(moveSrc, []string{"models", "other", "capacities"}, map[string]int{"xtx": 1})
	if err != nil {
		t.Fatal(err)
	}
	ms, _ := Models(out)
	if ms[1].Capacities["xtx"] != 1 {
		t.Errorf("%+v", ms[1])
	}
}
