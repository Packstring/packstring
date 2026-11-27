package langateway

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

type fakeClock struct {
	mu       sync.Mutex
	now      time.Time
	sleepers []fakeSleep
}

type fakeSleep struct {
	at time.Time
	ch chan time.Time
}

func newFakeClock() *fakeClock      { return &fakeClock{now: time.Unix(0, 0)} }
func (c *fakeClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *fakeClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	ch := make(chan time.Time, 1)
	if d <= 0 {
		ch <- c.now
	} else {
		c.sleepers = append(c.sleepers, fakeSleep{at: c.now.Add(d), ch: ch})
	}
	return ch
}
func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	remaining := c.sleepers[:0]
	for _, sleeper := range c.sleepers {
		if !sleeper.at.After(c.now) {
			sleeper.ch <- c.now
			close(sleeper.ch)
		} else {
			remaining = append(remaining, sleeper)
		}
	}
	c.sleepers = remaining
	c.mu.Unlock()
}

type fakeSource struct {
	mu        sync.Mutex
	running   map[string]string
	conflict  func(string, string) bool
	canonical func(string) string
	err       error
	called    chan struct{}
}

func (s *fakeSource) State(context.Context) (RuntimeState, error) {
	// The scheduler calls this outside its mutex, so the test source mirrors the
	// real HTTP source's snapshot boundary.
	s.mu.Lock()
	defer s.mu.Unlock()
	running := make(map[string]string, len(s.running))
	for model, state := range s.running {
		running[model] = state
	}
	if s.called != nil {
		select {
		case s.called <- struct{}{}:
		default:
		}
	}
	if s.err != nil {
		return RuntimeState{}, s.err
	}
	return RuntimeState{Running: running, Conflicts: s.conflict, Canonical: s.canonical}, nil
}

func waitGrant(t *testing.T, ch <-chan result) func() {
	t.Helper()
	select {
	case got := <-ch:
		if got.err != nil {
			t.Fatal(got.err)
		}
		return got.release
	case <-time.After(time.Second):
		t.Fatal("scheduler did not grant request")
		return nil
	}
}

func waitQueued(t *testing.T, s *Scheduler) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if len(s.Queue()) > 0 {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("scheduler did not observe queued request")
}

type result struct {
	release func()
	err     error
}

func admitAsync(s *Scheduler, key, model string, settings KeySettings) <-chan result {
	out := make(chan result, 1)
	go func() {
		release, err := s.Admit(context.Background(), key, key, model, settings)
		out <- result{release: release, err: err}
	}()
	return out
}

func testScheduler(t *testing.T, clock *fakeClock, source *fakeSource, batch bool, dwell, timeout time.Duration, log func(SchedulerEvent)) *Scheduler {
	t.Helper()
	s := NewScheduler(SchedulerConfig{Source: source, BatchSwaps: batch, Dwell: dwell, QueueTimeout: timeout, PollInterval: time.Millisecond, AgeBoost: time.Second, Now: clock.Now, After: clock.After, Log: log})
	t.Cleanup(s.Close)
	return s
}

func differentModels(a, b string) bool { return a != b }

func TestSchedulerNoSwapPassThrough(t *testing.T) {
	clock := newFakeClock()
	source := &fakeSource{running: map[string]string{"a": "ready"}, conflict: func(a, b string) bool { return false }, called: make(chan struct{}, 1)}
	s := testScheduler(t, clock, source, true, time.Minute, time.Minute, nil)
	first := admitAsync(s, "key", "a", KeySettings{})
	select {
	case <-source.called:
	case <-time.After(time.Second):
		t.Fatal("source not called")
	}
	if release := waitGrant(t, first); release == nil {
		t.Fatal("missing release")
	} else {
		release()
	}
	if release := waitGrant(t, admitAsync(s, "key", "b", KeySettings{})); release == nil {
		t.Fatal("compatible request was not admitted")
	} else {
		release()
	}
}

