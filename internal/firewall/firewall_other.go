//go:build !windows

package firewall

func RunElevated(string, []string) error { return ErrUnsupported }
func Add(int) error                      { return ErrUnsupported }
func Remove() error                      { return ErrUnsupported }
func SetPort(int) error                  { return ErrUnsupported }
func Exists() (bool, error)              { return false, ErrUnsupported }
func Products() ([]Product, error)       { return nil, nil }
