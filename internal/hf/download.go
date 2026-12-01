package hf

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// ErrChecksum means a finished download didn't match Hugging Face's SHA-256.
var ErrChecksum = errors.New("checksum mismatch")

// MaxDownloadBytes bounds a single model file. The UI still requires an
// explicit download, but a hostile repository must not turn a bad size field
// into an accidental multi-terabyte write.
const MaxDownloadBytes int64 = 512 << 30

// Fetch downloads url to dest, resuming from dest+".part" if an earlier
// attempt was interrupted, and verifies size and SHA-256 before renaming the
// file into place. onProgress gets the bytes of this file present so far.
// auth, if set, is sent as the Authorization header on the first request
// only; use Client.AuthHeader so it goes nowhere but Hugging Face (Go drops
// it when a redirect leads to another domain, e.g. the CDN).
func Fetch(ctx context.Context, client *http.Client, rawURL, dest string, size int64, sha, auth string, onProgress func(int64)) error {
	if size < 0 || size > MaxDownloadBytes {
		return fmt.Errorf("%s has an invalid or excessive size", filepath.Base(dest))
	}
	if sha == "" {
		return errors.New(filepath.Base(dest) + " has no published checksum; not downloading it")
	}
	if st, err := os.Stat(dest); err == nil && st.Size() == size {
		if ok, _ := fileSHA(dest, sha); ok {
			onProgress(size)
			return nil // already here
		}
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	part := dest + ".part"

	// Hash what an earlier attempt left, then continue from there.
	h := sha256.New()
	var have int64
	if f, err := os.Open(part); err == nil {
		have, _ = io.Copy(h, f)
		f.Close()
		if have > size {
			os.Remove(part)
			h.Reset()
			have = 0
		}
	}
	onProgress(have)

	if have < size {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
		if err != nil {
			return err
		}
		req.Header.Set("User-Agent", "Packstring")
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		if have > 0 {
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-", have))
		}
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		switch {
		case resp.StatusCode == http.StatusPartialContent && have > 0:
		case resp.StatusCode == http.StatusOK:
			if have > 0 { // server ignored Range: start over
				h.Reset()
				have = 0
				os.Remove(part)
			}
		case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
			return fmt.Errorf("%s: %s (the model may be gated: accept its terms on huggingface.co)", filepath.Base(dest), resp.Status)
		default:
			return fmt.Errorf("%s: %s", filepath.Base(dest), resp.Status)
		}
		f, err := os.OpenFile(part, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			return err
		}
		buf := make([]byte, 1<<20)
		for {
			n, rerr := resp.Body.Read(buf)
			if n > 0 {
				if have+int64(n) > size {
					f.Close()
					os.Remove(part)
					return fmt.Errorf("%s is bigger than Hugging Face says", filepath.Base(dest))
				}
				if _, err := f.Write(buf[:n]); err != nil {
					f.Close()
					return err
				}
				h.Write(buf[:n])
				have += int64(n)
				onProgress(have)
			}
			if rerr == io.EOF {
				break
			}
			if rerr != nil {
				f.Close()
				return rerr // keep the .part: the next attempt resumes
			}
		}
		if err := f.Close(); err != nil {
			return err
		}
	}
	if have != size {
		return fmt.Errorf("%s: got %d of %d bytes", filepath.Base(dest), have, size)
	}
	if got := hex.EncodeToString(h.Sum(nil)); !strings.EqualFold(got, sha) {
		os.Remove(part)
		return fmt.Errorf("%s: %w", filepath.Base(dest), ErrChecksum)
	}
	return os.Rename(part, dest)
}

func fileSHA(p, want string) (bool, error) {
	f, err := os.Open(p)
	if err != nil {
		return false, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return false, err
	}
	return strings.EqualFold(hex.EncodeToString(h.Sum(nil)), want), nil
}

// LocalPath is where a repo file is saved under a model folder:
// <root>/<author>/<repo>/<file name>, the layout LM Studio uses.
func LocalPath(root, id string, f File) (string, error) {
	if !idRE.MatchString(id) {
		return "", fmt.Errorf("invalid Hugging Face model id: %q", id)
	}
	repoPath := strings.ReplaceAll(f.Path, `\`, "/")
	if repoPath == "" || strings.HasPrefix(repoPath, "/") || (len(repoPath) > 1 && repoPath[1] == ':') {
		return "", fmt.Errorf("invalid Hugging Face file path: %q", f.Path)
	}
	for _, part := range strings.Split(repoPath, "/") {
		if part == "" || part == "." || part == ".." {
			return "", fmt.Errorf("invalid Hugging Face file path: %q", f.Path)
		}
	}
	base := path.Base(repoPath)
	if base == "" || base == "." || base == ".." {
		return "", fmt.Errorf("invalid Hugging Face file path: %q", f.Path)
	}
	author, name, _ := strings.Cut(id, "/")
	return filepath.Join(root, author, name, base), nil
}
