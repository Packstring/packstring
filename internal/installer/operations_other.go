//go:build !windows

package installer

import "errors"

var ErrUnsupported = errors.New("Packstring installation is only available on Windows")

func Supported() bool { return false }

func CopyExecutable(_, _ string) error     { return ErrUnsupported }
func WriteVersion(_, _ string) error       { return ErrUnsupported }
func ReadVersion(_ string) (string, error) { return "", ErrUnsupported }
func CreateShortcut(_, _ string) error     { return ErrUnsupported }
func RemoveShortcut(_ string) error        { return ErrUnsupported }
func LaunchAfter(_, _ string, _ int) error { return ErrUnsupported }
func WaitForParent(_ []string) error       { return nil }

func RemoveInstalled(_ Paths, _ string, _ int) (bool, error) { return false, ErrUnsupported }

func ShortcutDirs() (string, string, error) { return "", "", ErrUnsupported }
