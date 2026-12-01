package langateway

import (
	"context"
	"errors"
	"sort"
	"sync"
	"time"
)

// Priority controls which waiting model gets the next swap opportunity.
type Priority string

const (
	PriorityLow    Priority = "low"
	PriorityNormal Priority = "normal"
	PriorityHigh   Priority = "high"
)

const (
	DefaultKeyMaxInFlight = 4
	DefaultSwapDwell      = 2 * time.Minute
	DefaultQueueTimeout   = 3 * time.Minute
	DefaultPollInterval   = 300 * time.Millisecond
	DefaultIdlePoll       = 5 * time.Second
	DefaultAgeBoost       = 30 * time.Second
)

// KeySettings are safe metadata. They are sent with a verifier in service
// mode, never with the plaintext key.
type KeySettings struct {
	Priority           Priority `json:"priority"`
	MaxInFlight        int      `json:"maxInFlight"`
	TokensPerDay       int64    `json:"tokensPerDay,omitempty"`
	RequestsPerMinute  int      `json:"requestsPerMinute,omitempty"`
	ConcurrentRequests int      `json:"concurrentRequests,omitempty"`
}

func normalizeKeySettings(s KeySettings) KeySettings {
	switch s.Priority {
	case PriorityLow, PriorityHigh:
	default:
		s.Priority = PriorityNormal
	}
	if s.MaxInFlight <= 0 {
		s.MaxInFlight = DefaultKeyMaxInFlight
	}
	if s.TokensPerDay < 0 {
		s.TokensPerDay = 0
	}
	if s.RequestsPerMinute < 0 {
		s.RequestsPerMinute = 0
	}
	if s.ConcurrentRequests < 0 {
		s.ConcurrentRequests = 0
	}
	return s
}

// RuntimeState is the scheduler's view of llama-swap. Running contains the
// models llama-swap reports as ready or starting. Conflicts must be symmetric:
// true means loading the first model requires unloading the second.
type RuntimeState struct {
	Running   map[string]string
	Conflicts func(requested, loaded string) bool
	// CanLoad includes all currently loaded models, not just pairwise conflicts.
	// It matters for capacity pools where three individually compatible models
	// can exceed a pool together.
	CanLoad func(requested string, loaded []string) bool
	// Canonical maps a model alias to the ID llama-swap reports in /running.
	Canonical func(model string) string
}

// RuntimeSource supplies /running and the routing rules Packstring wrote.
// Keeping this behind an interface makes queue decisions deterministic in tests.
type RuntimeSource interface {
	State(context.Context) (RuntimeState, error)
}

// SchedulerEvent explains decisions in the Packstring log.
type SchedulerEvent struct {
	Kind       string
	Model      string
	WaitingFor string
	Unloading  []string
}

type SchedulerConfig struct {
	Source       RuntimeSource
	BatchSwaps   bool
	Dwell        time.Duration
	QueueTimeout time.Duration
	PollInterval time.Duration
	IdlePoll     time.Duration
	AgeBoost     time.Duration
	Now          func() time.Time
	After        func(time.Duration) <-chan time.Time
	Log          func(SchedulerEvent)
}

var (
	ErrSchedulerClosed = errors.New("LAN scheduler is closed")
	ErrClientCanceled  = errors.New("request canceled while waiting for a model")
	ErrQueueTimeout    = errors.New("model request waited too long for a swap")
)

// QueueError is returned when a request gives up in the scheduler queue.
type QueueError struct {
	RetryAfter time.Duration
	Err        error
}

func (e *QueueError) Error() string { return e.Err.Error() }
func (e *QueueError) Unwrap() error { return e.Err }

// QueueEntry is safe to expose in the LAN settings panel.
type QueueEntry struct {
	Model    string `json:"model"`
	KeyLabel string `json:"keyLabel"`
	Priority string `json:"priority"`
	Age      string `json:"age"`
}

type admission struct{ release func() }

type queuedRequest struct {
	seq      uint64
	keyID    string
	keyLabel string
	settings KeySettings
	model    string
	queuedAt time.Time
	result   chan admissionResult
	state    requestState
	release  func()
}

type requestState uint8

const (
	requestQueued requestState = iota + 1
	requestGranted
	requestFinished
)

type admissionResult struct {
	grant admission
	err   error
}

