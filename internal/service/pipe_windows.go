//go:build windows

package service

import (
	"bufio"
	"context"
	"errors"
	"os"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// x/sys/windows has no WaitNamedPipe.
var procWaitNamedPipeW = windows.NewLazySystemDLL("kernel32.dll").NewProc("WaitNamedPipeW")

type pipeTransport struct{}

func (pipeTransport) Call(ctx context.Context, req Request) (Response, error) {
	if err := ctx.Err(); err != nil {
		return Response{}, err
	}
	name, err := windows.UTF16PtrFromString(pipeName)
	if err != nil {
		return Response{}, err
	}
	// The server has one listening instance at a time. Another GUI call
	// (status and logs poll together) can hold it (ERROR_PIPE_BUSY), and
	// between handing one instance to a client and creating the next there is
	// briefly no instance at all (ERROR_FILE_NOT_FOUND, measured: 1 of 8
	// parallel calls). Keep trying for up to 3 s while the pipe is busy; a
	// missing pipe gets only a short grace (the service may just be down).
	var h windows.Handle
	deadline := time.Now().Add(3 * time.Second)
	missing := 0
	for {
		h, err = windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, 0, 0)
		if err == nil || ctx.Err() != nil || time.Now().After(deadline) {
			break
		}
		if errors.Is(err, windows.ERROR_PIPE_BUSY) {
			procWaitNamedPipeW.Call(uintptr(unsafe.Pointer(name)), 500)
			continue
		}
		if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) && missing < 8 {
			missing++
			time.Sleep(25 * time.Millisecond)
			continue
		}
		break
	}
	if err != nil {
		if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PIPE_BUSY) {
			return Response{}, ErrUnavailable
		}
		return Response{}, err
	}
	f := os.NewFile(uintptr(h), pipeName)
	if f == nil {
		windows.CloseHandle(h)
		return Response{}, errors.New("open service pipe")
	}
	defer f.Close()
	// The handle is synchronous, so a hung service would block the read
	// forever; cancel the pending I/O when the caller gives up.
	stop := context.AfterFunc(ctx, func() { _ = windows.CancelIoEx(h, nil) })
	defer stop()
	if err := WriteMessage(f, req); err != nil {
		if ctx.Err() != nil {
			return Response{}, ctx.Err()
		}
		return Response{}, err
	}
	var resp Response
	if err := ReadMessage(bufio.NewReader(f), &resp); err != nil {
		if ctx.Err() != nil {
			return Response{}, ctx.Err()
		}
		return Response{}, err
	}
	return resp, nil
}

func NewWindowsClient() *Client { return NewClient(pipeTransport{}) }

type pipeHandler func(Request) Response

type pipeClient struct {
	h    windows.Handle
	file *os.File
	once sync.Once
}

func (c *pipeClient) close() { c.once.Do(func() { _ = c.file.Close() }) }

type pipeServer struct {
	handler pipeHandler
	userSID string
	mu      sync.Mutex
	current windows.Handle
	clients map[windows.Handle]*pipeClient
	closed  bool
	created bool // the first instance has been created (FILE_FLAG_FIRST_PIPE_INSTANCE)
}

func newPipeServer(userSID string, handler pipeHandler) *pipeServer {
	return &pipeServer{userSID: userSID, handler: handler, clients: map[windows.Handle]*pipeClient{}}
}

func (p *pipeServer) Serve() error {
	for {
		h, err := p.newPipe()
		if err != nil {
			if p.isClosed() {
				return nil
			}
			return err
		}
		p.mu.Lock()
		if p.closed {
			p.mu.Unlock()
			windows.CloseHandle(h)
			return nil
		}
		p.current = h
		p.mu.Unlock()
		err = windows.ConnectNamedPipe(h, nil)
		p.clearCurrent(h)
		// Serve alone owns the listening handle. Close can't close it while
		// ConnectNamedPipe waits (closing a handle blocked in a synchronous
		// call blocks too: that hung service stop), so Close connects to the
		// pipe to release this call, and the handle is closed here.
		if p.isClosed() {
			windows.CloseHandle(h)
			return nil
		}
		if err != nil && !errors.Is(err, windows.ERROR_PIPE_CONNECTED) {
			windows.CloseHandle(h)
			continue
		}
		f := os.NewFile(uintptr(h), pipeName)
		if f == nil {
			windows.CloseHandle(h)
			return nil
		}
		client := &pipeClient{h: h, file: f}
		p.mu.Lock()
		if p.closed {
			p.mu.Unlock()
			client.close()
			return nil
		}
		p.clients[h] = client
		p.mu.Unlock()
		go p.handle(client)
	}
}

