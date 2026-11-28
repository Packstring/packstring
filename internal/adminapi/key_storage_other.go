//go:build !windows

package adminapi

import "os"

func savePrivateKey(path string, value []byte) error {
	return writePrivateFile(path, value)
}

func loadPrivateKey(path string) ([]byte, error) { return os.ReadFile(path) }
