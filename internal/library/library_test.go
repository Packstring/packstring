package library

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, path string, size int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, make([]byte, size), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestScan(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "pub", "qwen-GGUF", "Qwen-Q4_K_M.gguf"), 3<<20)
	write(t, filepath.Join(root, "pub", "qwen-GGUF", "mmproj-Qwen-BF16.gguf"), 1<<20)
	write(t, filepath.Join(root, "big", "Big-Q4-00001-of-00002.gguf"), 2<<20)
	write(t, filepath.Join(root, "big", "Big-Q4-00002-of-00002.gguf"), 2<<20)
	write(t, filepath.Join(root, "notes.txt"), 1)

	got := Scan([]string{root, filepath.Join(root, "missing")})
	if len(got) != 2 {
		t.Fatalf("got %d entries: %+v", len(got), got)
	}
	big, qwen := got[0], got[1]
	if big.Name != "Big-Q4" || big.FileMiB != 4 || !strings.HasSuffix(big.Path, "00001-of-00002.gguf") {
		t.Errorf("split model = %+v", big)
	}
	if qwen.Name != "Qwen-Q4_K_M" || qwen.Folder != "pub/qwen-GGUF" || !strings.HasSuffix(qwen.MMProj, "mmproj-Qwen-BF16.gguf") {
		t.Errorf("qwen = %+v", qwen)
	}
}

func TestScanShardsWithBrackets(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "[Q4_K_M]")
	write(t, filepath.Join(dir, "x[model]-00001-of-00003.gguf"), 1<<20)
	write(t, filepath.Join(dir, "x[model]-00002-of-00003.gguf"), 2<<20)
	write(t, filepath.Join(dir, "x[model]-00003-of-00003.gguf"), 3<<20)

	got := Scan([]string{root})
	if len(got) != 1 || got[0].Name != "x[model]" || got[0].FileMiB != 6 {
		t.Fatalf("got %+v, want one six-MiB sharded model", got)
	}
}

func TestLMStudioBackends(t *testing.T) {
	root := t.TempDir()
	be := filepath.Join(root, "extensions", "backends")
	cuda := filepath.Join(be, "llama.cpp-win-x86_64-nvidia-cuda12-avx2-2.49.0")
	write(t, filepath.Join(cuda, "llama-server.exe"), 1)
	write(t, filepath.Join(cuda, "backend-manifest.json"), 0)
	os.WriteFile(filepath.Join(cuda, "backend-manifest.json"), []byte(`{"version":"2.49.0","gpu":{"framework":"CUDA"},
		"vendor_lib_package_names":["win-llama-cuda12-vendor-v2"],
		"engine_protocol_server":{"executable_relative_path":"llama-server.exe"}}`), 0o644)
	os.MkdirAll(filepath.Join(be, "vendor", "win-llama-cuda12-vendor-v2"), 0o755)
	// An engine folder without llama-server.exe is skipped.
	noexe := filepath.Join(be, "llama.cpp-win-x86_64-nvidia-cuda-avx2-2.66.0")
	write(t, filepath.Join(noexe, "backend-manifest.json"), 0)
	os.WriteFile(filepath.Join(noexe, "backend-manifest.json"), []byte(`{"version":"2.66.0","gpu":{"framework":"CUDA"},"engine_protocol_server":{"executable_relative_path":"llama-server.exe"}}`), 0o644)

	got := lmStudioBackends(root)
	if len(got) != 1 {
		t.Fatalf("got %+v", got)
	}
	b := got[0]
	if b.Framework != "CUDA" || b.Label != "LM Studio CUDA 12 · 2.49.0" {
		t.Errorf("backend = %+v", b)
	}
	want := "PATH=" + filepath.Join(be, "vendor", "win-llama-cuda12-vendor-v2") + ";${env.PATH}"
	if len(b.Env) != 1 || b.Env[0] != want {
		t.Errorf("env = %q, want %q", b.Env, want)
	}
}

func TestPlainBackend(t *testing.T) {
	b := plainBackend(`C:\llama\llama-b11393-bin-win-vulkan-x64\llama-server.exe`, "settings")
	if b.Framework != "Vulkan" || b.Version != "b11393" {
		t.Errorf("%+v", b)
	}
}

func TestManagedBackend(t *testing.T) {
	root := t.TempDir()
	exe := filepath.Join(root, "b12627-cuda-12.4", "llama-server.exe")
	write(t, exe, 1)
	got := FindBackends([]string{exe}, nil, nil, false)
	if len(got) == 0 || got[0].Label != "llama.cpp b12627 CUDA 12.4" || got[0].Framework != "CUDA" || got[0].Source != "Packstring" {
		t.Errorf("%+v", got)
	}
}