func (p *pipeServer) Close() {
	p.mu.Lock()
	p.closed = true
	listening := p.current != 0
	clients := make([]*pipeClient, 0, len(p.clients))
	for _, client := range p.clients {
		clients = append(clients, client)
	}
	p.clients = map[windows.Handle]*pipeClient{}
	p.mu.Unlock()
	for _, client := range clients {
		client.close()
	}
	if listening {
		// Release Serve's blocked ConnectNamedPipe by connecting once.
		if name, err := windows.UTF16PtrFromString(pipeName); err == nil {
			if h, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, 0, 0); err == nil {
				windows.CloseHandle(h)
			}
		}
	}
}

func (p *pipeServer) isClosed() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.closed
}

func (p *pipeServer) clearCurrent(h windows.Handle) bool {
	p.mu.Lock()
	owned := false
	if p.current == h {
		p.current = 0
		owned = true
	}
	p.mu.Unlock()
	return owned
}

func (p *pipeServer) handle(client *pipeClient) {
	h := client.h
	defer func() {
		p.mu.Lock()
		delete(p.clients, h)
		p.mu.Unlock()
		client.close()
	}()
	var req Request
	resp := Response{Version: ProtocolVersion}
	if err := ReadMessage(bufio.NewReader(client.file), &req); err != nil {
		return
	}
	resp.ID = req.ID
	if req.Version != ProtocolVersion {
		resp.Error = "unsupported service protocol"
	} else {
		resp = p.handler(req)
		resp.Version = ProtocolVersion
		resp.ID = req.ID
	}
	_ = WriteMessage(client.file, resp)
}

func (p *pipeServer) newPipe() (windows.Handle, error) {
	if p.isClosed() {
		return 0, errors.New("pipe server closed")
	}
	// Protected DACL: the service's own account (Close connects to its own
	// pipe to stop listening), Administrators, and the installing user.
	self, err := processUserSID()
	if err != nil {
		return 0, err
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;GA;;;" + self + ")(A;;GA;;;BA)(A;;GA;;;" + p.userSID + ")")
	if err != nil {
		return 0, err
	}
	sa := &windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}
	name, err := windows.UTF16PtrFromString(pipeName)
	if err != nil {
		return 0, err
	}
	// The first instance is created with FILE_FLAG_FIRST_PIPE_INSTANCE: if
	// another process already owns this name (pipe squatting, to impersonate
	// the service to the GUI), creation fails instead of joining its pipe.
	p.mu.Lock()
	mode := uint32(windows.PIPE_ACCESS_DUPLEX)
	if !p.created {
		mode |= windows.FILE_FLAG_FIRST_PIPE_INSTANCE
	}
	p.mu.Unlock()
	h, err := windows.CreateNamedPipe(name, mode,
		windows.PIPE_TYPE_BYTE|windows.PIPE_READMODE_BYTE|windows.PIPE_WAIT|windows.PIPE_REJECT_REMOTE_CLIENTS,
		windows.PIPE_UNLIMITED_INSTANCES, maxMessageSize, maxMessageSize, 0, sa)
	if err == nil {
		p.mu.Lock()
		p.created = true
		p.mu.Unlock()
	}
	return h, err
}

func processUserSID() (string, error) {
	token, err := windows.OpenCurrentProcessToken()
	if err != nil {
		return "", err
	}
	defer token.Close()
	u, err := token.GetTokenUser()
	if err != nil {
		return "", err
	}
	return u.User.Sid.String(), nil
}
