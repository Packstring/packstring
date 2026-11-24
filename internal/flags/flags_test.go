package flags

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func helpFile(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestParseGoldenCatalogues(t *testing.T) {
	files := []string{"help-b11393.txt", "help-b12627-vulkan.txt", "help-lmstudio-vulkan.txt"}
	for _, name := range files {
		t.Run(name, func(t *testing.T) {
			cat := Parse(helpFile(t, name))
			if len(cat) <= 150 {
				t.Fatalf("got only %d flags", len(cat))
			}
			for _, flag := range []string{"--ctx-size", "-c", "--device", "-dev", "--flash-attn", "-fa", "--tensor-split", "-ts", "--mmproj", "--jinja", "--port"} {
				if !cat.Has(flag) {
					t.Errorf("catalogue does not have %s", flag)
				}
			}
		})
	}

	old := Parse(helpFile(t, "help-b11393.txt"))
	new := Parse(helpFile(t, "help-b12627-vulkan.txt"))
	if !new.Has("--moe-cache-mib") || !new.Has("--shard") {
		t.Error("new catalogue is missing flags added by b12627")
	}
	if old.Has("--moe-cache-mib") || old.Has("--shard") {
		t.Error("b11393 unexpectedly has flags added by b12627")
	}
	if !old.Has("--defrag-thold") || new.Has("--defrag-thold") {
		t.Error("defrag-thold version difference was not parsed")
	}
}

func TestParseCRLF(t *testing.T) {
	help := helpFile(t, "help-b12627-vulkan.txt")
	lf := Parse(help)
	crlf := Parse(strings.ReplaceAll(help, "\n", "\r\n"))
	if !reflect.DeepEqual(crlf, lf) {
		t.Fatalf("CRLF catalogue differs from LF catalogue")
	}
}

func TestParseFlagDetails(t *testing.T) {
	cat := Parse(helpFile(t, "help-b11393.txt"))
	var ctx Flag
	for _, f := range cat {
		if f.Names[0] == "-c" {
			ctx = f
			break
		}
	}
	if !reflect.DeepEqual(ctx.Names, []string{"-c", "--ctx-size"}) || !ctx.TakesValue || ctx.EnvVar != "LLAMA_ARG_CTX_SIZE" {
		t.Fatalf("ctx flag = %+v", ctx)
	}
	if !strings.Contains(ctx.Description, "size of the prompt context") {
		t.Errorf("ctx description = %q", ctx.Description)
	}
	if cat.Has("--no-perf") == false {
		t.Error("separate --no- form was not recorded")
	}
}

func TestUnknown(t *testing.T) {
	cat := Catalogue{
		{Names: []string{"--known", "-k"}, TakesValue: true},
		{Names: []string{"--switch"}},
	}
	args := []string{"llama-server", "--known", "-1", "-", "--unknown=value", "--switch", "--other", "-9", "-k", "value", "--unknown"}
	want := []string{"--unknown", "--other"}
	if got := Unknown(args, cat); !reflect.DeepEqual(got, want) {
		t.Errorf("Unknown = %v, want %v", got, want)
	}
	if got := Unknown(args, nil); got != nil {
		t.Errorf("Unknown with nil catalogue = %v", got)
	}
}

func TestCacheUsesBinaryMetadataAndInjectsExec(t *testing.T) {
	path := filepath.Join(t.TempDir(), "llama-server")
	if err := os.WriteFile(path, []byte("one"), 0o755); err != nil {
		t.Fatal(err)
	}
	calls := 0
	c := Cache{Exec: func(ctx context.Context, binary string, env []string) ([]byte, error) {
		calls++
		if binary != path || len(env) != 1 || env[0] != "PATH=x" {
			t.Errorf("runner got %q %v", binary, env)
		}
		return []byte("--known\n"), nil
	}}
	if _, err := c.List(context.Background(), path, []string{"PATH=x"}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.List(context.Background(), path, []string{"PATH=x"}); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("runner called %d times before binary change", calls)
	}
	if err := os.WriteFile(path, []byte("changed"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := c.List(context.Background(), path, []string{"PATH=x"}); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Errorf("runner called %d times after binary change, want 2", calls)
	}
}

// A help line longer than bufio.Scanner's 64 KB limit must not stop parsing.
func TestParseLongLine(t *testing.T) {
	help := "-a, --alpha N   " + strings.Repeat("x", 70<<10) + "\n--beta          after the long line\n"
	cat := Parse(help)
	if !cat.Has("--alpha") || !cat.Has("--beta") {
		t.Errorf("Parse with a long line found %d flags, want --alpha and --beta", len(cat))
	}
}
