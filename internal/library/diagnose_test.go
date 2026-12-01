package library

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSourceOf(t *testing.T) {
	for dll, want := range map[string]string{
		"hipblas.dll":      "AMD's HIP SDK",
		"rocblas.dll":      "AMD's HIP SDK",
		"cublas64_12.dll":  "the CUDA runtime",
		"sycl7.dll":        "Intel's oneAPI runtime",
		"tbb12.dll":        "Intel's oneAPI runtime",
		"cudart64_12.dll":  "the CUDA runtime",
		"VCRUNTIME140.dll": "the Microsoft Visual C++ Redistributable",
		"mystery.dll":      "",
	} {
		if got := sourceOf(dll); got != want {
			t.Errorf("sourceOf(%s) = %q, want %q", dll, got, want)
		}
	}
}

func TestExplain(t *testing.T) {
	got := Explain([]MissingDLL{{Backend: "ggml-hip.dll", DLL: "hipblas.dll", From: "AMD's HIP SDK"}})
	if got != "ggml-hip.dll needs hipblas.dll (from AMD's HIP SDK), which isn't installed" {
		t.Error(got)
	}
	if Explain(nil) != "" {
		t.Error("empty")
	}
}

func TestHIPSDKBin(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HIP_PATH", "")
	t.Setenv("ProgramFiles", root)
	if got := HIPSDKBin(); got != "" {
		t.Errorf("no SDK: got %q", got)
	}
	for _, v := range []string{"6.4", "10.0", "9.2"} {
		write(t, filepath.Join(root, "AMD", "ROCm", v, "bin", "hipblas.dll"), 1)
	}
	if got := HIPSDKBin(); !strings.HasSuffix(got, filepath.Join("ROCm", "10.0", "bin")) {
		t.Errorf("newest: got %q", got)
	}
	// HIP_PATH wins when it has hipblas.
	t.Setenv("HIP_PATH", filepath.Join(root, "AMD", "ROCm", "6.4")+string(os.PathSeparator))
	if got := HIPSDKBin(); !strings.Contains(got, filepath.Join("ROCm", "6.4")) {
		t.Errorf("HIP_PATH: got %q", got)
	}
}

// On the dev machine, the official b12631 ROCm build lacks hipblas.dll
// without the HIP SDK; this checks the diagnosis against the real files.
func TestMissingDLLsRealROCmBuild(t *testing.T) {
	exe := filepath.Join(os.Getenv("LOCALAPPDATA"), "Packstring", "builds", "b12631-rocm-10.0", "llama-server.exe")
	if _, err := os.Stat(exe); err != nil || HIPSDKBin() != "" {
		t.Skip("needs the ROCm build without a HIP SDK installed")
	}
	ms := MissingDLLs(exe, nil)
	if !strings.Contains(Explain(ms), "hipblas.dll (from AMD's HIP SDK)") {
		t.Errorf("got %+v", ms)
	}
}
