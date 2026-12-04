// Command package-manifests creates package-manager manifests for a Packstring
// Windows release. It does not publish or modify the release files.
//
//	go run ./internal/cmd/package-manifests -version 0.1.32 \
//		-zip packstring-0.1.32-windows-amd64.zip -out dist/manifests
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	repositoryURL = "https://github.com/Packstring/packstring"
	pitch         = "Run a different model on each GPU, including mixed NVIDIA and AMD cards, from one Windows app on top of llama-swap."
)

var versionPattern = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z.-]+)?(?:\+[0-9A-Za-z.-]+)?$`)

func main() {
	version := flag.String("version", "", "release version without the leading v (for example 0.1.32)")
	zipPath := flag.String("zip", "", "path to the Windows release zip")
	outDir := flag.String("out", "dist/manifests", "directory for the generated manifests")
	flag.Parse()
	if err := run(*version, *zipPath, *outDir); err != nil {
		fmt.Fprintln(os.Stderr, "package-manifests:", err)
		os.Exit(1)
	}
}

func run(version, zipPath, outDir string) error {
	if !versionPattern.MatchString(version) {
		return fmt.Errorf("-version %q must look like X.Y.Z or a semver prerelease", version)
	}
	if zipPath == "" {
		return errors.New("-zip is required")
	}

	sum, err := sha256File(zipPath)
	if err != nil {
		return fmt.Errorf("hash release zip: %w", err)
	}
	zipName := fmt.Sprintf("packstring-%s-windows-amd64.zip", version)
	url := fmt.Sprintf("%s/releases/download/v%s/%s", repositoryURL, version, zipName)

	wingetDir := filepath.Join(outDir, "manifests", "p", "Packstring", "Packstring", version)
	files := map[string][]byte{
		filepath.Join(wingetDir, "Packstring.Packstring.yaml"):              []byte(versionManifest(version)),
		filepath.Join(wingetDir, "Packstring.Packstring.installer.yaml"):    []byte(installerManifest(version, url, strings.ToUpper(sum))),
		filepath.Join(wingetDir, "Packstring.Packstring.locale.en-US.yaml"): []byte(localeManifest(version)),
		filepath.Join(outDir, "packstring.json"):                            scoopManifest(version, url, sum),
	}
	for path, data := range files {
		if err := writeFile(path, data); err != nil {
			return err
		}
	}
	fmt.Println(filepath.Join(outDir, "packstring.json"))
	return nil
}

func versionManifest(version string) string {
	return fmt.Sprintf(`# yaml-language-server: $schema=https://aka.ms/winget-manifest.version.1.28.0.schema.json
PackageIdentifier: Packstring.Packstring
PackageVersion: %s
DefaultLocale: en-US
ManifestType: version
ManifestVersion: 1.28.0
`, version)
}

func installerManifest(version, url, sum string) string {
	return fmt.Sprintf(`# yaml-language-server: $schema=https://aka.ms/winget-manifest.installer.1.28.0.schema.json
PackageIdentifier: Packstring.Packstring
PackageVersion: %s
Installers:
- Architecture: x64
  InstallerUrl: %s
  InstallerSha256: %s
  InstallerType: zip
  NestedInstallerType: portable
  NestedInstallerFiles:
  - RelativeFilePath: packstring.exe
    PortableCommandAlias: packstring
  Dependencies:
    PackageDependencies:
    - PackageIdentifier: Microsoft.EdgeWebView2Runtime
ManifestType: installer
ManifestVersion: 1.28.0
`, version, url, sum)
}

func localeManifest(version string) string {
	return fmt.Sprintf(`# yaml-language-server: $schema=https://aka.ms/winget-manifest.defaultLocale.1.28.0.schema.json
PackageIdentifier: Packstring.Packstring
PackageVersion: %s
PackageLocale: en-US
Publisher: Packstring
PackageName: Packstring
License: Apache-2.0
LicenseUrl: %s/blob/main/LICENSE
PackageUrl: %s
PublisherUrl: %s
PublisherSupportUrl: %s/issues
ReleaseNotesUrl: %s/releases/tag/v%s
ShortDescription: %s
Description: Packstring is a Windows app for people running llama-swap or llama.cpp on a PC with more than one GPU. It provides per-GPU lanes, official llama.cpp builds, optional Windows service mode, and a keyed LAN API.
Tags:
- llama-cpp
- llama-swap
- llm
- gpu
- local-ai
ManifestType: defaultLocale
ManifestVersion: 1.28.0
`, version, repositoryURL, repositoryURL, repositoryURL, repositoryURL, repositoryURL, version, pitch)
}

// The Scoop manifest matches bucket/packstring.json in Packstring/scoop-bucket:
// 64-bit only, and indented with four spaces as Scoop's tools write it.
type scoopPackage struct {
	Version      string            `json:"version"`
	Description  string            `json:"description"`
	Homepage     string            `json:"homepage"`
	License      string            `json:"license"`
	Architecture scoopArchitecture `json:"architecture"`
	Shortcuts    [][]string        `json:"shortcuts"`
	Checkver     scoopCheckver     `json:"checkver"`
	Autoupdate   scoopAutoupdate   `json:"autoupdate"`
}

type scoopArchitecture struct {
	X64 scoopDownload `json:"64bit"`
}

type scoopDownload struct {
	URL  string `json:"url"`
	Hash string `json:"hash,omitempty"`
}

type scoopCheckver struct {
	GitHub string `json:"github"`
}

type scoopAutoupdate struct {
	Architecture scoopArchitecture `json:"architecture"`
	Hash         scoopHashUpdate   `json:"hash"`
}

type scoopHashUpdate struct {
	URL string `json:"url"`
}

func scoopManifest(version, url, sum string) []byte {
	manifest := scoopPackage{
		Version:      version,
		Description:  pitch,
		Homepage:     repositoryURL,
		License:      "Apache-2.0",
		Architecture: scoopArchitecture{X64: scoopDownload{URL: url, Hash: sum}},
		Shortcuts:    [][]string{{"packstring.exe", "Packstring"}},
		Checkver:     scoopCheckver{GitHub: repositoryURL},
		Autoupdate: scoopAutoupdate{
			Architecture: scoopArchitecture{X64: scoopDownload{
				URL: fmt.Sprintf("%s/releases/download/v$version/packstring-$version-windows-amd64.zip", repositoryURL),
			}},
			Hash: scoopHashUpdate{URL: "$url.sha256"},
		},
	}
	b, err := json.MarshalIndent(manifest, "", "    ")
	if err != nil {
		panic(err)
	}
	return append(b, '\n')
}

func writeFile(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

func sha256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