func TestSchedulerBatchesUntilDwell(t *testing.T) {
	clock := newFakeClock()
	source := &fakeSource{running: map[string]string{"a": "ready"}, conflict: differentModels}
	var events []SchedulerEvent
	s := testScheduler(t, clock, source, true, 2*time.Minute, 5*time.Minute, func(event SchedulerEvent) { events = append(events, event) })
	a := waitGrant(t, admitAsync(s, "a-key", "a", KeySettings{}))
	b := admitAsync(s, "b-key", "b", KeySettings{})
	waitQueued(t, s)
	clock.Advance(time.Minute)
	a()
	select {
	case <-b:
		t.Fatal("swap happened before dwell")
	default:
	}
	clock.Advance(time.Minute)
	bRelease := waitGrant(t, b)
	bRelease()
	if len(events) == 0 || events[len(events)-1].Kind != "switch" || events[len(events)-1].Model != "b" {
		t.Fatalf("switch event = %#v", events)
	}
	if len(events[len(events)-1].Unloading) != 1 || events[len(events)-1].Unloading[0] != "a" {
		t.Fatalf("switch unloading = %#v, want [a]", events[len(events)-1].Unloading)
	}
}

func TestSchedulerSwitchEventNamesOnlyConflictingResidentModel(t *testing.T) {
	clock := newFakeClock()
	conflict := func(requested, loaded string) bool {
		return (requested == "test-gpt-oss-20b" && loaded == "test-gemma-4-12b") ||
			(requested == "test-gemma-4-12b" && loaded == "test-gpt-oss-20b")
	}
	source := &fakeSource{
		running: map[string]string{
			"inkling-2-mini-ud-q4-k-xl": "ready",
			"test-gemma-4-12b":          "ready",
		},
		conflict: conflict,
	}
	var events []SchedulerEvent
	s := testScheduler(t, clock, source, false, 0, 5*time.Minute, func(event SchedulerEvent) {
		events = append(events, event)
	})

	waitGrant(t, admitAsync(s, "key", "test-gpt-oss-20b", KeySettings{}))()

	if len(events) != 1 {
		t.Fatalf("events = %#v, want one switch", events)
	}
	if got := events[0].Unloading; len(got) != 1 || got[0] != "test-gemma-4-12b" {
		t.Fatalf("switch unloading = %#v, want [test-gemma-4-12b]", got)
	}
}

func TestSchedulerPriorityAndAgeing(t *testing.T) {
	clock := newFakeClock()
	source := &fakeSource{running: map[string]string{"a": "ready"}, conflict: differentModels}
	s := testScheduler(t, clock, source, false, 0, 5*time.Minute, nil)
	a := waitGrant(t, admitAsync(s, "a-key", "a", KeySettings{}))
	low := admitAsync(s, "low", "b", KeySettings{Priority: PriorityLow})
	high := admitAsync(s, "high", "c", KeySettings{Priority: PriorityHigh})
	deadline := time.Now().Add(time.Second)
	for len(s.Queue()) < 2 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	a()
	time.Sleep(5 * time.Millisecond)
	first := waitGrant(t, high)
	select {
	case <-low:
		t.Fatal("low priority request overtook high priority request")
	default:
	}
	first()
	clock.Advance(2 * time.Second)
	second := waitGrant(t, low)
	second()
}

func TestSchedulerAgeingRaisesLowPriority(t *testing.T) {
	clock := newFakeClock()
	source := &fakeSource{running: map[string]string{"a": "ready"}, conflict: differentModels}
	s := testScheduler(t, clock, source, false, 0, 5*time.Minute, nil)
	a := waitGrant(t, admitAsync(s, "a-key", "a", KeySettings{}))
	low := admitAsync(s, "low", "b", KeySettings{Priority: PriorityLow})
	waitQueued(t, s)
	clock.Advance(2 * time.Second)
	normal := admitAsync(s, "normal", "c", KeySettings{Priority: PriorityNormal})
	deadline := time.Now().Add(time.Second)
	for len(s.Queue()) < 2 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	a()
	lowRelease := waitGrant(t, low)
	select {
	case <-normal:
		t.Fatal("normal priority overtook an aged low priority request")
	default:
	}
	lowRelease()
	normalRelease := waitGrant(t, normal)
	normalRelease()
}

