package main

import (
	"context"
	"time"

	"github.com/packstring/packstring/internal/supervisor"
	"github.com/wailsapp/wails/v3/pkg/application"
)

// crashWatchEvery is how often the background watch reads llama-swap's model
// states. The Lanes page polls about as often while it's open; this keeps
// crash detection going while it's closed, minimized or on another tab.
const crashWatchEvery = 3 * time.Second

// ServiceStartup starts the background crash watch (#124). Without it,
// watchExits ran only from Get, so a model that crashed while nobody had the
// Lanes page open was never noticed or diagnosed.
func (s *LanesService) ServiceStartup(ctx context.Context, _ application.ServiceOptions) error {
	_ = s.ServiceShutdown() // a second startup replaces the watch instead of leaking one
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	s.mu.Lock()
	s.watchCancel, s.watchDone = cancel, done
	s.mu.Unlock()
	go func() {
		defer close(done)
		s.crashWatch(ctx, crashWatchEvery, s.modelStates)
	}()
	return nil
}

// ServiceShutdown stops the background crash watch.
func (s *LanesService) ServiceShutdown() error {
	s.mu.Lock()
	cancel, done := s.watchCancel, s.watchDone
	s.watchCancel, s.watchDone = nil, nil
	s.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
	return nil
}

func (s *LanesService) crashWatch(ctx context.Context, every time.Duration, states func(context.Context) (map[string]string, bool)) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			state, ok := states(ctx)
			if !ok {
				continue
			}
			// Get and this watch share s.ready under s.mu, so each exit is
			// checked once, by whichever sees it first.
			s.mu.Lock()
			s.watchExits(state)
			s.mu.Unlock()
		}
	}
}

// modelStates reads llama-swap's model states for the crash watch. A nil
// map with ok means llama-swap is stopped or restarting (watchExits starts
// over, as Get does). ok is false when a running llama-swap didn't answer:
// a slow or busy llama-swap is retried next tick rather than forgetting
// which models were ready.
// ctx is the watch's own, so shutdown cancels a request in flight instead
// of waiting out its timeout.
func (s *LanesService) modelStates(ctx context.Context) (map[string]string, bool) {
	if s.sup == nil {
		return nil, false
	}
	info := s.sup.Info()
	if info.State != supervisor.Running {
		return nil, true
	}
	state, err := s.runningCtx(ctx, info.URL)
	if err != nil {
		return nil, false
	}
	return state, true
}
