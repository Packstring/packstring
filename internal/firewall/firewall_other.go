//go:build !windows

package firewall

func Add(int) error         { return ErrUnsupported }
func Remove() error         { return ErrUnsupported }
func SetPort(int) error     { return ErrUnsupported }
func Exists() (bool, error) { return false, ErrUnsupported }
