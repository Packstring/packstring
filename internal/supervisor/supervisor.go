package supervisor

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// State is the lifecycle state of the supervised llama-swap.
type State string

const (
	Stopped  State = "stopped"
	Starting State = "starting"
	Running  State = "running"
	Stopping State = "stopping"
	Crashed  State = "crashed"
)

// Options configures how llama-swap is launched.
type Options struct {
	Binary      string        // path to llama-swap.exe (see Discover)
	Config      string        // path to config.yaml
	Listen      string        // e.g. "127.0.0.1:8080"; default below
	WatchConfig bool          // pass -watch-config so saved edits hot-reload
	ExtraArgs   []string      // appended verbatim
	Env         []string      // extra KEY=VALUE pairs
	StartupWait time.Duration // how long to wait for /health; default 20s
	OnLine      func(string)  // called with each line of llama-swap output (e.g. to log it to disk)
}

// DefaultListen keeps llama-swap on loopback unless the user opts in to LAN access.
const DefaultListen = "127.0.0.1:8080"

// Status is a snapshot for the UI and tray.
type Status struct {
	State          State     `json:"state"`
	PID            int       `json:"pid"`
	URL            string    `json:"url"`
	Error          string    `json:"error"`
	ExitCode       int       `json:"exitCode"`
	StartedAt      time.Time `json:"startedAt"`
	RestoreState   string    `json:"restoreState,omitempty"`
	RestoreMessage string    `json:"restoreMessage,omitempty"`
	RestoreCount   int       `json:"restoreCount,omitempty"`
}

// Controller is what the app talks to; service mode will implement it too.
type Controller interface {
	Start(ctx context.Context) error
	Stop(ctx context.Context) error
	Restart(ctx context.Context) error
	Status() Status
	Logs(n int) []string
	OnChange(func(Status))
}

// Supervisor runs llama-swap as a child process.
type Supervisor struct {
	opts Options

	// launch serialises the quick part of Start (checks, starting the
	// process, recording it), so two Starts can't both launch llama-swap.
	// The slower wait for /health happens outside it, so Stop isn't blocked.
	launch sync.Mutex
	closed bool // set by Close (under launch): no more starts

	mu        sync.Mutex
	status    Status
	cmd       *exec.Cmd
	job       *job
	done      chan struct{} // closed when the current process exits
	stopping  bool
	listeners []func(Status)
	logs      *ring

	qmu         sync.Mutex
	queue       []func()
	dispatching bool
}

var _ Controller = (*Supervisor)(nil)

// New returns a stopped supervisor.
func New(opts Options) *Supervisor {
	if opts.Listen == "" {
		opts.Listen = DefaultListen
	}
	if opts.StartupWait == 0 {
		opts.StartupWait = 20 * time.Second
	}
	return &Supervisor{
		opts:   opts,
		status: Status{State: Stopped, URL: baseURL(opts.Listen)},
		logs:   newRing(2000),
	}
}

// ErrPortInUse is returned when something else already listens on the address.
var ErrPortInUse = errors.New("listen address is already in use")

// ErrClosed is returned by Start on a supervisor that Close has retired
// (e.g. replaced after a settings change).
var ErrClosed = errors.New("supervisor is closed")

// Close retires the supervisor: it stops llama-swap and refuses any later
// Start. Taking the launch lock means a Start already launching finishes
// first (and is then stopped), and any Start after it sees closed. Use it
// instead of Stop when the supervisor is being replaced.
func (s *Supervisor) Close(ctx context.Context) error {
	s.launch.Lock()
	s.closed = true
	s.launch.Unlock()
	return s.Stop(ctx)
}

// Start launches llama-swap and waits until /health answers. Calls while it
// is already starting or running return at once; a call while it is
// stopping waits for that to finish first.
func (s *Supervisor) Start(ctx context.Context) error {
	done, err := s.launchOnce(ctx)
	if err != nil || done == nil {
		return err
	}
	if err := s.waitHealthy(ctx, done); err != nil {
		s.mu.Lock()
		userStopped := s.stopping
		s.mu.Unlock()
		_ = s.Stop(context.Background())
		if userStopped {
			return nil // Stop was pressed while it was starting: not a crash
		}
		return s.fail(err)
	}
	s.mu.Lock()
	if s.stopping {
		// Stop may have won the race after /health answered but before Start
		// recorded Running. Wait for its process exit so the stop cannot be
		// overwritten by a stale Running status.
		stoppingDone := s.done
		s.mu.Unlock()
		if stoppingDone != nil {
			<-stoppingDone
		}
		return nil
	}
	st := s.status
	st.State = Running
	s.setLocked(st)
	s.mu.Unlock()
	return nil
}

