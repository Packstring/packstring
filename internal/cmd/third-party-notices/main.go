// Command third-party-notices collects the licence texts that Packstring
// distributes with its Windows app and Linux agent.
package main

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

const (
	frontendLockfile = "frontend/package-lock.json"
	fontLicense      = "frontend/Inter Font License.txt"
)

var requiredArchiveFiles = []string{
	"LICENSE",
	"NOTICE",
	"THIRD_PARTY_NOTICES.md",
	"THIRD_PARTY_LICENSES.txt",
}

type licenseEntry struct {
	Name     string
	Version  string
	FileName string
	Text     string
}

type goTarget struct {
	Package string
	GOOS    string
	GOARCH  string
}

type module struct {
	Path    string
	Version string
	Dir     string
}

type lockfile struct {
	Packages map[string]lockPackage `json:"packages"`
}

type lockPackage struct {
	Version string `json:"version"`
	License string `json:"license"`
	Dev     bool   `json:"dev"`
}

type stringList []string

func (s *stringList) String() string { return strings.Join(*s, ", ") }

func (s *stringList) Set(value string) error {
	*s = append(*s, value)
	return nil
}

func main() {
	out := flag.String("out", "dist/THIRD_PARTY_LICENSES.txt", "output file")
	var archives stringList
	flag.Var(&archives, "check-archive", "list and verify an archive; may be repeated")
	flag.Parse()

	if len(archives) > 0 {
		for _, archive := range archives {
			if err := checkArchive(archive); err != nil {
				fatal(err)
			}
		}
		return
	}

	root, err := findRepoRoot()
	if err != nil {
		fatal(err)
	}
	entries, err := collectEntries(root)
	if err != nil {
		fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(*out), 0o755); err != nil {
		fatal(fmt.Errorf("create output directory: %w", err))
	}
	if err := os.WriteFile(*out, []byte(renderEntries(entries)), 0o644); err != nil {
		fatal(fmt.Errorf("write %s: %w", *out, err))
	}
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "third-party-notices:", err)
	os.Exit(1)
}

func findRepoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("could not find go.mod above the current directory")
		}
		dir = parent
	}
}

func collectEntries(root string) ([]licenseEntry, error) {
	mainModule, err := readMainModule(filepath.Join(root, "go.mod"))
	if err != nil {
		return nil, err
	}

	modules, err := linkedModules(root, mainModule, []goTarget{
		{Package: ".", GOOS: "windows", GOARCH: "amd64"},
		{Package: "./cmd/packstring-agent", GOOS: "linux", GOARCH: "amd64"},
	})
	if err != nil {
		return nil, err
	}
	entries := make([]licenseEntry, 0)
	for _, mod := range modules {
		files, err := matchingLicenseFiles(mod.Dir)
		if err != nil {
			return nil, fmt.Errorf("list licence files for Go module %s@%s: %w", mod.Path, mod.Version, err)
		}
		if len(files) == 0 {
			return nil, fmt.Errorf("Go module %s@%s has no licence or notice file at %s", mod.Path, mod.Version, mod.Dir)
		}
		for _, fileName := range files {
			text, err := readNormalized(filepath.Join(mod.Dir, fileName))
			if err != nil {
				return nil, fmt.Errorf("read %s for Go module %s@%s: %w", fileName, mod.Path, mod.Version, err)
			}
			entries = append(entries, licenseEntry{Name: mod.Path, Version: mod.Version, FileName: fileName, Text: text})
		}
	}

	npmEntries, err := frontendEntries(filepath.Join(root, frontendLockfile), filepath.Join(root, "frontend", "node_modules"))
	if err != nil {
		return nil, err
	}
	entries = append(entries, npmEntries...)
	if len(npmEntries) == 0 {
		entries = append(entries, licenseEntry{
			Name:     "Frontend runtime dependencies",
			Version:  "none",
			FileName: filepath.Base(frontendLockfile),
			Text:     "No non-dev frontend runtime packages were found.",
		})
	}

	text, err := readNormalized(filepath.Join(root, fontLicense))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", fontLicense, err)
	}
	entries = append(entries, licenseEntry{Name: "Inter font", Version: "1.1", FileName: filepath.Base(fontLicense), Text: text})

	sortEntries(entries)
	return entries, nil
}

func readMainModule(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("open go.mod: %w", err)
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) >= 2 && fields[0] == "module" {
			return fields[1], nil
		}
	}
	if err := scanner.Err(); err != nil {
		return "", fmt.Errorf("read go.mod: %w", err)
	}
	return "", errors.New("go.mod has no module directive")
}