// Scheduler admits requests before they enter the reverse proxy. A granted
// request owns one in-flight slot until its release function is called.
type Scheduler struct {
	mu     sync.Mutex
	cfg    SchedulerConfig
	queue  []*queuedRequest
	active map[string]int
	byKey  map[string]int
	seq    uint64
	notify chan struct{}
	closed chan struct{}
	done   chan struct{}
	// stopPoll cancels an in-flight /running poll so Close doesn't wait on it.
	pollBase context.Context
	stopPoll context.CancelFunc

	runtime      RuntimeState
	runtimeKnown bool
	lastPoll     time.Time
	refresh      bool
	loadedAt     map[string]time.Time
	selected     string
	selectedAt   time.Time
	held         map[string]bool
}

func NewScheduler(cfg SchedulerConfig) *Scheduler {
	if cfg.Dwell <= 0 {
		cfg.Dwell = DefaultSwapDwell
	}
	if cfg.QueueTimeout <= 0 {
		cfg.QueueTimeout = DefaultQueueTimeout
	}
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = DefaultPollInterval
	}
	if cfg.IdlePoll <= 0 {
		cfg.IdlePoll = DefaultIdlePoll
	}
	if cfg.AgeBoost <= 0 {
		cfg.AgeBoost = DefaultAgeBoost
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.After == nil {
		cfg.After = time.After
	}
	s := &Scheduler{
		cfg: cfg, active: map[string]int{}, byKey: map[string]int{},
		notify: make(chan struct{}), closed: make(chan struct{}), done: make(chan struct{}),
		loadedAt: map[string]time.Time{}, refresh: true,
		held: map[string]bool{},
	}
	s.pollBase, s.stopPoll = context.WithCancel(context.Background())
	go s.loop()
	return s
}

func (s *Scheduler) loop() {
	defer close(s.done)
	for {
		s.evaluate()
		s.mu.Lock()
		if len(s.queue) == 0 && s.cfg.Source == nil {
			s.mu.Unlock()
			select {
			case <-s.notify:
			case <-s.closed:
				return
			}
			continue
		}
		wait := s.nextWaitLocked(s.cfg.Now())
		notify := s.notify
		s.mu.Unlock()
		select {
		case <-notify:
		case <-s.cfg.After(wait):
		case <-s.closed:
			return
		}
	}
}

func (s *Scheduler) signalLocked() {
	close(s.notify)
	s.notify = make(chan struct{})
}

func (s *Scheduler) nextWaitLocked(now time.Time) time.Duration {
	wait := s.cfg.PollInterval
	if len(s.queue) == 0 {
		wait = s.cfg.IdlePoll
	}
	if !s.lastPoll.IsZero() && now.Sub(s.lastPoll) < wait {
		wait -= now.Sub(s.lastPoll)
	}
	for _, q := range s.queue {
		if d := s.cfg.QueueTimeout - now.Sub(q.queuedAt); d > 0 && d < wait {
			wait = d
		}
	}
	if wait <= 0 {
		return time.Nanosecond
	}
	return wait
}

// Admit waits until the request may enter llama-swap. The release function is
// required even for non-streaming responses; for SSE it is held until the
// handler returns, which is when the stream has ended.
func (s *Scheduler) Admit(ctx context.Context, keyID, keyLabel, model string, settings KeySettings) (func(), error) {
	if ctx == nil {
		ctx = context.Background()
	}
	settings = normalizeKeySettings(settings)
	q := &queuedRequest{keyID: keyID, keyLabel: safeLabel(keyLabel), settings: settings, model: model, result: make(chan admissionResult, 1), state: requestQueued}
	s.mu.Lock()
	if s.isClosedLocked() {
		s.mu.Unlock()
		return nil, ErrSchedulerClosed
	}
	s.seq++
	q.seq, q.queuedAt = s.seq, s.cfg.Now()
	s.queue = append(s.queue, q)
	s.refresh = true
	s.signalLocked()
	s.mu.Unlock()

	select {
	case result := <-q.result:
		return result.grant.release, result.err
	case <-ctx.Done():
		s.mu.Lock()
		if q.state == requestQueued {
			s.removeLocked(q)
			q.state = requestFinished
			s.signalLocked()
			s.mu.Unlock()
			return nil, ErrClientCanceled
		}
		release := q.release
		s.mu.Unlock()
		if release != nil {
			release()
		}
		return nil, ErrClientCanceled
	}
}

