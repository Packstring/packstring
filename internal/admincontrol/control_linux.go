//go:build linux

// Package admincontrol is the local Linux transport for admin enrollment.
// Its JSON fields intentionally mirror service.Request and service.Response.
package admincontrol

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"golang.org/x/sys/unix"

	"github.com/packstring/packstring/internal/adminapi"
)

type Server struct {
	socket    string
	authority *adminapi.Authority
	group     int
	check     func(*net.UnixConn) error
	listener  net.Listener
	closeOnce sync.Once
	closed    chan struct{}
	hostID    string
	contract  func() (json.RawMessage, error)
}

// SetHost gives the server the host ID returned with enrolments and the
// source of "host-contract" answers. Call it before Serve.
func (s *Server) SetHost(hostID string, contract func() (json.RawMessage, error)) {
	s.hostID, s.contract = hostID, contract
}

func NewServer(socket string, authority *adminapi.Authority, group int) (*Server, error) {
	if socket == "" || authority == nil {
		return nil, errors.New("control socket and authority are required")
	}
	return &Server{socket: socket, authority: authority, group: group, check: checkPeer, closed: make(chan struct{})}, nil
}

func (s *Server) Listen() error {
	if err := os.MkdirAll(filepath.Dir(s.socket), 0o750); err != nil {
		return err
	}
	if info, err := os.Lstat(s.socket); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return fmt.Errorf("control socket path is not a socket: %s", s.socket)
		}
		_ = os.Remove(s.socket)
	}
	listener, err := net.Listen("unix", s.socket)
	if err != nil {
		return err
	}
	s.listener = listener
	if err := os.Chmod(s.socket, 0o660); err != nil {
		listener.Close()
		return err
	}
	if err := os.Chown(s.socket, -1, s.group); err != nil {
		listener.Close()
		return err
	}
	return nil
}

func (s *Server) Serve(ctx context.Context) error {
	if s.listener == nil {
		return errors.New("control socket is not listening")
	}
	go func() {
		<-ctx.Done()
		s.Close()
	}()
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			select {
			case <-s.closed:
				return nil
			default:
			}
			return err
		}
		go s.handle(conn)
	}
}

func (s *Server) Close() error {
	var err error
	s.closeOnce.Do(func() {
		close(s.closed)
		if s.listener != nil {
			err = s.listener.Close()
		}
		_ = os.Remove(s.socket)
	})
	return err
}

func (s *Server) handle(conn net.Conn) {
	defer conn.Close()
	unixConn, ok := conn.(*net.UnixConn)
	if !ok || s.check(unixConn) != nil {
		return
	}
	decoder := json.NewDecoder(io.LimitReader(conn, 1<<20))
	var request Request
	if err := decoder.Decode(&request); err != nil {
		return
	}
	response := s.dispatch(request)
	_ = json.NewEncoder(conn).Encode(response)
}

func (s *Server) dispatch(request Request) Response {
	response := Response{Version: ProtocolVersion, ID: request.ID, OK: request.Version == ProtocolVersion}
	if request.Version != ProtocolVersion {
		response.Error = "unsupported control protocol version"
		return response
	}
	var err error
	switch request.Action {
	case "admin-enroll":
		var result adminapi.Enrollment
		result, err = s.authority.Enroll(request.AdminLabel, request.AdminCSR, request.AdminPublicKey)
		if err == nil {
			response.AdminCertificate, response.AdminCACertificate, response.AdminFingerprint = result.Certificate, result.CACertificate, result.Fingerprint
			response.AdminDevice = &result.Device
			response.AdminHostID = s.hostID
		}
	case "admin-devices":
		response.AdminDevices = s.authority.Devices()
	case "admin-revoke":
		err = s.authority.Revoke(request.AdminDeviceID)
	case "admin-scope":
		// Granting control is host-local on purpose: pairing only ever
		// issues view, and this socket admits only root, the agent's user
		// and its group.
		var device adminapi.Device
		device, err = s.authority.SetScope(request.AdminDeviceID, request.AdminScope)
		if err == nil {
			response.AdminDevice = &device
		}
	case "host-contract":
		// Served by the running agent so "status" never writes into the
		// agent's state directory as another user (e.g. root via sudo).
		if s.contract == nil {
			err = errors.New("host contract is unavailable")
		} else {
			response.HostContract, err = s.contract()
		}
	default:
		err = fmt.Errorf("unknown control action %q", request.Action)
	}
	if err != nil {
		response.OK = false
		response.Error = err.Error()
	}
	return response
}

// Client sends one request to the running agent. The CLI never opens the
// device store directly.
type Client struct{ Socket string }

func (c Client) Call(ctx context.Context, request Request) (Response, error) {
	if c.Socket == "" {
		return Response{}, errors.New("control socket is empty")
	}
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", c.Socket)
	if err != nil {
		return Response{}, err
	}
	defer conn.Close()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	if err := json.NewEncoder(conn).Encode(request); err != nil {
		return Response{}, err
	}
	var response Response
	if err := json.NewDecoder(io.LimitReader(conn, 1<<20)).Decode(&response); err != nil {
		return Response{}, err
	}
	if !response.OK {
		if response.Error == "" {
			response.Error = "control command failed"
		}
		return response, errors.New(response.Error)
	}
	return response, nil
}

func checkPeer(conn *net.UnixConn) error {
	cred, err := peerCredentials(conn)
	if err != nil {
		return err
	}
	if cred.Uid != uint32(os.Getuid()) && cred.Uid != 0 && cred.Gid != uint32(os.Getgid()) && !peerHasGroup(cred.Pid, os.Getgid()) {
		return errors.New("control socket peer is not authorized")
	}
	return nil
}

func peerHasGroup(pid int32, group int) bool {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(b), "\n") {
		if !strings.HasPrefix(line, "Groups:") {
			continue
		}
		for _, value := range strings.Fields(strings.TrimPrefix(line, "Groups:")) {
			if value == fmt.Sprint(group) {
				return true
			}
		}
	}
	return false
}

func peerCredentials(conn *net.UnixConn) (*unix.Ucred, error) {
	var cred *unix.Ucred
	raw, err := conn.SyscallConn()
	if err != nil {
		return nil, err
	}
	var controlErr error
	if err := raw.Control(func(fd uintptr) {
		cred, controlErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	}); err != nil {
		return nil, err
	}
	if controlErr != nil {
		return nil, controlErr
	}
	return cred, nil
}
