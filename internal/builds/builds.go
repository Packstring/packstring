// Package builds downloads official llama.cpp releases (llama-server and
// friends) from github.com/ggml-org/llama.cpp, verifies them against the
// SHA-256 digests GitHub publishes, and unpacks them under a folder
// Packstring owns.
//
// llama.cpp publishes a numbered build (b12627...) for most commits, marked
// as a pre-release; tagged versions (v1.0.0) carry no binaries. So "latest"
// here means the newest release that has Windows x64 zips.
package builds

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// DefaultAPI is GitHub's API for the official repository.
const DefaultAPI = "https://api.github.com/repos/ggml-org/llama.cpp"

const (
	// A verified release should be well below this. The cap prevents a small
	// compressed archive from expanding into an unbounded disk fill.
	maxArchiveBytes      uint64 = 8 << 30
	maxArchiveEntryBytes uint64 = 4 << 30
)

// Asset is one downloadable file.
type Asset struct {
	Name   string `json:"name"`
	URL    string `json:"url"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"` // hex; "" if GitHub gave none (then we refuse)
}

// Flavor is one installable build type of a release, e.g. Vulkan, or CUDA
// 12.4 (its zip plus the matching CUDA runtime zip).
type Flavor struct {
	ID        string  `json:"id"`        // e.g. "vulkan", "cuda-12.4", "rocm-10.0"
	Label     string  `json:"label"`     // e.g. "CUDA 12.4"
	Framework string  `json:"framework"` // Vulkan | CUDA | ROCm | SYCL | CPU
	For       string  `json:"for"`       // who it's for, shown in the UI
	Assets    []Asset `json:"assets"`
	TotalMiB  int     `json:"totalMiB"`
}

// Release is a llama.cpp build with its Windows x64 flavors.
type Release struct {
	Tag       string   `json:"tag"` // e.g. "b12627"
	Published string   `json:"published"`
	URL       string   `json:"url"` // release page
	Flavors   []Flavor `json:"flavors"`
}

var (
	mainRE   = regexp.MustCompile(`^llama-(b\d+)-bin-win-([a-z0-9.\-]+)-x64\.zip$`)
	cudartRE = regexp.MustCompile(`^cudart-llama-bin-win-cuda-([0-9.]+)-x64\.zip$`)
	tagRE    = regexp.MustCompile(`^b\d+$`)
)

type ghRelease struct {
	Tag       string `json:"tag_name"`
	Published string `json:"published_at"`
	HTMLURL   string `json:"html_url"`
	Assets    []struct {
		Name   string `json:"name"`
		URL    string `json:"browser_download_url"`
		Size   int64  `json:"size"`
		Digest string `json:"digest"` // "sha256:<hex>"
	} `json:"assets"`
}

// Latest returns the newest release with Windows x64 builds.
func Latest(ctx context.Context, client *http.Client, api string) (Release, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, api+"/releases?per_page=10", nil)
	if err != nil {
		return Release{}, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "Packstring")
	resp, err := client.Do(req)
	if err != nil {
		return Release{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Release{}, fmt.Errorf("GitHub: %s", resp.Status)
	}
	var rels []ghRelease
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&rels); err != nil {
		return Release{}, err
	}
	for _, r := range rels {
		if !tagRE.MatchString(r.Tag) {
			continue
		}
		if rel := parse(r); len(rel.Flavors) > 0 {
			return rel, nil
		}
	}
	return Release{}, errors.New("no recent llama.cpp release has Windows x64 builds")
}

func parse(r ghRelease) Release {
	rel := Release{Tag: r.Tag, Published: r.Published, URL: r.HTMLURL}
	byID := map[string]*Flavor{}
	cudart := map[string]Asset{}
	for _, a := range r.Assets {
		as := Asset{Name: a.Name, URL: a.URL, Size: a.Size, SHA256: strings.TrimPrefix(a.Digest, "sha256:")}
		if m := cudartRE.FindStringSubmatch(a.Name); m != nil {
			cudart[m[1]] = as
			continue
		}
		m := mainRE.FindStringSubmatch(a.Name)
		if m == nil || m[1] != r.Tag {
			continue
		}
		f := describe(m[2])
		if f == nil {
			continue
		}
		f.Assets = []Asset{as}
		byID[f.ID] = f
	}
	for id, f := range byID {
		if ver, ok := strings.CutPrefix(id, "cuda-"); ok {
			rt, ok := cudart[ver]
			if !ok {
				continue // a CUDA build without its runtime won't start
			}
			f.Assets = append(f.Assets, rt)
		}
		for _, a := range f.Assets {
			f.TotalMiB += int(a.Size >> 20)
		}
		rel.Flavors = append(rel.Flavors, *f)
	}
	order := map[string]int{"Vulkan": 0, "CUDA": 1, "ROCm": 2, "SYCL": 3, "CPU": 4}
	sort.Slice(rel.Flavors, func(i, j int) bool {
		a, b := rel.Flavors[i], rel.Flavors[j]
		if order[a.Framework] != order[b.Framework] {
			return order[a.Framework] < order[b.Framework]
		}
		return a.ID < b.ID
	})
	return rel
}

