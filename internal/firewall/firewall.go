// Package firewall builds the narrow Windows Firewall rule used by the LAN
// gateway. The command shape stays platform-independent for testing.
package firewall

import (
	"errors"
	"fmt"
	"strconv"
)

const RuleName = "Packstring LAN API"

var ErrUnsupported = errors.New("Windows Firewall is only available on Windows")

func validatePort(port int) error {
	if port < 1 || port > 65535 {
		return fmt.Errorf("invalid firewall port %d", port)
	}
	return nil
}

// AddArgs returns the netsh arguments for a private-network-only rule.
func AddArgs(port int) ([]string, error) {
	if err := validatePort(port); err != nil {
		return nil, err
	}
	return []string{"advfirewall", "firewall", "add", "rule", "name=" + RuleName, "dir=in", "action=allow", "protocol=TCP", "localport=" + strconv.Itoa(port), "profile=private", "remoteip=localsubnet"}, nil
}

// SetArgs moves the existing rule to a new port and re-applies the narrow
// scope. netsh allows several rules with one name, so changing the port must
// not add a second rule.
func SetArgs(port int) ([]string, error) {
	if err := validatePort(port); err != nil {
		return nil, err
	}
	return []string{"advfirewall", "firewall", "set", "rule", "name=" + RuleName, "new", "localport=" + strconv.Itoa(port), "profile=private", "remoteip=localsubnet"}, nil
}

func RemoveArgs() []string {
	return []string{"advfirewall", "firewall", "delete", "rule", "name=" + RuleName}
}

func ShowArgs() []string {
	return []string{"advfirewall", "firewall", "show", "rule", "name=" + RuleName}
}
