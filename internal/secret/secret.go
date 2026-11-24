// Package secret keeps small secrets (the Hugging Face token) on disk
// encrypted with Windows DPAPI for the current user, so the file is useless
// to other accounts and other machines.
package secret

import (
	"errors"
	"os"
	"path/filepath"
)

// ErrNotSet means no secret is stored.
var ErrNotSet = errors.New("not set")

// File is one secret stored at Path.
type File struct{ Path string }

// Save encrypts and writes the secret (atomically).
func (f File) Save(value string) error {
	enc, err := protect([]byte(value))
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(f.Path), 0o700); err != nil {
		return err
	}
	tmp := f.Path + ".tmp"
	if err := os.WriteFile(tmp, enc, 0o600); err != nil {
		return err
	}
	return renameTemp(tmp, f.Path)
}

func renameTemp(tmp, dest string) error {
	if err := os.Rename(tmp, dest); err != nil {
		// Do not leave an encrypted temporary secret behind after a failed rename.
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// Load reads and decrypts the secret.
func (f File) Load() (string, error) {
	enc, err := os.ReadFile(f.Path)
	if errors.Is(err, os.ErrNotExist) {
		return "", ErrNotSet
	}
	if err != nil {
		return "", err
	}
	b, err := unprotect(enc)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// Delete removes the secret.
func (f File) Delete() error {
	err := os.Remove(f.Path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
