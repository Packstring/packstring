package presets

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/packstring/packstring/internal/flags"
)

func TestApplyReplacesAliasesAndEqualsWithoutTouchingPlacement(t *testing.T) {
	p := Preset{Options: []Option{value("--ctx-size", "32768"), value("--cache-type-k", "q8_0"), value("--flash-attn", "on"), flag("--jinja")}}
	cmd := `"C:\Program Files\llama\llama-server.exe" -m "D:\my models\chat.gguf" -c 4096 --cache-type-k=f16 --flash-attn off --device Vulkan2 --port ${PORT} -ts 60,40`
	got, err := Apply(cmd, p)
	if err != nil {
		t.Fatal(err)
	}
	want := `"C:\Program Files\llama\llama-server.exe" -m "D:\my models\chat.gguf" -c 32768 --cache-type-k=q8_0 --flash-attn on --device Vulkan2 --port ${PORT} -ts 60,40 --jinja`
	if got != want {
		t.Errorf("Apply = %q\nwant   %q", got, want)
	}
}

func TestApplyHandlesMissingValuesAndDuplicateAliases(t *testing.T) {
	p := Preset{Options: []Option{value("--ctx-size", "8192"), value("--flash-attn", "auto"), flag("--embeddings")}}
	got, err := Apply(`llama-server -c 1024 --ctx-size 2048 -fa --temp -0.2`, p)
	if err != nil {
		t.Fatal(err)
	}
	if got != `llama-server -c 8192 -fa auto --temp -0.2 --embeddings` {
		t.Errorf("Apply = %q", got)
	}
}

func TestApplyPreservesQuotedReplacementValue(t *testing.T) {
	p := Preset{Options: []Option{value("--pooling", "mean pool")}}
	got, err := Apply(`llama-server --pooling "old value" --model "model with spaces.gguf"`, p)
	if err != nil {
		t.Fatal(err)
	}
	if got != `llama-server --pooling "mean pool" --model "model with spaces.gguf"` {
		t.Errorf("Apply = %q", got)
	}
}

func TestApplyDoesNotAddManagedFlagsFromPreset(t *testing.T) {
	if _, err := Apply("llama-server --model model.gguf --port ${PORT} --device Vulkan0", Preset{Options: []Option{{Flag: "--device", Value: "Vulkan1", HasValue: true}}}); err == nil {
		t.Fatal("managed placement flag was accepted")
	}
}

func TestFromCommandExtractsOnlyPresetOptions(t *testing.T) {
	got := FromCommand(`llama-server -m "D:\my models\a.gguf" -c 4096 --cache-type-k=q8_0 --device Vulkan0 -fa --temp 0.2 --port ${PORT} --jinja`)
	want := Preset{Options: []Option{
		value("--ctx-size", "4096"), value("--cache-type-k", "q8_0"), value("--flash-attn", "on"),
		value("--temp", "0.2"), flag("--jinja"),
	}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("FromCommand = %+v\nwant          %+v", got, want)
	}
}

func TestStoreLoadSaveRenameDeleteAndMissing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "presets.json")
	s := NewStore(path)
	if err := s.Load(); err != nil {
		t.Fatal(err)
	}
	if len(s.List()) != len(BuiltIns()) {
		t.Fatalf("missing file list = %d, want built-ins", len(s.List()))
	}
	p := Preset{Name: "My setup", Description: "test", Options: []Option{value("-c", "12000")}}
	if err := s.Save(p); err != nil {
		t.Fatal(err)
	}
	if err := s.Rename("My setup", "Renamed"); err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, x := range s.List() {
		if x.Name == "Renamed" {
			found = true
			if x.Options[0].Flag != "--ctx-size" {
				t.Errorf("saved alias was not normalized: %+v", x.Options)
			}
		}
	}
	if !found {
		t.Fatal("renamed preset not found")
	}
	reloaded := NewStore(path)
	if err := reloaded.Load(); err != nil {
		t.Fatal(err)
	}
	if got := reloaded.List(); len(got) != len(BuiltIns())+1 || got[len(got)-1].Name != "Renamed" {
		t.Fatalf("reloaded presets = %+v", got)
	}
	if err := s.Delete("Renamed"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal("save did not create the file:", err)
	}
	if err := s.Delete("Chat"); !errors.Is(err, ErrBuiltIn) {
		t.Fatalf("Delete built-in = %v", err)
	}
	if err := s.Save(Preset{Name: "chat", Options: []Option{flag("--jinja")}}); !errors.Is(err, ErrBuiltIn) {
		t.Fatalf("Save with built-in name = %v", err)
	}
}

