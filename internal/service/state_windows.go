//go:build windows

package service

import (
	"path/filepath"
)

func rememberedModelsPath() (string, error) {
	dir, err := dataDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "running.json"), nil
}