func linkedModules(root, mainModule string, targets []goTarget) ([]module, error) {
	byKey := make(map[string]module)
	for _, target := range targets {
		args := []string{"list", "-e", "-mod=readonly", "-deps", "-f", "{{if .Module}}{{.Module.Path}}\t{{.Module.Version}}\t{{.Module.Dir}}{{end}}", target.Package}
		cmd := exec.Command("go", args...)
		cmd.Dir = root
		cmd.Env = setEnv(setEnv(os.Environ(), "GOOS", target.GOOS), "GOARCH", target.GOARCH)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		output, err := cmd.Output()
		if err != nil {
			detail := strings.TrimSpace(stderr.String())
			if detail != "" {
				return nil, fmt.Errorf("go list for %s (%s/%s): %w: %s", target.Package, target.GOOS, target.GOARCH, err, detail)
			}
			return nil, fmt.Errorf("go list for %s (%s/%s): %w", target.Package, target.GOOS, target.GOARCH, err)
		}
		for _, line := range strings.Split(strings.TrimSpace(string(output)), "\n") {
			if strings.TrimSpace(line) == "" {
				continue
			}
			fields := strings.Split(line, "\t")
			if len(fields) == 3 && fields[0] == mainModule {
				continue
			}
			if len(fields) != 3 || fields[0] == "" || fields[1] == "" || fields[2] == "" {
				return nil, fmt.Errorf("unexpected go list output for %s: %q", target.Package, line)
			}
			mod := module{Path: fields[0], Version: fields[1], Dir: filepath.Clean(fields[2])}
			byKey[mod.Path+"\x00"+mod.Version] = mod
		}
	}
	modules := make([]module, 0, len(byKey))
	for _, mod := range byKey {
		modules = append(modules, mod)
	}
	sort.Slice(modules, func(i, j int) bool {
		if modules[i].Path != modules[j].Path {
			return modules[i].Path < modules[j].Path
		}
		return modules[i].Version < modules[j].Version
	})
	return modules, nil
}

func setEnv(env []string, key, value string) []string {
	prefix := key + "="
	result := make([]string, 0, len(env)+1)
	for _, item := range env {
		if !strings.HasPrefix(item, prefix) {
			result = append(result, item)
		}
	}
	return append(result, prefix+value)
}

func frontendEntries(lockPath, modulesRoot string) ([]licenseEntry, error) {
	data, err := os.ReadFile(lockPath)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", lockPath, err)
	}
	var lock lockfile
	if err := json.Unmarshal(data, &lock); err != nil {
		return nil, fmt.Errorf("parse %s: %w", lockPath, err)
	}

	keys := make([]string, 0, len(lock.Packages))
	for key, pkg := range lock.Packages {
		if strings.HasPrefix(key, "node_modules/") && !pkg.Dev {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	entries := make([]licenseEntry, 0)
	for _, key := range keys {
		pkg := lock.Packages[key]
		name := packageName(key)
		if pkg.Version == "" {
			return nil, fmt.Errorf("runtime package %s has no version in %s", key, lockPath)
		}
		dir := filepath.Join(modulesRoot, filepath.FromSlash(strings.TrimPrefix(key, "node_modules/")))
		files, err := matchingLicenseFiles(dir)
		if err != nil {
			return nil, fmt.Errorf("list licence files for npm package %s@%s: %w", name, pkg.Version, err)
		}
		if len(files) == 0 {
			// Some npm packages omit their licence file from the published
			// archive but retain the SPDX declaration in package.json. Keep
			// that declaration in the generated audit trail instead of silently
			// dropping the package.
			metadata, readErr := readNormalized(filepath.Join(dir, "package.json"))
			if readErr != nil {
				return nil, fmt.Errorf("npm package %s@%s has no licence or notice file at %s and its package metadata could not be read: %w", name, pkg.Version, dir, readErr)
			}
			declared := pkg.License
			if declared == "" {
				var packageInfo struct {
					License string `json:"license"`
				}
				if err := json.Unmarshal([]byte(metadata), &packageInfo); err == nil {
					declared = packageInfo.License
				}
			}
			if declared == "" {
				return nil, fmt.Errorf("npm package %s@%s has no licence or notice file or declared licence", name, pkg.Version)
			}
			entries = append(entries, licenseEntry{
				Name: name, Version: pkg.Version, FileName: "package.json",
				Text: "This package declares the following licence in package.json: " + declared + "\n\n" + metadata,
			})
			continue
		}
		for _, fileName := range files {
			text, err := readNormalized(filepath.Join(dir, fileName))
			if err != nil {
				return nil, fmt.Errorf("read %s for npm package %s@%s: %w", fileName, name, pkg.Version, err)
			}
			entries = append(entries, licenseEntry{Name: name, Version: pkg.Version, FileName: fileName, Text: text})
		}
	}
	return entries, nil
}

func packageName(key string) string {
	name := strings.TrimPrefix(key, "node_modules/")
	if index := strings.LastIndex(name, "/node_modules/"); index >= 0 {
		name = name[index+len("/node_modules/"):]
	}
	return name
}

func matchingLicenseFiles(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	files := make([]string, 0)
	for _, entry := range entries {
		if !isLicenseFileName(entry.Name()) {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return nil, err
		}
		if info.Mode().IsRegular() {
			files = append(files, entry.Name())
		}
	}
	sort.Slice(files, func(i, j int) bool {
		left, right := strings.ToUpper(files[i]), strings.ToUpper(files[j])
		if left != right {
			return left < right
		}
		return files[i] < files[j]
	})
	return files, nil
}

func isLicenseFileName(name string) bool {
	name = strings.ToUpper(name)
	for _, prefix := range []string{"LICENSE", "LICENCE", "COPYING", "NOTICE", "COPYRIGHT"} {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

func readNormalized(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	data = bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n"))
	data = bytes.ReplaceAll(data, []byte("\r"), []byte("\n"))
	return string(data), nil
}

func sortEntries(entries []licenseEntry) {
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].Name != entries[j].Name {
			return entries[i].Name < entries[j].Name
		}
		if entries[i].Version != entries[j].Version {
			return entries[i].Version < entries[j].Version
		}
		return entries[i].FileName < entries[j].FileName
	})
}