func TestManagedSYCLBackendNeedsNoPath(t *testing.T) {
	root := t.TempDir()
	t.Setenv("ONEAPI_ROOT", filepath.Join(root, "missing-oneapi"))
	t.Setenv("ProgramFiles(x86)", filepath.Join(root, "missing-program-files"))
	t.Setenv("ProgramFiles", filepath.Join(root, "missing-program-files"))
	exe := filepath.Join(root, "b12627-sycl", "llama-server.exe")
	write(t, exe, 1)
	got := FindBackends([]string{exe}, nil, nil, false)
	if len(got) != 1 || got[0].Framework != "SYCL" || got[0].Label != "llama.cpp b12627 SYCL (oneAPI)" {
		t.Fatalf("backend = %+v", got)
	}
	// No runtime was found, so don't add a misleading PATH entry.
	if len(got[0].Env) != 0 {
		t.Errorf("env = %q, want none", got[0].Env)
	}
}

func TestManagedSYCLBackendAddsOneAPIPath(t *testing.T) {
	root := t.TempDir()
	t.Setenv("ONEAPI_ROOT", filepath.Join(root, "oneAPI"))
	t.Setenv("ProgramFiles(x86)", filepath.Join(root, "unused"))
	t.Setenv("ProgramFiles", filepath.Join(root, "unused"))
	compiler := filepath.Join(root, "oneAPI", "compiler", "2025.0", "bin")
	mkl := filepath.Join(root, "oneAPI", "mkl", "2025.0", "bin")
	write(t, filepath.Join(compiler, "sycl7.dll"), 1)
	write(t, filepath.Join(mkl, "mkl_core.dll"), 1)
	exe := filepath.Join(root, "b12627-sycl", "llama-server.exe")
	write(t, exe, 1)

	got := FindBackends([]string{exe}, nil, nil, false)
	if len(got) != 1 {
		t.Fatalf("backends = %+v", got)
	}
	want := "PATH=" + compiler + ";" + mkl + ";${env.PATH}"
	if len(got[0].Env) != 1 || got[0].Env[0] != want {
		t.Fatalf("env = %q, want %q", got[0].Env, want)
	}
}

func TestOneAPIBinsUsesDefaultProgramFilesX86Root(t *testing.T) {
	root := t.TempDir()
	t.Setenv("ONEAPI_ROOT", "")
	t.Setenv("ProgramFiles(x86)", root)
	t.Setenv("ProgramFiles", filepath.Join(root, "other"))
	dir := filepath.Join(root, "Intel", "oneAPI", "tbb", "2022.0", "bin")
	write(t, filepath.Join(dir, "tbb12.dll"), 1)
	got := OneAPIBins()
	if len(got) != 1 || got[0] != dir {
		t.Fatalf("OneAPIBins = %q, want %q", got, dir)
	}
}

func TestExpandEnv(t *testing.T) {
	t.Setenv("PACKSTRING_TEST", "x;y")
	if got := ExpandEnv([]string{"PATH=a;${env.PACKSTRING_TEST}"}); got[0] != "PATH=a;x;y" {
		t.Errorf("got %q", got)
	}
}

func TestVersionLess(t *testing.T) {
	if !versionLess("2.9.0", "2.10.0") || versionLess("2.79.0", "2.66.0") {
		t.Error("versionLess")
	}
}

// prism-ml/Ternary-Bonsai-2.5-27B-GGUF names its projectors with "mmproj" in
// the middle; the model must still get one and the projector mustn't be
// listed as a model.
func TestScanMMProjInsideName(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "prism-ml", "Ternary-Bonsai-2.5-27B-GGUF")
	write(t, filepath.Join(dir, "Ternary-Bonsai-2.5-27B-Q2_0.gguf"), 3<<20)
	write(t, filepath.Join(dir, "Ternary-Bonsai-2.5-27B-mmproj-BF16.gguf"), 1<<20)
	got := Scan([]string{root})
	if len(got) != 1 || got[0].Name != "Ternary-Bonsai-2.5-27B-Q2_0" || !strings.HasSuffix(got[0].MMProj, "Ternary-Bonsai-2.5-27B-mmproj-BF16.gguf") {
		t.Fatalf("got %+v", got)
	}
}

func TestIsMMProj(t *testing.T) {
	for name, want := range map[string]bool{
		"mmproj-F16.gguf":                         true,
		"mmproj-Qwen-BF16.gguf":                   true,
		"Ternary-Bonsai-2.5-27B-mmproj-BF16.gguf": true,
		"Ternary-Bonsai-2.5-27B-mmproj-Q8_0.gguf": true,
		"model_mmproj_f16.gguf":                   true,
		"Ternary-Bonsai-2.5-27B-Q2_0.gguf":        false,
		"supermmproject-Q4_K_M.gguf":              false,
	} {
		if got := IsMMProj(filepath.Join("x", name)); got != want {
			t.Errorf("IsMMProj(%s) = %v, want %v", name, got, want)
		}
	}
}
