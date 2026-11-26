package service

import (
	"path/filepath"
	"reflect"
	goruntime "runtime"
	"strings"
	"testing"
)

func TestServiceSIDMatchesWindows(t *testing.T) {
	// From `sc.exe showsid PackstringLlamaSwap` on the dev PC.
	want := "S-1-5-80-2108274101-2636401036-2887499166-92904967-685501690"
	if got := ServiceSID("PackstringLlamaSwap"); got != want {
		t.Fatalf("ServiceSID = %s, want %s", got, want)
	}
	if ServiceSID("packstringllamaswap") != want {
		t.Fatal("ServiceSID should ignore case, as Windows does")
	}
}

// The real config.yaml's shape: a ROCm build under %LOCALAPPDATA%, a model
// and its mmproj in one folder, a PATH env entry, ${PORT}.
const realConfig = `healthCheckTimeout: 300
macros:
  models: C:\Users\alice\models
models:
  inkling:
    cmd: |-
      C:\Users\alice\AppData\Local\Packstring\builds\b12631-rocm-10.0\llama-server.exe --port ${PORT} -m ${models}\unsloth\Inkling-2-Mini-GGUF\Inkling-2-Mini-UD-Q4_K_XL.gguf --device ROCm0 -ngl 999 --mmproj C:\Users\alice\models\unsloth\Inkling-2-Mini-GGUF\mmproj-F16.gguf --jinja
    env:
      - 'PATH=C:\Program Files\AMD\ROCm\7.2\bin;${env.PATH}'
  qwen:
    cmd: >
      "C:\Users\alice\AppData\Local\Packstring\builds\b12631-vulkan\llama-server.exe"
      --port ${PORT}
      --model=D:\gguf\qwen\Qwen3-8B-Q4_K_M.gguf
      --lora C:\missing\adapter.gguf
`

func TestAccessPathsRealConfig(t *testing.T) {
	if goruntime.GOOS != "windows" {
		t.Skip("Windows paths")
	}
	files := map[string]bool{
		`C:\Users\alice\AppData\Local\Packstring\builds\b12631-rocm-10.0\llama-server.exe`: false,
		`C:\Users\alice\models\unsloth\Inkling-2-Mini-GGUF\Inkling-2-Mini-UD-Q4_K_XL.gguf`: false,
		`C:\Users\alice\models\unsloth\Inkling-2-Mini-GGUF\mmproj-F16.gguf`:                false,
		`C:\Users\alice\AppData\Local\Packstring\builds\b12631-vulkan\llama-server.exe`:    false,
		`D:\gguf\qwen\Qwen3-8B-Q4_K_M.gguf`:                                               false,
		`C:\Users\alice\AppData\Local\Microsoft\WinGet\Packages\llama-swap\llama-swap.exe`: false,
	}
	stat := func(p string) (bool, bool) {
		isDir, ok := files[p]
		return isDir, ok
	}
	got := AccessPaths(`C:\Users\alice\AppData\Local\Microsoft\WinGet\Packages\llama-swap\llama-swap.exe`,
		`C:\Users\alice\AppData\Roaming\Packstring\config.yaml`, realConfig, stat)
	want := []Grant{
		{`C:\Users\alice\AppData\Local\Microsoft\WinGet\Packages\llama-swap`, GrantTree},
		{`C:\Users\alice\AppData\Local\Packstring\builds\b12631-rocm-10.0`, GrantTree},
		{`C:\Users\alice\AppData\Local\Packstring\builds\b12631-vulkan`, GrantTree},
		{`C:\Users\alice\models\unsloth\Inkling-2-Mini-GGUF`, GrantTree},
		{`D:\gguf\qwen`, GrantTree},
		{`C:\Users\alice\AppData\Roaming\Packstring\config.yaml`, GrantFile},
		{`C:\Users\alice\AppData\Roaming\Packstring`, GrantList},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("AccessPaths:\n got %v\nwant %v", got, want)
	}
	for _, g := range got {
		// Never the whole profile or AppData: only the folders in use.
		if strings.EqualFold(g.Path, `C:\Users\alice`) || strings.EqualFold(filepath.Base(g.Path), "AppData") {
			t.Fatalf("grant too wide: %v", g)
		}
	}
}

func TestAccessPathsNestedFoldersCollapse(t *testing.T) {
	if goruntime.GOOS != "windows" {
		t.Skip("Windows paths")
	}
	cfg := `models:
  a:
    cmd: C:\m\x.gguf C:\m\sub\y.gguf C:\m
`
	stat := func(p string) (bool, bool) { return p == `C:\m`, true }
	got := AccessPaths(`C:\m\llama-swap.exe`, `C:\m\config.yaml`, cfg, stat)
	want := []Grant{{`C:\m`, GrantTree}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestAccessPathsQuotedFlagValue(t *testing.T) {
	if goruntime.GOOS != "windows" {
		t.Skip("Windows paths")
	}
	cfg := `models:
  a:
    cmd: C:\bin\llama-server.exe --model="C:\models\x.gguf"
`
	stat := func(p string) (bool, bool) { return false, true }
	got := AccessPaths(`C:\bin\llama-swap.exe`, `C:\cfg\config.yaml`, cfg, stat)
	for _, g := range got {
		if g.Path == `C:\models` && g.Kind == GrantTree {
			return
		}
	}
	t.Fatalf("quoted --model folder not granted: %v", got)
}
