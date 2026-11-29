//go:build windows

package gpu

// Default returns the native provider for the current platform.
func Default() Provider { return Windows{} }