// describe maps the zip's build type to a flavor. Types Packstring doesn't
// offer (OpenVINO, ...) return nil.
func describe(kind string) *Flavor {
	switch {
	case kind == "vulkan":
		return &Flavor{ID: kind, Label: "Vulkan", Framework: "Vulkan", For: "any GPU: NVIDIA, AMD and Intel, and splitting one model across mixed cards"}
	case strings.HasPrefix(kind, "cuda-"):
		v := strings.TrimPrefix(kind, "cuda-")
		note := "NVIDIA"
		if strings.HasPrefix(v, "12.") {
			note += "; works with older drivers"
		} else {
			note += "; needs a recent driver"
		}
		return &Flavor{ID: kind, Label: "CUDA " + v, Framework: "CUDA", For: note}
	case strings.HasPrefix(kind, "rocm-") || strings.HasPrefix(kind, "hip"):
		v := strings.TrimPrefix(strings.TrimPrefix(kind, "rocm-"), "hip-")
		return &Flavor{ID: kind, Label: "ROCm (HIP) " + v, Framework: "ROCm",
			For: "AMD Radeon; an alternative to Vulkan. Needs AMD's HIP SDK installed (for hipBLAS/rocBLAS)"}
	case kind == "sycl":
		return &Flavor{ID: kind, Label: "SYCL (oneAPI)", Framework: "SYCL",
			For: "Intel Arc and integrated graphics; an alternative to Vulkan. Comes with Intel's oneAPI runtime; needs a recent Intel graphics driver"}
	case kind == "cpu":
		return &Flavor{ID: kind, Label: "CPU only", Framework: "CPU", For: "no GPU"}
	}
	return nil
}

// Dir is where a flavor of a release is installed under root.
func Dir(root, tag, flavorID string) string {
	return filepath.Join(root, tag+"-"+flavorID)
}

// Progress reports bytes downloaded so far out of total (all assets).
type Progress func(done, total int64, stage string)

// allowedHost reports whether a download URL points at GitHub, so a
// tampered API response can't send us elsewhere.
func allowedHost(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" {
		return false
	}
	h := strings.ToLower(u.Hostname())
	return h == "github.com" || strings.HasSuffix(h, ".githubusercontent.com")
}

// Install downloads, verifies and unpacks a flavor into Dir(root, tag, f.ID)
// and returns the llama-server.exe path. Nothing is left behind on failure.
func Install(ctx context.Context, client *http.Client, root, tag string, f Flavor, progress Progress, checkHost bool) (string, error) {
	final := Dir(root, tag, f.ID)
	if exe := filepath.Join(final, "llama-server.exe"); fileExists(exe) {
		return exe, nil
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return "", err
	}
	work, err := os.MkdirTemp(root, ".download-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(work)
	unpacked := filepath.Join(work, "out")

	var total, done int64
	for _, a := range f.Assets {
		total += a.Size
	}
	for _, a := range f.Assets {
		if a.SHA256 == "" {
			return "", fmt.Errorf("%s has no published checksum; not installing it", a.Name)
		}
		if checkHost && !allowedHost(a.URL) {
			return "", fmt.Errorf("%s: unexpected download address %s", a.Name, a.URL)
		}
		zipPath := filepath.Join(work, filepath.Base(a.Name))
		n, err := download(ctx, client, a, zipPath, func(n int64) {
			if progress != nil {
				progress(done+n, total, "downloading "+a.Name)
			}
		})
		if err != nil {
			return "", err
		}
		if err := ctx.Err(); err != nil {
			return "", err
		}
		done += n
		if progress != nil {
			progress(done, total, "unpacking "+a.Name)
		}
		if err := unzip(zipPath, unpacked); err != nil {
			return "", fmt.Errorf("%s: %w", a.Name, err)
		}
		if err := ctx.Err(); err != nil {
			return "", err
		}
		os.Remove(zipPath)
	}
	exe := findExe(unpacked)
	if exe == "" {
		return "", errors.New("the download has no llama-server.exe")
	}
	// Merge every asset into the executable's folder. The release zips are flat
	// today, but if the main zip ever has a top folder, runtime DLLs from a
	// second zip would otherwise be left at the unpack root.
	src := filepath.Dir(exe)
	if err := mergeFiles(unpacked, src); err != nil {
		return "", err
	}
	if err := removeIncomplete(root, final); err != nil {
		return "", err
	}
	if err := os.Rename(src, final); err != nil {
		return "", err
	}
	return filepath.Join(final, "llama-server.exe"), nil
}

// mergeFiles moves what sits at the unpack root (from) beside the folder that
// holds llama-server.exe (to, somewhere below from): top-level files and
// folders move as they are, keeping any structure. The build's own files win
// a name clash: the clashing extra is left out rather than overwriting
// (os.Rename replaces silently on Windows).
func mergeFiles(from, to string) error {
	if from == to {
		return nil
	}
	rel, err := filepath.Rel(from, to)
	if err != nil || !inside(rel) {
		return fmt.Errorf("build folder %s is not inside %s", to, from)
	}
	// The top-level entry that leads to the build folder stays where it is.
	leading := strings.Split(rel, string(filepath.Separator))[0]
	entries, err := os.ReadDir(from)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.Name() == leading {
			continue
		}
		dst := filepath.Join(to, entry.Name())
		if _, err := os.Lstat(dst); err == nil {
			continue // the build already has this name: keep the build's
		}
		if err := os.Rename(filepath.Join(from, entry.Name()), dst); err != nil {
			return err
		}
	}
	return nil
}

