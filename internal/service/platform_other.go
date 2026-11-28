//go:build !windows

package service

import "errors"

const ServiceName = "PackstringLlamaSwap"
const DefaultAdminListen = "127.0.0.1:8091"

var ErrUnsupported = errors.New("Windows service mode is only available on Windows")

func Installed() (bool, error)                { return false, nil }
func NewWindowsClient() *Client               { return nil }
func InstallElevated(Config) error            { return ErrUnsupported }
func UninstallElevated() error                { return ErrUnsupported }
func Run() error                              { return ErrUnsupported }
func InstallFromArgs([]string) error          { return ErrUnsupported }
func UninstallFromArgs([]string) error        { return ErrUnsupported }
func GrantServiceAccess(string, string) error { return ErrUnsupported }

func HasArg(args []string, want string) bool {
	for _, arg := range args {
		if arg == want {
			return true
		}
	}
	return false
}

func ExePath() (string, error) { return "", ErrUnsupported }