func TestStoreCorruptKeepsBuiltInsAndDoesNotCrash(t *testing.T) {
	path := filepath.Join(t.TempDir(), "presets.json")
	if err := os.WriteFile(path, []byte("not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := NewStore(path)
	if err := s.Load(); err == nil || !strings.Contains(err.Error(), "read presets") {
		t.Fatalf("Load corrupt = %v", err)
	}
	list := s.List()
	if len(list) != len(BuiltIns()) {
		t.Fatalf("corrupt file list = %d, want %d built-ins", len(list), len(BuiltIns()))
	}
	if !list[0].BuiltIn {
		t.Fatal("built-in marker lost after corrupt load")
	}
	if err := s.Save(Preset{Name: "Recovered", Options: []Option{flag("--jinja")}}); err != nil {
		t.Fatalf("save after corrupt load = %v", err)
	}
	if len(s.List()) != len(BuiltIns())+1 {
		t.Fatal("recovery save did not retain built-ins")
	}
}

// Every flag and alias a preset can touch must be a name of the same option in
// real llama-server --help output, so a preset can't rewrite another option
// (-t is --threads, not --temp).
func TestSpecsMatchRealHelp(t *testing.T) {
	files, _ := filepath.Glob("../flags/testdata/help-*.txt")
	if len(files) == 0 {
		t.Fatal("no help testdata")
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		cat := flags.Parse(string(b))
		for _, s := range optionSpecs {
			want := lookup(cat, s.canonical)
			if want == nil {
				t.Errorf("%s: %s isn't a llama-server option", filepath.Base(f), s.canonical)
				continue
			}
			for _, a := range s.aliases {
				if got := lookup(cat, a); got == nil || got.Name != want.Name {
					t.Errorf("%s: %s isn't an alias of %s", filepath.Base(f), a, s.canonical)
				}
			}
		}
	}
}

func TestApplyLeavesThreadsAlone(t *testing.T) {
	out, err := Apply(`llama-server -m a.gguf -t 16 -l 15043+1 --port ${PORT}`, Preset{Name: "x", Options: []Option{
		{Flag: "--temp", Value: "0.2", HasValue: true}, {Flag: "--repeat-last-n", Value: "64", HasValue: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	for _, keep := range []string{"-t 16", "-l 15043+1", "--temp 0.2", "--repeat-last-n 64"} {
		if !strings.Contains(out, keep) {
			t.Errorf("Apply = %q, missing %q", out, keep)
		}
	}
}

func TestScopedPresetsAreStoredAndListedForOnlyTheirModel(t *testing.T) {
	s := NewStore(filepath.Join(t.TempDir(), "presets.json"))
	if err := s.Load(); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(Preset{Name: "Long context", ModelPath: `C:\models\a.gguf`, Options: []Option{value("-c", "32768"), value("-ngl", "99"), value("-ncmoe", "3")}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(Preset{Name: "Short context", ModelPath: `C:\models\b.gguf`, Options: []Option{value("-c", "16384")}}); err != nil {
		t.Fatal(err)
	}
	a := s.ListForModel(`c:\models\A.gguf`)
	var seenA, seenB bool
	var scoped Preset
	for _, p := range a {
		seenA = seenA || p.ModelPath == `C:\models\a.gguf`
		seenB = seenB || p.ModelPath == `C:\models\b.gguf`
		if p.ModelPath == `C:\models\a.gguf` {
			scoped = p
		}
	}
	if !seenA || seenB {
		t.Fatalf("presets for A = %+v", a)
	}
	if got := len(s.List()); got != len(BuiltIns())+2 {
		t.Fatalf("all presets = %d", got)
	}
	cmd, err := Apply("llama-server -c 4096 --device CUDA0", scoped)
	if err != nil || !strings.Contains(cmd, "-c 32768") || !strings.Contains(cmd, "--gpu-layers 99") || !strings.Contains(cmd, "--n-cpu-moe 3") || !strings.Contains(cmd, "--device CUDA0") {
		t.Fatalf("reapplying scoped preset = %q (%v)", cmd, err)
	}
}

func lookup(c flags.Catalogue, name string) *flags.Flag {
	for i := range c {
		for _, n := range c[i].Names {
			if n == name {
				return &c[i]
			}
		}
	}
	return nil
}

func TestWithoutDropsOnlyNamedOptions(t *testing.T) {
	p := Preset{Name: "x", Options: []Option{
		{Flag: "--ctx-size", Value: "32768", HasValue: true}, {Flag: "--temp", Value: "0.2", HasValue: true},
	}}
	got := Without(p, "--ctx-size")
	if len(got.Options) != 1 || got.Options[0].Flag != "--temp" || len(p.Options) != 2 {
		t.Errorf("Without = %+v (original %+v)", got.Options, p.Options)
	}
}

// A damaged file is moved aside, not overwritten by the next save.
func TestStoreCorruptFileIsKeptAside(t *testing.T) {
	path := filepath.Join(t.TempDir(), "presets.json")
	if err := os.WriteFile(path, []byte("not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = NewStore(path).Load()
	if b, err := os.ReadFile(path + ".bad"); err != nil || string(b) != "not json" {
		t.Errorf("presets.json.bad = %q, %v", b, err)
	}
}

// One invalid preset is skipped; the others survive, including a later save.
func TestStoreSkipsOnlyTheBadPreset(t *testing.T) {
	path := filepath.Join(t.TempDir(), "presets.json")
	data := `[{"name":"Good","options":[{"flag":"--temp","value":"0.3","hasValue":true}]},
	          {"name":"Bad","options":[{"flag":"--not-a-real-option","value":"8","hasValue":true}]}]`
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	s := NewStore(path)
	if err := s.Load(); err == nil || !strings.Contains(err.Error(), `"Bad"`) {
		t.Errorf("Load = %v, want it to name the skipped preset", err)
	}
	if err := s.Save(Preset{Name: "New", Options: []Option{flag("--jinja")}}); err != nil {
		t.Fatal(err)
	}
	again := NewStore(path)
	if err := again.Load(); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, p := range again.List() {
		if !p.BuiltIn {
			names = append(names, p.Name)
		}
	}
	if !reflect.DeepEqual(names, []string{"Good", "New"}) {
		t.Errorf("user presets after save = %v, want [Good New]", names)
	}
}

func TestFromCommandSkipsBadValues(t *testing.T) {
	p := FromCommand(`llama-server -m a.gguf --jinja=true --temp 0.4 --ctx-size`)
	if _, err := Normalize(Preset{Name: "x", Options: p.Options}); err != nil {
		t.Fatalf("FromCommand result doesn't validate: %v (%+v)", err, p.Options)
	}
	want := []Option{flag("--jinja"), value("--temp", "0.4")}
	if !reflect.DeepEqual(p.Options, want) {
		t.Errorf("FromCommand = %+v, want %+v", p.Options, want)
	}
}

func TestNormalizeNeedsValues(t *testing.T) {
	if _, err := Normalize(Preset{Name: "x", Options: []Option{flag("--ctx-size")}}); err == nil {
		t.Error("--ctx-size without a value should not validate")
	}
}