// inside reports whether a filepath.Rel result points below its base: not the
// base itself and not out of it. A name that merely starts with ".." (a folder
// called "..build") is still inside.
func inside(rel string) bool {
	return rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// incompleteDir returns the absolute final folder if it lies strictly inside
// root, so removeIncomplete may consider deleting it. Kept apart from the
// deletion so the path checks can be tested without deleting anything.
func incompleteDir(root, final string) (string, bool) {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return "", false
	}
	absFinal, err := filepath.Abs(final)
	if err != nil {
		return "", false
	}
	rel, err := filepath.Rel(absRoot, absFinal)
	if err != nil || !inside(rel) {
		return "", false
	}
	return absFinal, true
}

// removeIncomplete deletes a final folder left by an earlier failed install
// (inside root, but with no llama-server.exe), so the new one can take its place.
func removeIncomplete(root, final string) error {
	final, ok := incompleteDir(root, final)
	if !ok {
		return nil
	}
	st, err := os.Stat(final)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if !st.IsDir() || fileExists(filepath.Join(final, "llama-server.exe")) {
		return nil
	}
	return os.RemoveAll(final)
}

func download(ctx context.Context, client *http.Client, a Asset, to string, onProgress func(int64)) (int64, error) {
	if a.Size < 0 || uint64(a.Size) > maxArchiveBytes {
		return 0, fmt.Errorf("%s has an invalid or excessive size", a.Name)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.URL, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("User-Agent", "Packstring")
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("%s: %s", a.Name, resp.Status)
	}
	f, err := os.Create(to)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	h := sha256.New()
	limit := a.Size + 1<<20 // never read much past the advertised size
	var n int64
	buf := make([]byte, 1<<20)
	for {
		k, rerr := resp.Body.Read(buf)
		if k > 0 {
			n += int64(k)
			if n > limit {
				return n, fmt.Errorf("%s is bigger than advertised", a.Name)
			}
			h.Write(buf[:k])
			if _, err := f.Write(buf[:k]); err != nil {
				return n, err
			}
			onProgress(n)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return n, rerr
		}
	}
	if got := hex.EncodeToString(h.Sum(nil)); !strings.EqualFold(got, a.SHA256) {
		return n, fmt.Errorf("%s failed its checksum (got %s, want %s)", a.Name, got, a.SHA256)
	}
	return n, f.Close()
}

// unzip extracts into dir, refusing paths that would escape it.
func unzip(zipPath, dir string) error {
	r, err := zip.OpenReader(zipPath)
	if err != nil {
		return err
	}
	defer r.Close()
	top, err := singleTopLevelFolder(r.File)
	if err != nil {
		return err
	}
	if err := validateZipEntries(r.File); err != nil {
		return err
	}
	base, _ := filepath.Abs(dir)
	var extracted uint64
	for _, f := range r.File {
		name, err := safeZipPath(f.Name)
		if err != nil {
			return err
		}
		if top != "" {
			if name == top {
				continue
			}
			name = strings.TrimPrefix(name, top+"/")
		}
		if name == "" || name == "." {
			continue
		}
		name = filepath.FromSlash(name)
		target := filepath.Join(base, name)
		if !strings.HasPrefix(target, base+string(filepath.Separator)) {
			return fmt.Errorf("unsafe path in zip: %s", f.Name)
		}
		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		n, err := extractFile(f, target, maxArchiveBytes-extracted)
		if err != nil {
			return err
		}
		extracted += n
	}
	return nil
}

