// Command package-agent cross-compiles packstring-agent for Linux amd64 and
// packs it with the files in packaging/linux into a release tarball:
//
//	go run ./internal/cmd/package-agent -version 0.1.25 -licenses dist/THIRD_PARTY_LICENSES.txt
//
// writes dist/packstring-agent-0.1.25-linux-amd64.tar.gz and a sha256sum-style
// .sha256 file next to it. It runs on Windows (the release runner), where the
// filesystem has no executable bit and bsdtar would store 0644, so the tar
// entries get their Unix modes set here instead.
package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// file is one tarball entry: where it comes from on disk, its name inside the
// package directory, and its Unix mode.
type file struct {
	src  string
	name string
	mode int64
	// text files are written with LF line endings: bash and systemd read
	// them on Linux, and a Windows checkout may have converted them to CRLF.
	text bool
}

var versionPattern = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z.-]+)?(?:\+[0-9A-Za-z.-]+)?$`)

func main() {
	version := flag.String("version", "", "release version without the leading v (for example 0.1.25)")
	outDir := flag.String("out", "dist", "directory for the tarball and its .sha256")
	licenses := flag.String("licenses", "", "generated third-party licence text file")
	flag.Parse()
	if err := run(*version, *outDir, *licenses); err != nil {
		fmt.Fprintln(os.Stderr, "package-agent:", err)
		os.Exit(1)
	}
}

func run(version, outDir, licensesPath string) error {
	if !versionPattern.MatchString(version) {
		return fmt.Errorf("-version %q must look like X.Y.Z or a semver prerelease", version)
	}
	if strings.TrimSpace(licensesPath) == "" {
		return errors.New("-licenses is required")
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return err
	}
	base := fmt.Sprintf("packstring-agent-%s-linux-amd64", version)
	binary := filepath.Join(outDir, base+"-bin")
	defer os.Remove(binary)
	if err := buildAgent(version, binary); err != nil {
		return err
	}
	if err := checkELF(binary); err != nil {
		return err
	}

	files := []file{
		{src: binary, name: "packstring-agent", mode: 0o755},
		{src: filepath.Join("packaging", "linux", "install.sh"), name: "install.sh", mode: 0o755, text: true},
		{src: filepath.Join("packaging", "linux", "agent.yaml"), name: "agent.yaml", mode: 0o644, text: true},
		{src: filepath.Join("packaging", "linux", "packstring-agent.service"), name: "packstring-agent.service", mode: 0o644, text: true},
		{src: "LICENSE", name: "LICENSE", mode: 0o644, text: true},
		{src: "NOTICE", name: "NOTICE", mode: 0o644, text: true},
		{src: "THIRD_PARTY_NOTICES.md", name: "THIRD_PARTY_NOTICES.md", mode: 0o644, text: true},
		{src: licensesPath, name: "THIRD_PARTY_LICENSES.txt", mode: 0o644, text: true},
	}
	tarName := base + ".tar.gz"
	tarPath := filepath.Join(outDir, tarName)
	if err := writeTarball(tarPath, base, files, time.Now()); err != nil {
		return err
	}
	sum, err := sha256File(tarPath)
	if err != nil {
		return err
	}
	// sha256sum format with a plain LF, so `sha256sum -c` works on Linux.
	if err := os.WriteFile(tarPath+".sha256", []byte(sum+"  "+tarName+"\n"), 0o644); err != nil {
		return err
	}
	fmt.Println(tarPath)
	return nil
}

func buildAgent(version, out string) error {
	cmd := exec.Command("go", "build", "-trimpath",
		"-ldflags", "-s -w -X main.agentVersion="+version,
		"-o", out, "./cmd/packstring-agent")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH=amd64")
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("go build ./cmd/packstring-agent: %w", err)
	}
	return nil
}

// writeTarball packs files under dir/ in a gzipped tar at path.
func writeTarball(path, dir string, files []file, modTime time.Time) (err error) {
	var out *os.File
	out, err = os.Create(path)
	if err != nil {
		return err
	}
	// Close the file and drop it on any failure, so no partial tarball stays.
	defer func() {
		if cerr := out.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			os.Remove(path)
		}
	}()
	gz := gzip.NewWriter(out)
	tw := tar.NewWriter(gz)
	if err = tw.WriteHeader(&tar.Header{
		Typeflag: tar.TypeDir, Name: dir + "/", Mode: 0o755, ModTime: modTime,
		Uname: "root", Gname: "root", Format: tar.FormatPAX,
	}); err != nil {
		return err
	}
	for _, f := range files {
		var data []byte
		data, err = os.ReadFile(f.src)
		if err != nil {
			return err
		}
		if f.text {
			data = bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n"))
			if bytes.IndexByte(data, '\r') >= 0 {
				err = fmt.Errorf("%s has a stray CR character", f.src)
				return err
			}
		}
		if err = tw.WriteHeader(&tar.Header{
			Typeflag: tar.TypeReg, Name: dir + "/" + f.name, Mode: f.mode, Size: int64(len(data)),
			ModTime: modTime, Uname: "root", Gname: "root", Format: tar.FormatPAX,
		}); err != nil {
			return err
		}
		if _, err = tw.Write(data); err != nil {
			return err
		}
	}
	if err = tw.Close(); err != nil {
		return err
	}
	err = gz.Close()
	return err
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

var errNotELF = errors.New("go build did not produce a Linux ELF binary")

// checkELF guards against a stray GOOS override producing a Windows binary.
func checkELF(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	magic := make([]byte, 4)
	if _, err := io.ReadFull(f, magic); err != nil || !bytes.Equal(magic, []byte{0x7f, 'E', 'L', 'F'}) {
		return errNotELF
	}
	return nil
}
