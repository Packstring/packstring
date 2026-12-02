// Package library finds what can be placed on a GPU: llama-server builds
// ("backends") and .gguf models on disk.
package library

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// Backend is one llama-server build.
type Backend struct {
	Path      string `json:"path"`
	Label     string `json:"label"`     // e.g. "LM Studio CUDA 12 · 2.49.0"
	Framework string `json:"framework"` // CUDA | Vulkan | ROCm | CPU | "" (unknown until --list-devices)
	Version   string `json:"version"`
	Source    string `json:"source"` // "LM Studio", "settings", "config", "PATH"
	// Env is what the model's llama-swap env needs for this build to start,
	// e.g. LM Studio's CUDA builds keep cudart/cublas in a separate folder:
	// "PATH=<that folder>;${env.PATH}". ${env.X} is llama-swap macro syntax.
	Env []string `json:"env"`
}

// LMStudioDir is LM Studio's data folder (~/.lmstudio).
func LMStudioDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".lmstudio")
}

type lmManifest struct {
	Version string `json:"version"`
	Name    string `json:"name"`
	GPU     struct {
		Framework string `json:"framework"`
	} `json:"gpu"`
	Vendor []string `json:"vendor_lib_package_names"`
	Server struct {
		Exe string `json:"executable_relative_path"`
	} `json:"engine_protocol_server"`
}

// lmStudioBackends reads ~/.lmstudio/extensions/backends/*/backend-manifest.json.
func lmStudioBackends(root string) []Backend {
	dir := filepath.Join(root, "extensions", "backends")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []Backend
	for _, e := range entries {
		if !e.IsDir() || e.Name() == "vendor" {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name(), "backend-manifest.json"))
		if err != nil {
			continue
		}
		var m lmManifest
		if json.Unmarshal(b, &m) != nil || m.Server.Exe == "" {
			continue // not a llama-server engine (e.g. speech)
		}
		exe := filepath.Join(dir, e.Name(), m.Server.Exe)
		if _, err := os.Stat(exe); err != nil {
			continue // some LM Studio engine folders have no llama-server.exe
		}
		fw := m.GPU.Framework
		if fw == "" {
			fw = "CPU"
		}
		label := "LM Studio " + fw
		if strings.Contains(e.Name(), "cuda12") {
			label += " 12"
		} else if fw == "CUDA" {
			label += " 11"
		}
		bk := Backend{Path: exe, Label: label + " · " + m.Version, Framework: fw, Version: m.Version, Source: "LM Studio"}
		var dirs []string
		for _, v := range m.Vendor {
			if vd := filepath.Join(dir, "vendor", v); isDir(vd) {
				dirs = append(dirs, vd)
			}
		}
		if len(dirs) > 0 {
			bk.Env = []string{"PATH=" + strings.Join(dirs, ";") + ";${env.PATH}"}
		}
		out = append(out, bk)
	}
	return out
}