// launchOnce starts the llama-swap process unless one is already starting or
// running. It returns the new process's done channel, or nil if there was
// nothing to do.
func (s *Supervisor) launchOnce(ctx context.Context) (chan struct{}, error) {
	s.launch.Lock()
	defer s.launch.Unlock()
	if s.closed {
		return nil, ErrClosed
	}
	for {
		s.mu.Lock()
		state, prev := s.status.State, s.done
		s.mu.Unlock()
		switch state {
		case Starting, Running:
			return nil, nil
		case Stopping:
			select { // let the old process go before starting a new one
			case <-prev:
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		break
	}

	if s.opts.Binary == "" {
		return nil, s.fail(errors.New("llama-swap binary not set"))
	}
	if _, err := os.Stat(s.opts.Binary); err != nil {
		return nil, s.fail(fmt.Errorf("llama-swap binary: %w", err))
	}
	if s.opts.Config != "" {
		if _, err := os.Stat(s.opts.Config); err != nil {
			return nil, s.fail(fmt.Errorf("config file: %w", err))
		}
	}
	if !PortFree(s.opts.Listen) {
		return nil, s.fail(fmt.Errorf("%w: %s", ErrPortInUse, s.opts.Listen))
	}

	args := []string{"-listen", s.opts.Listen}
	if s.opts.Config != "" {
		args = append(args, "-config", s.opts.Config)
	}
	if s.opts.WatchConfig {
		args = append(args, "-watch-config")
	}
	args = append(args, s.opts.ExtraArgs...)

	cmd := exec.Command(s.opts.Binary, args...)
	cmd.Env = append(os.Environ(), s.opts.Env...)
	hideWindow(cmd)
	pr, pw := io.Pipe()
	cmd.Stdout, cmd.Stderr = pw, pw

	j, err := newJob()
	if err != nil {
		return nil, s.fail(fmt.Errorf("job object: %w", err))
	}
	if err := cmd.Start(); err != nil {
		j.close()
		return nil, s.fail(fmt.Errorf("start llama-swap: %w", err))
	}
	// Small window between Start and assign: llama-swap starts models lazily,
	// so no children exist yet. (Startup hooks that preload models could race.)
	if err := j.assign(cmd.Process); err != nil {
		_ = cmd.Process.Kill()
		j.close()
		return nil, s.fail(fmt.Errorf("assign to job: %w", err))
	}

	done := make(chan struct{})
	s.mu.Lock()
	s.cmd, s.job, s.done, s.stopping = cmd, j, done, false
	s.logs.reset()
	s.setLocked(Status{State: Starting, PID: cmd.Process.Pid, URL: baseURL(s.opts.Listen), StartedAt: time.Now()})
	s.mu.Unlock()

	go s.pump(pr)
	go s.wait(cmd, pw, j, done)
	return done, nil
}

func (s *Supervisor) waitHealthy(ctx context.Context, done <-chan struct{}) error {
	ctx, cancel := context.WithTimeout(ctx, s.opts.StartupWait)
	defer cancel()
	url := baseURL(s.opts.Listen) + "/health"
	client := &http.Client{Timeout: time.Second}
	tick := time.NewTicker(150 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-done:
			return fmt.Errorf("llama-swap exited during startup: %s", s.lastLines(5))
		case <-ctx.Done():
			return fmt.Errorf("llama-swap did not become healthy within %s", s.opts.StartupWait)
		case <-tick.C:
			if resp, err := client.Get(url); err == nil {
				resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					return nil
				}
			}
		}
	}
}

// pump copies child output into the log ring, line by line.
func (s *Supervisor) pump(r io.Reader) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		s.logs.add(sc.Text())
		if s.opts.OnLine != nil {
			s.opts.OnLine(sc.Text())
		}
	}
}

