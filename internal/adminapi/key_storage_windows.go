//go:build windows

package adminapi

import "github.com/packstring/packstring/internal/secret"

func savePrivateKey(path string, value []byte) error {
	return (secret.File{Path: path, Purpose: "Packstring admin host key v1"}).Save(string(value))
}

func loadPrivateKey(path string) ([]byte, error) {
	value, err := (secret.File{Path: path, Purpose: "Packstring admin host key v1"}).Load()
	return []byte(value), err
}
