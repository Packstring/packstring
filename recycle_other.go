//go:build !windows

package main

import "os"

// Non-Windows builds have no Explorer Recycle Bin; tests and other targets
// use the confirmed permanent-delete fallback.
func recycleBuild(path string) error { return os.RemoveAll(path) }