func renderEntries(entries []licenseEntry) string {
	sortEntries(entries)
	var out strings.Builder
	out.WriteString("Packstring third-party licence texts\n")
	out.WriteString("Generated from the linked Go modules, production frontend lockfile packages, and Inter font.\n\n")
	for _, entry := range entries {
		out.WriteString("======================================================================\n")
		fmt.Fprintf(&out, "Name: %s\nVersion: %s\nLicence file: %s\n\n", entry.Name, entry.Version, entry.FileName)
		out.WriteString(strings.TrimRight(entry.Text, "\n"))
		out.WriteString("\n\n")
	}
	return out.String()
}

func checkArchive(path string) error {
	names, root, err := archiveEntries(path)
	if err != nil {
		return err
	}
	sort.Strings(names)
	fmt.Printf("%s:\n", path)
	for _, name := range names {
		fmt.Printf("%s\n", name)
	}
	requiredFiles := append([]string{}, requiredArchiveFiles...)
	if root == "" {
		requiredFiles = append(requiredFiles, "packstring.exe")
	} else {
		requiredFiles = append(requiredFiles, "packstring-agent")
	}
	for _, required := range requiredFiles {
		want := required
		if root != "" {
			want = root + required
		}
		found := false
		for _, name := range names {
			if name == want {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("%s is missing %s", path, want)
		}
	}
	return nil
}

func archiveEntries(path string) ([]string, string, error) {
	if strings.HasSuffix(strings.ToLower(path), ".zip") {
		return zipEntries(path)
	}
	if strings.HasSuffix(strings.ToLower(path), ".tar.gz") || strings.HasSuffix(strings.ToLower(path), ".tgz") {
		return tarEntries(path)
	}
	return nil, "", fmt.Errorf("unsupported archive format: %s", path)
}

func zipEntries(path string) ([]string, string, error) {
	archive, err := zip.OpenReader(path)
	if err != nil {
		return nil, "", fmt.Errorf("open zip %s: %w", path, err)
	}
	defer archive.Close()
	names := make([]string, 0, len(archive.File))
	for _, file := range archive.File {
		// Archivers may prefix entries with "./"; the checks compare bare names.
		if name := strings.TrimPrefix(file.Name, "./"); name != "" {
			names = append(names, name)
		}
	}
	return names, "", nil
}

func tarEntries(path string) ([]string, string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, "", fmt.Errorf("open tarball %s: %w", path, err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return nil, "", fmt.Errorf("read gzip %s: %w", path, err)
	}
	defer gz.Close()

	tr := tar.NewReader(gz)
	names := make([]string, 0)
	root := ""
	for {
		header, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, "", fmt.Errorf("read tarball %s: %w", path, err)
		}
		// tar run from inside a directory writes "./" prefixed names.
		name := strings.TrimPrefix(header.Name, "./")
		if name == "" {
			continue
		}
		names = append(names, name)
		trimmed := strings.TrimSuffix(name, "/")
		if header.Typeflag == tar.TypeDir && strings.Count(trimmed, "/") == 0 && root == "" {
			root = name
			if !strings.HasSuffix(root, "/") {
				root += "/"
			}
		}
	}
	if root == "" {
		return nil, "", fmt.Errorf("tarball %s has no package directory", path)
	}
	return names, root, nil
}