// wait reaps the process and records crashes.
func (s *Supervisor) wait(cmd *exec.Cmd, pw *io.PipeWriter, j *job, done chan struct{}) {
	err := cmd.Wait()
	pw.Close()
	j.close() // kills any llama-server children still alive

	// done closes only after the new state is recorded (defers run last
	// first: unlock, then close), so anyone woken by done sees Stopped or
	// Crashed, never a stale Stopping that would make them spin.
	defer close(done)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cmd != cmd {
		return
	}
	s.cmd, s.job = nil, nil
	code := 0
	if cmd.ProcessState != nil {
		code = cmd.ProcessState.ExitCode()
	}
	if s.stopping {
		s.setLocked(Status{State: Stopped, URL: s.status.URL})
		return
	}
	msg := "llama-swap exited unexpectedly"
	if err != nil {
		msg += ": " + err.Error()
	}
	s.setLocked(Status{State: Crashed, URL: s.status.URL, ExitCode: code, Error: msg})
}

// Stop asks llama-swap to unload models, then terminates it and its children.
func (s *Supervisor) Stop(ctx context.Context) error {
	s.mu.Lock()
	cmd, j, done := s.cmd, s.job, s.done
	if cmd == nil {
		s.mu.Unlock()
		return nil
	}
	s.stopping = true
	st := s.status
	st.State = Stopping
	s.setLocked(st)
	s.mu.Unlock()

	// Best effort: let llama-swap stop its upstream servers cleanly.
	uctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	if req, err := http.NewRequestWithContext(uctx, http.MethodPost, baseURL(s.opts.Listen)+"/api/models/unload", nil); err == nil {
		if resp, err := http.DefaultClient.Do(req); err == nil {
			resp.Body.Close()
		}
	}
	cancel()

	// Windows has no SIGTERM for a console-less child; terminating the job
	// ends llama-swap and every llama-server it started.
	j.terminate()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		_ = cmd.Process.Kill()
		<-done
	}
	return nil
}

// Restart stops (if needed) and starts again.
func (s *Supervisor) Restart(ctx context.Context) error {
	if err := s.Stop(ctx); err != nil {
		return err
	}
	return s.Start(ctx)
}

// Status returns the current snapshot.
func (s *Supervisor) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.status
}

// Logs returns up to the last n lines of llama-swap output (n<=0: all kept).
func (s *Supervisor) Logs(n int) []string { return s.logs.last(n) }

// OnChange registers a callback for every status change.
func (s *Supervisor) OnChange(fn func(Status)) {
	s.mu.Lock()
	s.listeners = append(s.listeners, fn)
	s.mu.Unlock()
}

// setLocked records a status and queues it for listeners. Delivery happens on
// one goroutine, in order, outside s.mu, so listeners may call back into s.
func (s *Supervisor) setLocked(st Status) {
	s.status = st
	if len(s.listeners) == 0 {
		return
	}
	fns := append([]func(Status){}, s.listeners...)
	s.qmu.Lock()
	s.queue = append(s.queue, func() {
		for _, fn := range fns {
			fn(st)
		}
	})
	if !s.dispatching {
		s.dispatching = true
		go s.dispatch()
	}
	s.qmu.Unlock()
}

func (s *Supervisor) dispatch() {
	for {
		s.qmu.Lock()
		if len(s.queue) == 0 {
			s.dispatching = false
			s.qmu.Unlock()
			return
		}
		next := s.queue[0]
		s.queue = s.queue[1:]
		s.qmu.Unlock()
		next()
	}
}

func (s *Supervisor) fail(err error) error {
	s.mu.Lock()
	if s.cmd == nil {
		s.setLocked(Status{State: Crashed, URL: baseURL(s.opts.Listen), Error: err.Error()})
	}
	s.mu.Unlock()
	return err
}

func (s *Supervisor) lastLines(n int) string {
	l := s.logs.last(n)
	if len(l) == 0 {
		return "(no output)"
	}
	return strings.Join(l, " | ")
}

// PortFree reports whether addr can be listened on right now.
func PortFree(addr string) bool {
	l, err := net.Listen("tcp", addr)
	if err != nil {
		return false
	}
	l.Close()
	return true
}

func baseURL(listen string) string {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return "http://" + listen
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port)
}
