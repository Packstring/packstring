package main

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/packstring/packstring/internal/diagnose"
)

func newWatchTestLanes() *LanesService {
	return &LanesService{loadErr: map[string]string{}, loading: map[string]bool{},
		diag: map[string]diagnose.Diagnosis{}, ready: map[string]time.Time{}, stopping: map[string]time.Time{}}
}

// #124: the crash watch runs without anyone calling Get, so a model that
// disappears while the Lanes page is closed is still noticed.
func TestCrashWatchNoticesExitWithoutGet(t *testing.T) {
	s := newWatchTestLanes()
	// Each tick takes the next state from the channel, so the test decides
	// what llama-swap reports and when.
	next := make(chan map[string]string)
	read := func() (map[string]string, bool) { return <-next, true }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); s.crashWatch(ctx, time.Millisecond, read) }()

	tracked := func() bool { s.mu.Lock(); defer s.mu.Unlock(); _, ok := s.ready["m"]; return ok }
	next <- map[string]string{"m": "ready"}
	waitFor(t, tracked, "model seen ready")
	next <- map[string]string{} // gone, and Packstring didn't stop it
	waitFor(t, func() bool { return !tracked() }, "exit noticed")
	cancel()
	<-done
}

// A running llama-swap that doesn't answer is skipped, not treated as
// "start over": that would forget the ready models and miss their crash.
func TestCrashWatchKeepsStateWhenReadFails(t *testing.T) {
	s := newWatchTestLanes()
	s.ready["m"] = time.Now()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	var mu sync.Mutex
	calls := 0
	go func() {
		defer close(done)
		s.crashWatch(ctx, time.Millisecond, func() (map[string]string, bool) {
			mu.Lock()
			calls++
			mu.Unlock()
			return nil, false
		})
	}()
	waitFor(t, func() bool { mu.Lock(); defer mu.Unlock(); return calls >= 3 }, "several ticks")
	cancel()
	<-done
	if _, ok := s.ready["m"]; !ok {
		t.Fatal("a failed read cleared the ready models")
	}
}

func TestLanesServiceShutdownStopsWatch(t *testing.T) {
	s := newWatchTestLanes()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	wctx, wcancel := context.WithCancel(ctx)
	s.watchCancel, s.watchDone = wcancel, done
	go func() {
		defer close(done)
		s.crashWatch(wctx, time.Hour, func() (map[string]string, bool) { return nil, false })
	}()
	if err := s.ServiceShutdown(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	default:
		t.Fatal("crash watch still running after shutdown")
	}
	if err := s.ServiceShutdown(); err != nil { // second call is a no-op
		t.Fatal(err)
	}
}

func waitFor(t *testing.T, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("timed out waiting for: %s", what)
}