func TestSchedulerPerKeyCapTimeoutAndCancel(t *testing.T) {
	clock := newFakeClock()
	source := &fakeSource{running: map[string]string{"a": "ready"}, conflict: differentModels}
	s := testScheduler(t, clock, source, false, 0, time.Second, nil)
	settings := KeySettings{MaxInFlight: 1}
	first := waitGrant(t, admitAsync(s, "same", "a", settings))
	second := admitAsync(s, "same", "a", settings)
	waitQueued(t, s)
	time.Sleep(5 * time.Millisecond)
	clock.Advance(time.Second)
	time.Sleep(5 * time.Millisecond)
	select {
	case got := <-second:
		if got.err == nil || !errors.Is(got.err, ErrQueueTimeout) {
			t.Fatalf("timeout result = %#v", got)
		}
	default:
		t.Fatal("request did not time out")
	}
	first()

	ctx, cancel := context.WithCancel(context.Background())
	canceled := make(chan error, 1)
	go func() {
		_, err := s.Admit(ctx, "same", "same", "b", settings)
		canceled <- err
	}()
	cancel()
	select {
	case err := <-canceled:
		if !errors.Is(err, ErrClientCanceled) {
			t.Fatalf("cancel error = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("canceled request remained queued")
	}
}

func TestSchedulerStreamingRequestCountsUntilRelease(t *testing.T) {
	clock := newFakeClock()
	source := &fakeSource{running: map[string]string{"a": "ready"}, conflict: func(string, string) bool { return false }}
	s := testScheduler(t, clock, source, true, time.Minute, time.Minute, nil)
	stream := waitGrant(t, admitAsync(s, "stream", "a", KeySettings{MaxInFlight: 1}))
	waiting := admitAsync(s, "stream", "a", KeySettings{MaxInFlight: 1})
	waitQueued(t, s)
	select {
	case <-waiting:
		t.Fatal("second request passed while the stream was still in flight")
	default:
	}
	stream()
	release := waitGrant(t, waiting)
	release()
}

func TestSchedulerDrainsLoadedModelAfterDwell(t *testing.T) {
	clock := newFakeClock()
	source := &fakeSource{running: map[string]string{"a": "ready"}, conflict: differentModels}
	s := testScheduler(t, clock, source, true, 2*time.Minute, 10*time.Minute, nil)
	a1 := waitGrant(t, admitAsync(s, "a-key", "a", KeySettings{}))
	b := admitAsync(s, "b-key", "b", KeySettings{})
	waitQueued(t, s)
	clock.Advance(3 * time.Minute) // a's dwell is over while a1 is still running
	// Steady traffic for a must not keep b waiting: a new a request now
	// queues behind b instead of extending a's turn.
	a2 := admitAsync(s, "a-key", "a", KeySettings{})
	deadline := time.Now().Add(time.Second)
	for len(s.Queue()) < 2 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if len(s.Queue()) != 2 {
		t.Fatalf("queue = %+v, want b and the new a request waiting", s.Queue())
	}
	a1()
	waitGrant(t, b)()
	select {
	case <-a2:
		t.Fatal("a was admitted again within b's dwell")
	default:
	}
}

func TestSchedulerLetsRequestsThroughWhenRunningIsUnreadable(t *testing.T) {
	clock := newFakeClock()
	source := &fakeSource{err: errors.New("connection refused"), conflict: differentModels}
	s := testScheduler(t, clock, source, true, time.Minute, time.Minute, nil)
	// llama-swap is down: the proxy, not the queue, should answer.
	waitGrant(t, admitAsync(s, "key", "a", KeySettings{}))()
}

func TestSchedulerCountsAliasesAsTheirModel(t *testing.T) {
	clock := newFakeClock()
	canonical := func(m string) string {
		if m == "alpha" {
			return "a"
		}
		return m
	}
	conflict := func(x, y string) bool { return canonical(x) != canonical(y) }
	source := &fakeSource{running: map[string]string{"a": "ready"}, conflict: conflict, canonical: canonical}
	s := testScheduler(t, clock, source, true, 2*time.Minute, 5*time.Minute, nil)
	a := waitGrant(t, admitAsync(s, "k1", "a", KeySettings{}))
	// The alias of the loaded model needs no swap and is admitted at once.
	alias := waitGrant(t, admitAsync(s, "k2", "alpha", KeySettings{}))
	alias()
	a()
}
