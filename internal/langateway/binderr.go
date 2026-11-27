package langateway

import (
	"errors"
	"fmt"
	"net"
	"syscall"
)

// BindError is a listen failure explained in plain words (#127). The raw
// error is kept for errors.Is/As but left out of the message, which the
// LAN sharing panel shows as is.
type BindError struct {
	Address string
	Port    string
	InUse   bool // another program holds the port
	Blocked bool // Windows reserves the port (an excluded port range)
	Err     error
}

func (e *BindError) Error() string {
	switch {
	case e.InUse:
		return fmt.Sprintf("port %s is already in use by another program on this PC. Docker and WSL can hold a port without it showing in netstat. Choose another port.", e.Port)
	case e.Blocked:
		return fmt.Sprintf("Windows has reserved port %s (an excluded port range, often set up by Hyper-V, WSL or Docker). Choose another port.", e.Port)
	}
	return fmt.Sprintf("can't listen on %s: %v", e.Address, e.Err)
}

func (e *BindError) Unwrap() error { return e.Err }

// explainBind wraps a net.Listen error. Errors other than "in use" and
// "reserved" are returned unchanged.
func explainBind(address string, err error) error {
	var errno syscall.Errno
	if !errors.As(err, &errno) {
		return err
	}
	_, port, splitErr := net.SplitHostPort(address)
	if splitErr != nil {
		port = address
	}
	switch {
	case isAddrInUse(errno):
		return &BindError{Address: address, Port: port, InUse: true, Err: err}
	case isAccessDenied(errno):
		return &BindError{Address: address, Port: port, Blocked: true, Err: err}
	}
	return err
}