func isDir(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

var buildRE = regexp.MustCompile(`\bb(\d{4,6})\b`)

var oneAPIRuntimeDLL = regexp.MustCompile(`(?i)^(sycl|mkl_|libmmd|svml|ur_|pi_|tbb|umf).*\.dll$`)

// FrameworkOf names a llama-server build's GPU backend from the ggml backend
// DLL next to it (ggml-cuda.dll, ggml-hip.dll ...), falling back to the
// folder name. "" if neither says.
func FrameworkOf(exe string) string {
	dir := filepath.Dir(exe)
	for _, c := range []struct{ dll, fw string }{
		{"ggml-cuda.dll", "CUDA"}, {"ggml-hip.dll", "ROCm"}, {"ggml-sycl.dll", "SYCL"}, {"ggml-vulkan.dll", "Vulkan"},
	} {
		if _, err := os.Stat(filepath.Join(dir, c.dll)); err == nil {
			return c.fw
		}
	}
	return plainBackend(exe, "").Framework
}

// VersionOf returns the release-style version visible in a build folder, such
// as b12627. Builds with no recognizable folder version return an empty value.
func VersionOf(exe string) string { return plainBackend(exe, "").Version }

// Sibling returns a helper executable shipped beside a llama-server build.
// Windows releases include .exe while Linux development builds usually do not.
func Sibling(exe, name string) string {
	dir := filepath.Dir(exe)
	for _, candidate := range []string{name + ".exe", name} {
		path := filepath.Join(dir, candidate)
		if fileExists(path) {
			return path
		}
	}
	return ""
}

// plainBackend describes a llama-server that isn't from LM Studio, guessing
// the framework from its folder name (llama.cpp release zips are named like
// llama-b11393-bin-win-vulkan-x64). --list-devices settles it later.
func plainBackend(path, source string) Backend {
	// Build paths arrive from Windows config files even when this package is
	// exercised on another OS, so classify them with Windows separators too.
	dir := filepath.Dir(strings.ReplaceAll(path, `\`, "/"))
	parent := filepath.Base(dir)
	low := strings.ToLower(dir)
	fw := ""
	switch {
	case strings.Contains(low, "cuda"):
		fw = "CUDA"
	case strings.Contains(low, "vulkan"):
		fw = "Vulkan"
	case strings.Contains(low, "hip") || strings.Contains(low, "rocm"):
		fw = "ROCm"
	case strings.Contains(low, "sycl"):
		fw = "SYCL"
	}
	ver := ""
	if m := buildRE.FindStringSubmatch(parent); m != nil {
		ver = "b" + m[1]
	}
	label := parent
	if fw != "" && !strings.Contains(strings.ToLower(label), strings.ToLower(fw)) {
		label += " (" + fw + ")"
	}
	return Backend{Path: path, Label: label, Framework: fw, Version: ver, Source: source}
}

// FindBackends lists llama-server builds: LM Studio's, the ones already used
// in config.yaml (inConfig), the user's own (extra), and llama-server on PATH
// or from winget. Duplicates are dropped; newest-looking first per framework.
func FindBackends(managed, extra, inConfig []string, withLMStudio bool) []Backend {
	var out []Backend
	seen := map[string]bool{}
	add := func(b Backend) {
		k := strings.ToLower(filepath.Clean(b.Path))
		if seen[k] {
			return
		}
		seen[k] = true
		out = append(out, b)
	}
	// Official builds Packstring downloaded (folders named b12627-cuda-12.4).
	hipBin := HIPSDKBin()
	oneAPIBins := OneAPIBins()
	for _, p := range managed {
		b := plainBackend(p, "Packstring")
		kind := strings.TrimPrefix(filepath.Base(filepath.Dir(p)), b.Version+"-")
		b.Label = "llama.cpp " + b.Version + " " + managedLabel(kind)
		// The official ROCm zip needs hipBLAS/rocBLAS from AMD's HIP SDK,
		// whose installer doesn't put its bin folder on PATH.
		if b.Framework == "ROCm" && hipBin != "" {
			b.Env = []string{"PATH=" + hipBin + ";${env.PATH}"}
		}
		// The official SYCL zip does not include every oneAPI runtime DLL. Add
		// the installed runtime folders to the model's environment, just like
		// the HIP SDK for ROCm. The Level Zero loader still comes from the
		// Intel graphics driver.
		if b.Framework == "SYCL" && len(oneAPIBins) > 0 {
			b.Env = []string{"PATH=" + strings.Join(oneAPIBins, ";") + ";${env.PATH}"}
		}
		add(b)
	}
	for _, p := range extra {
		if fileExists(p) {
			add(plainBackend(p, "settings"))
		}
	}
	for _, p := range inConfig {
		if fileExists(p) && !strings.Contains(strings.ToLower(p), `\.lmstudio\`) {
			add(plainBackend(p, "config"))
		}
	}
	var lm []Backend
	if withLMStudio {
		lm = lmStudioBackends(LMStudioDir())
	}
	sort.SliceStable(lm, func(i, j int) bool { return versionLess(lm[j].Version, lm[i].Version) })
	for _, b := range lm {
		add(b)
	}
	if p, err := exec.LookPath("llama-server"); err == nil {
		add(plainBackend(p, "PATH"))
	}
	if la := os.Getenv("LOCALAPPDATA"); la != "" {
		if p := filepath.Join(la, "Microsoft", "WinGet", "Links", "llama-server.exe"); fileExists(p) {
			add(plainBackend(p, "winget"))
		}
	}
	return out
}

// OneAPIBins finds the oneAPI folders that contain runtime DLLs needed by the
// official Windows SYCL build. ONEAPI_ROOT is used first; the default install
// is under Program Files (x86)\Intel\oneAPI.
func OneAPIBins() []string {
	var roots []string
	seenRoots := map[string]bool{}
	addRoot := func(root string) {
		root = strings.Trim(strings.TrimSpace(root), `"`)
		if root == "" {
			return
		}
		key := strings.ToLower(filepath.Clean(root))
		if !seenRoots[key] {
			seenRoots[key] = true
			roots = append(roots, root)
		}
	}
	addRoot(os.Getenv("ONEAPI_ROOT"))
	for _, pf := range []string{os.Getenv("ProgramFiles(x86)"), os.Getenv("ProgramFiles")} {
		if pf != "" {
			addRoot(filepath.Join(pf, "Intel", "oneAPI"))
		}
	}

	var out []string
	seen := map[string]bool{}
	add := func(dir string) {
		if !hasOneAPIRuntimeDLL(dir) {
			return
		}
		key := strings.ToLower(filepath.Clean(dir))
		if !seen[key] {
			seen[key] = true
			out = append(out, filepath.Clean(dir))
		}
	}
	for _, root := range roots {
		// ONEAPI_ROOT may point at the complete toolkit, a component, or a
		// versioned component directory, so check the common shapes.
		for _, dir := range []string{root, filepath.Join(root, "bin"), filepath.Join(root, "bin", "intel64")} {
			add(dir)
		}
		// ReadDir, not Glob: a user-set ONEAPI_ROOT may contain [ or ], which
		// Glob would treat as a pattern.
		for _, component := range []string{"compiler", "mkl", "tbb", "umf"} {
			versions, err := os.ReadDir(filepath.Join(root, component))
			if err != nil {
				continue
			}
			for _, v := range versions {
				if !v.IsDir() {
					continue
				}
				dir := filepath.Join(root, component, v.Name())
				for _, sub := range []string{
					"bin",
					filepath.Join("bin", "intel64"),
					filepath.Join("redist", "intel64"),
					filepath.Join("redist", "intel64", "vc_mt"),
				} {
					add(filepath.Join(dir, sub))
				}
			}
		}
	}
	return out
}

func hasOneAPIRuntimeDLL(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		if !entry.IsDir() && oneAPIRuntimeDLL.MatchString(entry.Name()) {
			return true
		}
	}
	return false
}

func managedLabel(kind string) string {
	switch {
	case kind == "vulkan":
		return "Vulkan"
	case strings.HasPrefix(kind, "cuda-"):
		return "CUDA " + strings.TrimPrefix(kind, "cuda-")
	case strings.HasPrefix(kind, "rocm-"):
		return "ROCm " + strings.TrimPrefix(kind, "rocm-")
	case kind == "sycl":
		return "SYCL (oneAPI)"
	case kind == "cpu":
		return "CPU"
	}
	return kind
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

// versionLess compares dotted versions numerically ("2.9.0" < "2.10.0").
func versionLess(a, b string) bool {
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(pa) || i < len(pb); i++ {
		var x, y int
		if i < len(pa) {
			x = atoi(pa[i])
		}
		if i < len(pb) {
			y = atoi(pb[i])
		}
		if x != y {
			return x < y
		}
	}
	return false
}

func atoi(s string) int {
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			break
		}
		n = n*10 + int(c-'0')
	}
	return n
}

var envMacroRE = regexp.MustCompile(`\$\{env\.([A-Za-z0-9_]+)\}`)

// ExpandEnv resolves llama-swap's ${env.X} macros against this process's
// environment, for running a build ourselves (e.g. --list-devices).
func ExpandEnv(env []string) []string {
	out := make([]string, len(env))
	for i, e := range env {
		out[i] = envMacroRE.ReplaceAllStringFunc(e, func(m string) string {
			return os.Getenv(envMacroRE.FindStringSubmatch(m)[1])
		})
	}
	return out
}
