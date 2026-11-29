//go:build linux

package gpu

// Default returns the sysfs provider used by the headless Linux agent.
func Default() Provider { return NewLinux(LinuxOptions{}) }
