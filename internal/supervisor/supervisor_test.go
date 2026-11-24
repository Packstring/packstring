package supervisor

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// The test binary doubles as a fake llama-swap (FAKE_LLAMA_SWAP=1) and a fake
// llama-server child (FAKE_CHILD=1), so tests need no real binaries.
func TestMain(m *testing.M) {
	switch {
	case os.Getenv("FAKE_CHILD") == "1":
		os.WriteFile(os.Getenv("FAKE_CHILD_PIDFILE"), []byte(strconv.Itoa(os.Getpid())), 0o644)
		time.Sleep(time.Hour)
		os.Exit(0)
	case os.Getenv("FAKE_LLAMA_SWAP") == "1":
		fakeLlamaSwap()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func fakeLlamaSwap() {
	fs := flag.NewFlagSet("llama-swap", flag.ExitOnError)
	listen := fs.String("listen", ":8080", "")
	fs.String("config", "", "")
	fs.Bool("watch-config", false, "")
	version := fs.Bool("version", false, "")
	fs.Parse(os.Args[1:])
	if *version {
		fmt.Println("version: 999 (test), built at now")
		return
	}
	fmt.Println("fake llama-swap starting on", *listen)
	if os.Getenv("FAKE_CRASH") == "1" {
		fmt.Fprintln(os.Stderr, "fatal: config is broken")
		os.Exit(3)
	}
	if pf := os.Getenv("FAKE_CHILD_PIDFILE"); pf != "" {
		child := exec.Command(os.Args[0])
		child.Env = append(os.Environ(), "FAKE_CHILD=1", "FAKE_LLAMA_SWAP=")
		child.Start()
	}
	if os.Getenv("FAKE_EXIT_AFTER") != "" {
		d, _ := time.ParseDuration(os.Getenv("FAKE_EXIT_AFTER"))
		go func() { time.Sleep(d); os.Exit(7) }()
	}
	if d, err := time.ParseDuration(os.Getenv("FAKE_HEALTHY_AFTER")); err == nil {
		time.Sleep(d) // a slow start: /health doesn't answer yet
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("OK")) })
	mux.HandleFunc("POST /api/models/unload", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Println("unload all requested")
	})
	http.ListenAndServe(*listen, mux)
}

func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

func newFake(t *testing.T, env ...string) *Supervisor {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return New(Options{
		Binary:      self,
		Listen:      freeAddr(t),
		Env:         append([]string{"FAKE_LLAMA_SWAP=1"}, env...),
		StartupWait: 10 * time.Second,
	})
}

func processAlive(pid int) bool {
	// tasklist exits 0 either way; check whether the PID appears.
	out, _ := exec.Command("tasklist", "/FI", "PID eq "+strconv.Itoa(pid), "/NH").Output()
	return strings.Contains(string(out), " "+strconv.Itoa(pid)+" ")
}

func TestStartStopKillsChildren(t *testing.T) {
	pidfile := filepath.Join(t.TempDir(), "child.pid")
	s := newFake(t, "FAKE_CHILD_PIDFILE="+pidfile)

	var states []State
	s.OnChange(func(st Status) { states = append(states, st.State) })

	if err := s.Start(context.Background()); err != nil {
		t.Fatalf("start: %v\nlogs: %v", err, s.Logs(0))
	}
	if st := s.Status(); st.State != Running || st.PID == 0 {
		t.Fatalf("status after start: %+v", st)
	}

	var childPID int
	for i := 0; i < 50 && childPID == 0; i++ {
		b, _ := os.ReadFile(pidfile)
		childPID, _ = strconv.Atoi(string(b))
		time.Sleep(100 * time.Millisecond)
	}
	if childPID == 0 || !processAlive(childPID) {
		t.Fatalf("fake llama-server child did not start (pid %d)", childPID)
	}

	if err := s.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st := s.Status(); st.State != Stopped {
		t.Fatalf("status after stop: %+v", st)
	}
	time.Sleep(300 * time.Millisecond)
	if processAlive(childPID) {
		t.Fatalf("child llama-server (pid %d) survived Stop", childPID)
	}
	if !strings.Contains(strings.Join(s.Logs(0), "\n"), "unload all requested") {
		t.Errorf("Stop did not call /api/models/unload; logs: %v", s.Logs(0))
	}

	time.Sleep(100 * time.Millisecond) // let ordered status delivery finish
	want := []State{Starting, Running, Stopping, Stopped}
	if fmt.Sprint(states) != fmt.Sprint(want) {
		t.Errorf("state sequence = %v, want %v", states, want)
	}
}

// Two Starts at once (autostart while the user clicks Start) used to launch
// two llama-swap processes and orphan the first.
func TestConcurrentStartsLaunchOnce(t *testing.T) {
	s := newFake(t)
	var mu sync.Mutex
	pids := map[int]bool{}
	s.OnChange(func(st Status) {
		if st.State == Starting {
			mu.Lock()
			pids[st.PID] = true
			mu.Unlock()
		}
	})
	var wg sync.WaitGroup
	errs := make(chan error, 5)
	for range 5 {
		wg.Add(1)
		go func() { defer wg.Done(); errs <- s.Start(context.Background()) }()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Errorf("Start: %v", err)
		}
	}
	time.Sleep(100 * time.Millisecond) // status delivery is asynchronous
	mu.Lock()
	n := len(pids)
	mu.Unlock()
	if n != 1 {
		t.Errorf("launched %d llama-swap processes, want 1", n)
	}
	if st := s.Status(); st.State != Running {
		t.Errorf("state %s, want running", st.State)
	}
	_ = s.Stop(context.Background())
}

