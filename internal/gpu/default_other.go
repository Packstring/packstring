//go:build !windows && !linux

package gpu

// Default keeps non-Windows, non-Linux builds compiling without inventing a
// platform provider.
func Default() Provider { return Windows{} }