func (s *Scheduler) isClosedLocked() bool {
	select {
	case <-s.closed:
		return true
	default:
		return false
	}
}

func (s *Scheduler) removeLocked(want *queuedRequest) {
	for i, q := range s.queue {
		if q == want {
			s.queue = append(s.queue[:i], s.queue[i+1:]...)
			return
		}
	}
}

func (s *Scheduler) evaluate() {
	s.mu.Lock()
	now := s.cfg.Now()
	needRefresh := s.refresh || s.lastPoll.IsZero()
	if len(s.queue) > 0 {
		needRefresh = needRefresh || now.Sub(s.lastPoll) >= s.cfg.PollInterval
	} else {
		needRefresh = needRefresh || now.Sub(s.lastPoll) >= s.cfg.IdlePoll
	}
	s.refresh = false
	s.mu.Unlock()
	if needRefresh && s.cfg.Source != nil {
		pollCtx, cancel := context.WithTimeout(s.pollBase, 3*time.Second)
		state, err := s.cfg.Source.State(pollCtx)
		cancel()
		s.mu.Lock()
		s.lastPoll = s.cfg.Now()
		if err == nil {
			s.runtime = state
			s.runtimeKnown = true
			if state.Canonical != nil {
				// Compare and count requests by real model ID, not by alias.
				for _, q := range s.queue {
					q.model = state.Canonical(q.model)
				}
			}
			for model := range state.Running {
				if _, ok := s.loadedAt[model]; !ok {
					s.loadedAt[model] = now
				}
			}
			for model := range s.loadedAt {
				if _, ok := state.Running[model]; !ok && model != s.selected {
					delete(s.loadedAt, model)
				}
			}
		}
		s.mu.Unlock()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now = s.cfg.Now()
	// A model only stays "held" (logged once) while a request for it waits;
	// otherwise a timed-out or cancelled request would silence the next hold.
	for model := range s.held {
		waiting := false
		for _, q := range s.queue {
			if q.model == model {
				waiting = true
				break
			}
		}
		if !waiting {
			delete(s.held, model)
		}
	}
	if len(s.queue) == 0 {
		return
	}
	for i := 0; i < len(s.queue); {
		q := s.queue[i]
		if now.Sub(q.queuedAt) >= s.cfg.QueueTimeout {
			s.queue = append(s.queue[:i], s.queue[i+1:]...)
			q.state = requestFinished
			q.result <- admissionResult{err: &QueueError{RetryAfter: time.Second, Err: ErrQueueTimeout}}
			continue
		}
		i++
	}
	for {
		q := s.nextGrantableLocked(now)
		if q == nil {
			for _, waiting := range s.queue {
				if s.byKey[waiting.keyID] >= waiting.settings.MaxInFlight || s.grantKindLocked(waiting.model, now) != 0 {
					continue
				}
				if blockedBy := s.waitingForLocked(waiting.model, now); blockedBy != "" && !s.held[waiting.model] {
					s.held[waiting.model] = true
					if s.cfg.Log != nil {
						s.cfg.Log(SchedulerEvent{Kind: "hold", Model: waiting.model, WaitingFor: blockedBy})
					}
				}
			}
			return
		}
		s.grantLocked(q, now)
		now = s.cfg.Now()
	}
}

func (s *Scheduler) nextGrantableLocked(now time.Time) *queuedRequest {
	if !s.runtimeKnown && s.cfg.Source != nil && s.lastPoll.IsZero() {
		return nil // wait for the first /running answer
	}
	var best *queuedRequest
	for _, q := range s.queue {
		if s.byKey[q.keyID] >= q.settings.MaxInFlight {
			continue
		}
		kind := s.grantKindLocked(q.model, now)
		if kind == 0 || (kind == 1 && s.drainingLocked(q, now)) {
			continue
		}
		if best == nil || s.beforeLocked(q, best, now) {
			best = q
		}
	}
	return best
}

// grantKind is 1 for a no-swap admission and 2 for an admission that changes
// the resident model set after the dwell rule has been met.
func (s *Scheduler) grantKindLocked(model string, now time.Time) int {
	if s.runtimeKnown && s.runtime.Conflicts == nil {
		return 0 // a missing routing source must fail closed
	}
	if !s.runtimeKnown {
		// /running couldn't be read (llama-swap down or restarting): let the
		// request through so the proxy answers at once instead of queueing.
		return 1
	}
	if model == s.selected {
		return 1
	}
	if s.selected != "" && s.cfg.BatchSwaps && s.runtime.Conflicts(model, s.selected) && !s.selectedAt.IsZero() && now.Sub(s.selectedAt) < s.cfg.Dwell {
		return 0
	}
	loaded := s.loadedModelsLocked(model)
	if s.runtime.CanLoad != nil && s.runtime.CanLoad(model, loaded) {
		return 1
	}
	if s.selected != "" && s.active[s.selected] > 0 && s.runtime.Conflicts(model, s.selected) {
		return 0
	}
	for loaded := range s.runtime.Running {
		if loaded == model || !s.runtime.Conflicts(model, loaded) {
			continue
		}
		if s.active[loaded] > 0 {
			return 0
		}
		if s.cfg.BatchSwaps {
			at := s.loadedAt[loaded]
			if !at.IsZero() && now.Sub(at) < s.cfg.Dwell {
				return 0
			}
		}
		return 2
	}
	if s.runtime.CanLoad != nil {
		// The capacity may be exceeded only by the combination, even though
		// every individual pair fits; this is still a swap opportunity.
		if s.cfg.BatchSwaps {
			for _, loaded := range loaded {
				if at := s.loadedAt[loaded]; !at.IsZero() && now.Sub(at) < s.cfg.Dwell {
					return 0
				}
			}
		}
		return 2
	}
	return 1
}

// drainingLocked holds back new requests for a resident model once its dwell
// is over and an older request for a conflicting model is waiting for a swap.
// Without it, steady traffic for the loaded model would keep it busy forever
// and the waiting request would only ever time out.
func (s *Scheduler) drainingLocked(q *queuedRequest, now time.Time) bool {
	if !s.runtimeKnown || s.runtime.Conflicts == nil || !s.residentLocked(q.model) {
		return false
	}
	if s.cfg.BatchSwaps && !s.dwellOverLocked(q.model, now) {
		return false
	}
	for _, w := range s.queue {
		if w.seq >= q.seq || w.model == q.model || s.byKey[w.keyID] >= w.settings.MaxInFlight {
			continue
		}
		if s.runtime.Conflicts(w.model, q.model) {
			return true
		}
	}
	return false
}

func (s *Scheduler) residentLocked(model string) bool {
	if model == s.selected {
		return true
	}
	_, ok := s.runtime.Running[model]
	return ok
}

func (s *Scheduler) dwellOverLocked(model string, now time.Time) bool {
	at := s.loadedAt[model]
	if model == s.selected {
		at = s.selectedAt
	}
	return at.IsZero() || now.Sub(at) >= s.cfg.Dwell
}

func (s *Scheduler) loadedModelsLocked(requested string) []string {
	loaded := make([]string, 0, len(s.runtime.Running)+1)
	for model := range s.runtime.Running {
		if model != requested {
			loaded = append(loaded, model)
		}
	}
	if s.selected != "" && s.selected != requested && s.active[s.selected] > 0 {
		found := false
		for _, model := range loaded {
			if model == s.selected {
				found = true
				break
			}
		}
		if !found {
			loaded = append(loaded, s.selected)
		}
	}
	return loaded
}

// conflictingModelsLocked names the resident models the request will displace.
// Capacity-only swaps can have no pairwise conflict to report.
func (s *Scheduler) conflictingModelsLocked(requested string) []string {
	if s.runtime.Conflicts == nil {
		return nil
	}
	loadedModels := s.loadedModelsLocked(requested)
	conflicts := make([]string, 0, len(loadedModels))
	for _, loaded := range loadedModels {
		if s.runtime.Conflicts(requested, loaded) {
			conflicts = append(conflicts, loaded)
		}
	}
	sort.Strings(conflicts)
	return conflicts
}

func (s *Scheduler) activeConflictLocked(model string) string {
	if s.runtime.Conflicts == nil {
		return ""
	}
	if s.selected != "" && s.active[s.selected] > 0 && s.runtime.Conflicts(model, s.selected) {
		return s.selected
	}
	for loaded := range s.runtime.Running {
		if loaded != model && s.active[loaded] > 0 && s.runtime.Conflicts(model, loaded) {
			return loaded
		}
	}
	if s.runtime.CanLoad != nil && !s.runtime.CanLoad(model, s.loadedModelsLocked(model)) {
		for loaded := range s.runtime.Running {
			if loaded != model && s.active[loaded] > 0 {
				return loaded
			}
		}
	}
	return ""
}

func (s *Scheduler) waitingForLocked(model string, now time.Time) string {
	if s.runtime.Conflicts == nil {
		return ""
	}
	if blocked := s.activeConflictLocked(model); blocked != "" {
		return blocked
	}
	if s.selected != "" && s.runtime.Conflicts(model, s.selected) && s.cfg.BatchSwaps && !s.selectedAt.IsZero() && now.Sub(s.selectedAt) < s.cfg.Dwell {
		return s.selected
	}
	for loaded := range s.runtime.Running {
		if loaded == model || !s.runtime.Conflicts(model, loaded) {
			continue
		}
		if s.active[loaded] > 0 {
			return loaded
		}
		if s.cfg.BatchSwaps {
			if at := s.loadedAt[loaded]; !at.IsZero() && now.Sub(at) < s.cfg.Dwell {
				return loaded
			}
		}
	}
	return ""
}

func (s *Scheduler) beforeLocked(a, b *queuedRequest, now time.Time) bool {
	pa := effectivePriority(a.settings.Priority, now.Sub(a.queuedAt), s.cfg.AgeBoost)
	pb := effectivePriority(b.settings.Priority, now.Sub(b.queuedAt), s.cfg.AgeBoost)
	if pa != pb {
		return pa > pb
	}
	return a.seq < b.seq
}

func effectivePriority(p Priority, age time.Duration, boost time.Duration) int {
	base := 1
	if p == PriorityLow {
		base = 0
	} else if p == PriorityHigh {
		base = 2
	}
	if boost > 0 {
		base += int(age / boost)
	}
	return base
}

func (s *Scheduler) grantLocked(q *queuedRequest, now time.Time) {
	s.removeLocked(q)
	delete(s.held, q.model)
	kind := s.grantKindLocked(q.model, now)
	if kind == 2 {
		unloading := s.conflictingModelsLocked(q.model)
		s.selected, s.selectedAt = q.model, now
		if s.cfg.Log != nil {
			s.cfg.Log(SchedulerEvent{Kind: "switch", Model: q.model, Unloading: unloading})
		}
	}
	s.active[q.model]++
	s.byKey[q.keyID]++
	q.state = requestGranted
	q.release = func() { s.release(q) }
	q.result <- admissionResult{grant: admission{release: q.release}}
}

func (s *Scheduler) release(q *queuedRequest) {
	s.mu.Lock()
	if q.state != requestGranted {
		s.mu.Unlock()
		return
	}
	q.state = requestFinished
	if s.active[q.model] > 1 {
		s.active[q.model]--
	} else {
		delete(s.active, q.model)
	}
	if s.byKey[q.keyID] > 1 {
		s.byKey[q.keyID]--
	} else {
		delete(s.byKey, q.keyID)
	}
	s.refresh = true
	s.signalLocked()
	s.mu.Unlock()
}

// Queue returns a stable, oldest-first view of requests still waiting.
func (s *Scheduler) Queue() []QueueEntry {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.cfg.Now()
	out := make([]QueueEntry, 0, len(s.queue))
	for _, q := range s.queue {
		out = append(out, QueueEntry{Model: q.model, KeyLabel: q.keyLabel, Priority: string(q.settings.Priority), Age: now.Sub(q.queuedAt).Round(time.Second).String()})
	}
	return out
}

func (s *Scheduler) Close() {
	s.mu.Lock()
	if s.isClosedLocked() {
		s.mu.Unlock()
		return
	}
	close(s.closed)
	s.stopPoll()
	for _, q := range s.queue {
		q.state = requestFinished
		q.result <- admissionResult{err: ErrSchedulerClosed}
	}
	s.queue = nil
	s.signalLocked()
	s.mu.Unlock()
	<-s.done
}
