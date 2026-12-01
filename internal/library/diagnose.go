package library

import (
	"debug/pe"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// MissingDLL is a DLL a llama.cpp backend needs that Windows can't find.
type MissingDLL struct {
	Backend string `json:"backend"` // e.g. "ggml-hip.dll"
	DLL     string `json:"dll"`     // e.g. "hipblas.dll"
	From    string `json:"from"`    // where it usually comes from, e.g. "AMD's HIP SDK"
}

// knownSources says which install provides a DLL, for the error message.
var knownSources = []struct {
	re   *regexp.Regexp
	from string
}{
	{regexp.MustCompile(`(?i)^(hipblas|rocblas|hipblaslt|rocsolver|hiprtc|amdhip64|amd_comgr)`), "AMD's HIP SDK"},
	{regexp.MustCompile(`(?i)^(cudart|cublas|cublaslt|nvrtc)64`), "the CUDA runtime"},
	{regexp.MustCompile(`(?i)^(vulkan-1)\.dll$`), "the GPU driver (Vulkan)"},
	{regexp.MustCompile(`(?i)^(svml|libmmd|sycl|mkl_|ur_|pi_|tbb|umf)`), "Intel's oneAPI runtime"},
	{regexp.MustCompile(`(?i)^(msvcp140|vcruntime140|vcomp140)`), "the Microsoft Visual C++ Redistributable"},
}

func sourceOf(dll string) string {
	for _, k := range knownSources {
		if k.re.MatchString(dll) {
			return k.from
		}
	}
	return ""
}

// MissingDLLs looks at the backend DLLs next to a llama-server.exe
// (ggml-*.dll) and reports imports that are in none of: the build folder,
// System32, extraDirs (e.g. a PATH a model's env adds) or this process's
// PATH. Windows reports such a backend as "no devices" without saying why.
func MissingDLLs(exe string, extraDirs []string) []MissingDLL {
	dir := filepath.Dir(exe)
	search := append([]string{dir, filepath.Join(os.Getenv("SystemRoot"), "System32")}, extraDirs...)
	search = append(search, filepath.SplitList(os.Getenv("PATH"))...)
	found := map[string]bool{}
	has := func(dll string) bool {
		k := strings.ToLower(dll)
		if v, ok := found[k]; ok {
			return v
		}
		for _, d := range search {
			if d == "" {
				continue
			}
			if _, err := os.Stat(filepath.Join(d, dll)); err == nil {
				found[k] = true
				return true
			}
		}
		found[k] = false
		return false
	}

	backends, _ := filepath.Glob(filepath.Join(dir, "ggml-*.dll"))
	sort.Strings(backends)
	var out []MissingDLL
	for _, b := range backends {
		name := filepath.Base(b)
		if strings.HasPrefix(strings.ToLower(name), "ggml-cpu") || strings.EqualFold(name, "ggml-base.dll") {
			continue
		}
		for _, dll := range imports(b) {
			low := strings.ToLower(dll)
			if strings.HasPrefix(low, "api-ms-") || strings.HasPrefix(low, "ext-ms-") || has(dll) {
				continue
			}
			out = append(out, MissingDLL{Backend: name, DLL: dll, From: sourceOf(dll)})
		}
	}
	return out
}

// imports lists the DLLs a PE file imports. (debug/pe's
// ImportedLibraries is unimplemented; symbols come as "name:dll".)
func imports(path string) []string {
	f, err := pe.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	syms, err := f.ImportedSymbols()
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, s := range syms {
		i := strings.LastIndex(s, ":")
		if i < 0 {
			continue
		}
		dll := s[i+1:]
		if !seen[strings.ToLower(dll)] {
			seen[strings.ToLower(dll)] = true
			out = append(out, dll)
		}
	}
	return out
}

// Explain turns missing DLLs into one sentence for the UI.
func Explain(ms []MissingDLL) string {
	if len(ms) == 0 {
		return ""
	}
	parts := make([]string, 0, len(ms))
	for _, m := range ms {
		p := m.Backend + " needs " + m.DLL
		if m.From != "" {
			p += " (from " + m.From + ")"
		}
		parts = append(parts, p)
	}
	return strings.Join(parts, "; ") + ", which isn't installed"
}

// HIPSDKBin finds an installed AMD HIP SDK's bin folder (the one with
// hipblas.dll): HIP_PATH first, else the newest C:\Program Files\AMD\ROCm\<v>.
// "" if there is none.
func HIPSDKBin() string {
	ok := func(bin string) bool {
		m, _ := filepath.Glob(filepath.Join(bin, "hipblas*.dll"))
		return len(m) > 0
	}
	if p := os.Getenv("HIP_PATH"); p != "" {
		if bin := filepath.Join(p, "bin"); ok(bin) {
			return bin
		}
	}
	pf := os.Getenv("ProgramFiles")
	if pf == "" {
		pf = `C:\Program Files`
	}
	dirs, _ := filepath.Glob(filepath.Join(pf, "AMD", "ROCm", "*", "bin"))
	sort.Slice(dirs, func(i, j int) bool {
		return versionLess(filepath.Base(filepath.Dir(dirs[j])), filepath.Base(filepath.Dir(dirs[i])))
	})
	for _, d := range dirs {
		if ok(d) {
			return d
		}
	}
	return ""
}