func validateZipEntries(files []*zip.File) error {
	var total uint64
	for _, f := range files {
		info := f.FileInfo()
		mode := info.Mode()
		if mode&os.ModeSymlink != 0 || mode&os.ModeType != 0 && !info.IsDir() {
			return fmt.Errorf("unsupported special file in zip: %s", f.Name)
		}
		if info.IsDir() {
			continue
		}
		if f.UncompressedSize64 > maxArchiveEntryBytes {
			return fmt.Errorf("zip entry is too large: %s", f.Name)
		}
		if total > maxArchiveBytes-f.UncompressedSize64 {
			return errors.New("zip expands beyond the archive size limit")
		}
		total += f.UncompressedSize64
	}
	return nil
}

// singleTopLevelFolder returns a zip's only top-level folder, if it has one.
// Official builds sometimes wrap each archive in a different folder.
func singleTopLevelFolder(files []*zip.File) (string, error) {
	top := ""
	for _, f := range files {
		name, err := safeZipPath(f.Name)
		if err != nil {
			return "", err
		}
		if name == "" || name == "." {
			continue
		}
		parts := strings.Split(name, "/")
		if len(parts) == 1 && !f.FileInfo().IsDir() {
			return "", nil // a file at the top: nothing to strip
		}
		if top == "" {
			top = parts[0]
		} else if top != parts[0] {
			return "", nil
		}
	}
	return top, nil
}

func safeZipPath(name string) (string, error) {
	name = strings.ReplaceAll(name, `\`, "/")
	clean := path.Clean(name)
	if clean == "." {
		return "", nil // "./" entry: nothing to extract; callers skip ""
	}
	if strings.HasPrefix(clean, "/") || clean == ".." || strings.HasPrefix(clean, "../") || (len(clean) > 1 && clean[1] == ':') {
		return "", fmt.Errorf("unsafe path in zip: %s", name)
	}
	return clean, nil
}

func extractFile(f *zip.File, target string, remaining uint64) (uint64, error) {
	rc, err := f.Open()
	if err != nil {
		return 0, err
	}
	defer rc.Close()
	out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return 0, err
	}
	// Safety net for panics; the explicit Close calls below still report
	// write errors and release the file before os.Remove on Windows.
	defer out.Close()
	limit := maxArchiveEntryBytes
	if remaining < limit {
		limit = remaining
	}
	n, err := io.Copy(out, io.LimitReader(rc, int64(limit+1)))
	if err != nil {
		return 0, err
	}
	if uint64(n) > limit {
		_ = out.Close()
		_ = os.Remove(target)
		if limit < maxArchiveEntryBytes {
			return 0, errors.New("zip expands beyond the archive size limit")
		}
		return 0, errors.New("zip entry is too large")
	}
	if err := out.Close(); err != nil {
		return 0, err
	}
	return uint64(n), nil
}

func findExe(dir string) string {
	var found string
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.EqualFold(d.Name(), "llama-server.exe") {
			if found == "" || len(p) < len(found) {
				found = p
			}
		}
		return nil
	})
	return found
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

// Installed lists llama-server.exe in each installed build under root,
// newest build first.
func Installed(root string) []string {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			if exe := filepath.Join(root, e.Name(), "llama-server.exe"); fileExists(exe) {
				out = append(out, exe)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return buildNum(out[i]) > buildNum(out[j]) })
	return out
}

var dirBuildRE = regexp.MustCompile(`[\\/]b(\d+)-[^\\/]+[\\/]llama-server\.exe$`)

func buildNum(exe string) int {
	m := dirBuildRE.FindStringSubmatch(exe)
	if m == nil {
		return 0
	}
	n := 0
	fmt.Sscan(m[1], &n)
	return n
}

// Remove deletes an installed build. It only touches folders directly
// under root.
func Remove(root, exe string) error {
	dir, err := buildDir(root, exe)
	if err != nil {
		return err
	}
	return os.RemoveAll(dir)
}

// buildDir returns the folder Remove may delete for exe: an absolute path
// whose folder sits directly inside root, and is never root itself. Kept
// apart from the deletion so the checks can be tested without deleting.
func buildDir(root, exe string) (string, error) {
	notOurs := errors.New("not a build Packstring installed")
	if !filepath.IsAbs(exe) {
		return "", notOurs
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	absDir, err := filepath.Abs(filepath.Dir(exe))
	if err != nil {
		return "", err
	}
	// absDir == absRoot happens when root is a drive root (C:\llama-server.exe,
	// whose Dir is C:\ again). Abs already returns cleaned paths.
	if strings.EqualFold(absDir, absRoot) || !strings.EqualFold(filepath.Dir(absDir), absRoot) {
		return "", notOurs
	}
	return absDir, nil
}