// A closed supervisor (replaced after a settings change) stops llama-swap
// and refuses to start it again, so a late Start can't orphan a process.
func TestCloseStopsAndRefusesStart(t *testing.T) {
	s := newFake(t)
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	pid := s.Status().PID
	if err := s.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st := s.Status(); st.State != Stopped {
		t.Errorf("after Close: %s", st.State)
	}
	if err := s.Start(context.Background()); !errors.Is(err, ErrClosed) {
		t.Errorf("Start after Close = %v, want ErrClosed", err)
	}
	time.Sleep(300 * time.Millisecond)
	if processAlive(pid) {
		t.Errorf("llama-swap (pid %d) still running after Close", pid)
	}
}

// After a stop, done must close only once the state says so; otherwise a
// Start waiting on it sees Stopping again and spins.
func TestDoneClosesAfterStateIsFinal(t *testing.T) {
	s := newFake(t)
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	done := s.done
	s.mu.Unlock()
	go func() { _ = s.Stop(context.Background()) }()
	<-done
	if st := s.Status(); st.State == Stopping || st.State == Running {
		t.Errorf("state %s when done closed, want final", st.State)
	}
}

// Pressing Stop while llama-swap is still starting is a stop, not a crash.
func TestStopDuringStartIsNotACrash(t *testing.T) {
	s := newFake(t, "FAKE_HEALTHY_AFTER=5s")
	started := make(chan error, 1)
	go func() { started <- s.Start(context.Background()) }()
	time.Sleep(500 * time.Millisecond)
	if err := s.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := <-started; err != nil {
		t.Errorf("Start returned %v after a user Stop", err)
	}
	if st := s.Status(); st.State != Stopped {
		t.Errorf("state %s (%s), want stopped", st.State, st.Error)
	}
}

func TestStartupCrashReportsOutput(t *testing.T) {
	s := newFake(t, "FAKE_CRASH=1")
	err := s.Start(context.Background())
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "config is broken") {
		t.Errorf("error should include llama-swap output, got: %v", err)
	}
	if st := s.Status(); st.State != Crashed {
		t.Errorf("state = %s, want crashed", st.State)
	}
}

func TestCrashAfterStartIsDetected(t *testing.T) {
	s := newFake(t, "FAKE_EXIT_AFTER=500ms")
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for s.Status().State != Crashed && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	st := s.Status()
	if st.State != Crashed || st.ExitCode != 7 {
		t.Fatalf("status = %+v, want crashed with exit code 7", st)
	}
	// It can be started again after a crash.
	if err := s.Start(context.Background()); err != nil {
		t.Fatalf("restart after crash: %v", err)
	}
	s.Stop(context.Background())
}

func TestPortInUse(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	s := newFake(t)
	s.opts.Listen = l.Addr().String()
	if err := s.Start(context.Background()); !errors.Is(err, ErrPortInUse) {
		t.Fatalf("err = %v, want ErrPortInUse", err)
	}
}

func TestVersion(t *testing.T) {
	self, _ := os.Executable()
	t.Setenv("FAKE_LLAMA_SWAP", "1")
	v, err := Version(self)
	if err != nil || v != "999" {
		t.Fatalf("Version = %q, %v", v, err)
	}
}

func TestDiscoverExplicit(t *testing.T) {
	if _, err := Discover(filepath.Join(t.TempDir(), "missing.exe")); err == nil {
		t.Error("expected error for a missing explicit path")
	}
	self, _ := os.Executable()
	if p, err := Discover(self); err != nil || p != self {
		t.Errorf("Discover(self) = %q, %v", p, err)
	}
}

func TestBaseURL(t *testing.T) {
	for in, want := range map[string]string{
		"127.0.0.1:8080": "http://127.0.0.1:8080",
		":8080":          "http://127.0.0.1:8080",
		"0.0.0.0:9000":   "http://127.0.0.1:9000",
	} {
		if got := baseURL(in); got != want {
			t.Errorf("baseURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRing(t *testing.T) {
	before := newRing(5)
	for _, s := range []string{"a", "b", "c"} {
		before.add(s)
	}
	for _, tc := range []struct {
		n    int
		want string
	}{
		{2, "bc"}, {3, "abc"}, {4, "abc"},
	} {
		if got := strings.Join(before.last(tc.n), ""); got != tc.want {
			t.Errorf("before wrap last(%d) = %q, want %q", tc.n, got, tc.want)
		}
	}

	r := newRing(3)
	for _, s := range []string{"a", "b", "c", "d"} {
		r.add(s)
	}
	for _, tc := range []struct {
		n    int
		want string
	}{
		{2, "cd"}, {3, "bcd"}, {4, "bcd"},
	} {
		if got := strings.Join(r.last(tc.n), ""); got != tc.want {
			t.Errorf("after wrap last(%d) = %q, want %q", tc.n, got, tc.want)
		}
	}
	if got := strings.Join(r.last(0), ""); got != "bcd" {
		t.Errorf("last(0) = %q", got)
	}
}
