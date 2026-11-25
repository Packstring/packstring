package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"

	"github.com/packstring/packstring/internal/history"
	"github.com/packstring/packstring/internal/logstore"
	"github.com/packstring/packstring/internal/supervisor"
)

// llama-swap v274 answers limit=1000 with 400 "limit must be between 1 and
// 999"; pages come newest first, so paging stops at the first page that
// holds nothing new and a modest page size keeps each refresh small.
const historyPageLimit = 200

// HistoryTokens is the timing data llama-swap reports for a request.
type HistoryTokens struct {
	CacheTokens     int64   `json:"cacheTokens"`
	DraftTokens     int64   `json:"draftTokens"`
	DraftAccTokens  int64   `json:"draftAcceptedTokens"`
	InputTokens     int64   `json:"inputTokens"`
	OutputTokens    int64   `json:"outputTokens"`
	ReasoningTokens int64   `json:"reasoningTokens"`
	PromptPerSecond float64 `json:"promptTokensPerSecond"`
	TokensPerSecond float64 `json:"tokensPerSecond"`
}

// HistoryLoad describes a model load seen on the llama-swap event stream.
type HistoryLoad struct {
	Model      string    `json:"model"`
	Name       string    `json:"name"`
	StartedAt  time.Time `json:"startedAt"`
	ReadyAt    time.Time `json:"readyAt"`
	DurationMS float64   `json:"durationMs"`
}

// HistoryRecord is one completed request, without a request or response body.
type HistoryRecord struct {
	Key         string        `json:"key"`
	RunID       string        `json:"runId"`
	ID          int64         `json:"id"`
	Timestamp   time.Time     `json:"timestamp"`
	Src         string        `json:"src"`
	Client      string        `json:"client"`
	ClientLabel string        `json:"clientLabel"`
	Model       string        `json:"model"`
	Task        string        `json:"task"`
	Route       string        `json:"route"`
	RequestPath string        `json:"requestPath"`
	Status      int           `json:"status"`
	DurationMS  float64       `json:"durationMs"`
	Tokens      HistoryTokens `json:"tokens"`
	CaptureID   string        `json:"captureId"`
	HasCapture  bool          `json:"hasCapture"`
	CausedLoad  *HistoryLoad  `json:"causedLoad,omitempty"`
}

// HistoryFilter is applied by the History page. Dates are interpreted in UTC
// by the frontend; zero dates mean no bound.
type HistoryFilter struct {
	Model  string    `json:"model"`
	Client string    `json:"client"`
	Status string    `json:"status"`
	From   time.Time `json:"from"`
	To     time.Time `json:"to"`
	Sort   string    `json:"sort"` // newest or duration
	Limit  int       `json:"limit"`
}

type HistoryPage struct {
	Records  []HistoryRecord `json:"records"`
	Total    int             `json:"total"`
	Models   []string        `json:"models"`
	Clients  []string        `json:"clients"`
	Statuses []int           `json:"statuses"`
	Error    string          `json:"error"`
}

type historyLoadSpan struct {
	RunID     string
	Model     string
	Name      string
	StartedAt time.Time
	ReadyAt   time.Time
}

// HistoryService follows llama-swap's event stream and owns the durable,
// body-free copy of activity history.
type HistoryService struct {
	sup      *SupervisorService
	settings *settingsStore
	store    *history.Store
	// keyLabel names the LAN key behind a gateway request (LANService.KeyLabelFor).
	keyLabel func(src string, finished time.Time) string

	mu          sync.Mutex
	records     map[string]history.Activity
	transitions []history.Transition
	lastStates  map[string]string
	cancel      context.CancelFunc
	streamStop  context.CancelFunc
	streamKey   string
	streamBase  string
	streamWG    sync.WaitGroup
	followWG    sync.WaitGroup
}

func historyDir() string {
	dir, err := os.UserCacheDir() // %LOCALAPPDATA% on Windows
	if err != nil {
		dir = os.TempDir()
	}
	return filepath.Join(dir, "Packstring", "history")
}

func NewHistoryService(settings *settingsStore, sup *SupervisorService) *HistoryService {
	s := &HistoryService{settings: settings, sup: sup, store: history.NewStore(historyDir()), records: map[string]history.Activity{}, lastStates: map[string]string{}}
	if lines, err := s.store.Read(); err == nil {
		for _, line := range lines {
			switch line.Kind {
			case "activity":
				if line.Activity != nil {
					s.records[line.Key] = *line.Activity
				}
			case "transition":
				if line.Transition != nil {
					s.transitions = append(s.transitions, *line.Transition)
					s.lastStates[line.Transition.RunID+"\x00"+line.Transition.ID] = line.Transition.State
				}
			}
		}
	} else {
		logEvent("", logstore.Warn, "request history disabled: %v", err)
	}
	return s
}

func (s *HistoryService) ServiceStartup(context.Context, application.ServiceOptions) error {
	ctx, cancel := context.WithCancel(context.Background())
	s.mu.Lock()
	s.cancel = cancel
	s.mu.Unlock()
	s.followWG.Add(1)
	go func() {
		defer s.followWG.Done()
		s.follow(ctx)
	}()
	return nil
}

func (s *HistoryService) ServiceShutdown() error {
	s.mu.Lock()
	if s.cancel != nil {
		s.cancel()
	}
	if s.streamStop != nil {
		s.streamStop()
	}
	s.mu.Unlock()
	s.followWG.Wait()
	s.streamWG.Wait()
	return s.store.Close()
}

func supervisorRunID(info SupervisorInfo) string {
	if !info.StartedAt.IsZero() {
		return info.StartedAt.UTC().Format(time.RFC3339Nano)
	}
	return info.URL + ":" + strconv.Itoa(info.PID)
}

func (s *HistoryService) follow(ctx context.Context) {
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	for {
		s.reconcile(ctx)
		select {
		case <-ctx.Done():
			s.stopStream()
			return
		case <-tick.C:
		}
	}
}

func (s *HistoryService) reconcile(ctx context.Context) {
	info := s.sup.Info()
	if info.State != supervisor.Starting && info.State != supervisor.Running {
		s.stopStream()
		return
	}
	runID := supervisorRunID(info)
	s.mu.Lock()
	changed := s.streamKey != runID || s.streamBase != info.URL
	if !changed {
		s.mu.Unlock()
		return
	}
	if s.streamStop != nil {
		s.streamStop()
	}
	streamCtx, stop := context.WithCancel(ctx)
	s.streamStop, s.streamKey, s.streamBase = stop, runID, info.URL
	s.streamWG.Add(1)
	s.mu.Unlock()
	go func() {
		defer s.streamWG.Done()
		s.stream(streamCtx, info.URL, runID)
	}()
}

func (s *HistoryService) stopStream() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.streamStop != nil {
		s.streamStop()
		s.streamStop = nil
	}
	s.streamKey, s.streamBase = "", ""
}

func (s *HistoryService) stream(ctx context.Context, base, runID string) {
	backoff := time.Second
	for ctx.Err() == nil {
		_ = s.fetchActivity(ctx, base, runID)
		err := s.connectEvents(ctx, base, runID)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			logEvent("", logstore.Debug, "request history event stream: %v", err)
		}
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		if backoff < 30*time.Second {
			backoff *= 2
		}
	}
}

func (s *HistoryService) fetchActivity(ctx context.Context, base, runID string) error {
	for page := 1; ; page++ {
		var response history.ActivityPage
		if err := s.getJSON(ctx, fmt.Sprintf("%s/api/metrics/activity?page=%d&limit=%d", base, page, historyPageLimit), &response); err != nil {
			return err
		}
		added := 0
		for _, activity := range response.Data {
			if s.addActivity(runID, activity) {
				added++
			}
		}
		if added == 0 || len(response.Data) == 0 ||(response.TotalPages > 0 && page >= response.TotalPages) || (response.TotalPages == 0 && len(response.Data) < historyPageLimit) {
			return nil
		}
	}
}

func (s *HistoryService) getJSON(ctx context.Context, endpoint string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("llama-swap returned %s", resp.Status)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func (s *HistoryService) connectEvents(ctx context.Context, base, runID string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/events", nil)
	if err != nil {
		return err
	}
	resp, err := (&http.Client{}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("llama-swap events returned %s", resp.Status)
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	var data strings.Builder
	flush := func() {
		if data.Len() == 0 {
			return
		}
		event, parseErr := history.ParseEvent([]byte(data.String()))
		data.Reset()
		if parseErr != nil {
			return
		}
		s.handleEvent(ctx, runID, base, event)
	}
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == "":
			flush()
		case strings.HasPrefix(line, "data:"):
			if data.Len() > 0 {
				data.WriteByte('\n')
			}
			data.WriteString(strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		}
	}
	flush()
	return sc.Err()
}

func (s *HistoryService) handleEvent(ctx context.Context, runID, base string, event history.Event) {
	switch event.Type {
	case "activity":
		// The event carries only an ID; the paginated endpoint is the source of
		// the complete row and keeps bodies out of this service.
		if err := s.fetchActivity(ctx, base, runID); err != nil && ctx.Err() == nil {
			logEvent("", logstore.Debug, "request history fetch: %v", err)
		}
	case "modelStatus":
		statuses, err := history.ParseModelStatuses(event.Data)
		if err != nil {
			return
		}
		at := time.Now()
		for _, status := range statuses {
			s.addTransition(history.Transition{RunID: runID, At: at, ID: status.ID, Name: status.Name, State: status.State})
		}
	}
}

// addActivity stores a row once per (run, id) and reports whether it was new.
func (s *HistoryService) addActivity(runID string, activity history.Activity) bool {
	// The label comes only from Packstring's own gateway log, never from
	// request metadata a client could set.
	activity.ClientLabel = ""
	if s.keyLabel != nil {
		activity.ClientLabel = s.keyLabel(activity.Src, activity.Timestamp)
	}
	activity.Metadata = nil // not stored
	key := history.ActivityKey(runID, activity.ID)
	s.mu.Lock()
	if _, exists := s.records[key]; exists {
		s.mu.Unlock()
		return false
	}
	s.records[key] = activity
	s.mu.Unlock()
	if err := s.store.Append(history.Line{Kind: "activity", Key: key, RunID: runID, Activity: &activity}); err != nil {
		logEvent(activity.Model, logstore.Warn, "request history write failed: %v", err)
	}
	return true
}

func (s *HistoryService) addTransition(transition history.Transition) {
	stateKey := transition.RunID + "\x00" + transition.ID
	s.mu.Lock()
	if s.lastStates[stateKey] == transition.State {
		s.mu.Unlock()
		return
	}
	s.lastStates[stateKey] = transition.State
	s.transitions = append(s.transitions, transition)
	s.mu.Unlock()
	if err := s.store.Append(history.Line{Kind: "transition", RunID: transition.RunID, Transition: &transition}); err != nil {
		logEvent(transition.ID, logstore.Warn, "request history transition write failed: %v", err)
	}
}

func (s *HistoryService) loadSpans() []historyLoadSpan {
	s.mu.Lock()
	transitions := append([]history.Transition(nil), s.transitions...)
	s.mu.Unlock()
	sort.SliceStable(transitions, func(i, j int) bool { return transitions[i].At.Before(transitions[j].At) })
	active := map[string]history.Transition{}
	var spans []historyLoadSpan
	for _, transition := range transitions {
		key := transition.RunID + "\x00" + transition.ID
		switch transition.State {
		case "starting":
			active[key] = transition
		case "ready":
			if start, ok := active[key]; ok && !transition.At.Before(start.At) {
				spans = append(spans, historyLoadSpan{RunID: transition.RunID, Model: transition.ID, Name: firstNonEmpty(transition.Name, start.Name), StartedAt: start.At, ReadyAt: transition.At})
				delete(active, key)
			}
		case "stopped", "failed":
			delete(active, key)
		}
	}
	return spans
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func linkLoad(a history.Activity, spans []historyLoadSpan, runID string) *HistoryLoad {
	if a.Timestamp.IsZero() {
		return nil
	}
	// The timestamp is when the request finished (checked against a live
	// request: it matched completion, not arrival), rounded down to the
	// second, so allow a second past it.
	end := a.Timestamp.Add(time.Second)
	start := a.Timestamp.Add(-time.Duration(a.DurationMS * float64(time.Millisecond)))
	var best *historyLoadSpan
	for i := range spans {
		span := &spans[i]
		// Loading commonly starts just after the request arrives, so only the
		// ready transition must fall inside the request interval.
		if span.RunID != runID || span.Model != a.Model || span.StartedAt.After(end) || span.ReadyAt.Before(start) || span.ReadyAt.After(end) {
			continue
		}
		if best == nil || span.ReadyAt.After(best.ReadyAt) {
			best = span
		}
	}
	if best == nil {
		return nil
	}
	return &HistoryLoad{Model: best.Model, Name: best.Name, StartedAt: best.StartedAt, ReadyAt: best.ReadyAt, DurationMS: best.ReadyAt.Sub(best.StartedAt).Seconds() * 1000}
}

func makeHistoryRecord(key, runID string, activity history.Activity, spans []historyLoadSpan) HistoryRecord {
	client := activity.Src
	if activity.ClientLabel != "" {
		client += " · " + activity.ClientLabel
	}
	return HistoryRecord{Key: key, RunID: runID, ID: activity.ID, Timestamp: activity.Timestamp, Src: activity.Src, Client: client, ClientLabel: activity.ClientLabel, Model: activity.Model, Task: activity.Task, Route: activity.Route, RequestPath: activity.RequestPath, Status: activity.ResponseStatus, DurationMS: activity.DurationMS, Tokens: HistoryTokens{CacheTokens: activity.Tokens.CacheTokens, DraftTokens: activity.Tokens.DraftTokens, DraftAccTokens: activity.Tokens.DraftAccTokens, InputTokens: activity.Tokens.InputTokens, OutputTokens: activity.Tokens.OutputTokens, ReasoningTokens: activity.Tokens.ReasoningTokens, PromptPerSecond: activity.Tokens.PromptPerSecond, TokensPerSecond: activity.Tokens.TokensPerSecond}, CaptureID: activity.CaptureID, HasCapture: activity.HasCapture, CausedLoad: linkLoad(activity, spans, runID)}
}

func (s *HistoryService) Get(filter HistoryFilter) HistoryPage {
	s.mu.Lock()
	items := make(map[string]history.Activity, len(s.records))
	for key, item := range s.records {
		items[key] = item
	}
	s.mu.Unlock()
	spans := s.loadSpans()
	var records []HistoryRecord
	models, clients, statuses := map[string]bool{}, map[string]bool{}, map[int]bool{}
	for key, activity := range items {
		record := makeHistoryRecord(key, runIDFromKey(key), activity, spans)
		models[record.Model], clients[record.Client] = true, true
		statuses[record.Status] = true
		if filter.Model != "" && record.Model != filter.Model || filter.Client != "" && record.Client != filter.Client || filter.Status != "" && strconv.Itoa(record.Status) != filter.Status || !filter.From.IsZero() && record.Timestamp.Before(filter.From) || !filter.To.IsZero() && record.Timestamp.After(filter.To) {
			continue
		}
		records = append(records, record)
	}
	modelList, clientList := sortedKeys(models), sortedKeys(clients)
	statusList := make([]int, 0, len(statuses))
	for status := range statuses {
		statusList = append(statusList, status)
	}
	sort.Ints(statusList)
	sort.SliceStable(records, func(i, j int) bool {
		if filter.Sort == "duration" && records[i].DurationMS != records[j].DurationMS {
			return records[i].DurationMS > records[j].DurationMS
		}
		return records[i].Timestamp.After(records[j].Timestamp)
	})
	page := HistoryPage{Total: len(records), Models: modelList, Clients: clientList, Statuses: statusList}
	if filter.Limit <= 0 || filter.Limit > len(records) {
		filter.Limit = len(records)
	}
	page.Records = records[:filter.Limit]
	return page
}

// BodiesEnabled reports the sensitive-data display setting without exposing
// any capture contents.
func (s *HistoryService) BodiesEnabled() bool {
	return s.settings != nil && s.settings.get().ShowHistoryBodies
}

// SetBodiesEnabled changes only the local history preference; it does not
// restart llama-swap or write its config.
func (s *HistoryService) SetBodiesEnabled(enabled bool) error {
	if s.settings == nil {
		return errors.New("settings are unavailable")
	}
	_, err := s.settings.update(func(set *Settings) { set.ShowHistoryBodies = enabled })
	return err
}

func runIDFromKey(key string) string {
	if i := strings.LastIndexByte(key, ':'); i >= 0 {
		return key[:i]
	}
	return key
}

func sortedKeys(values map[string]bool) []string {
	out := make([]string, 0, len(values))
	for value := range values {
		if value != "" {
			out = append(out, value)
		}
	}
	sort.Strings(out)
	return out
}

func (s *HistoryService) Models() []string {
	page := s.Get(HistoryFilter{Limit: 0})
	return page.Models
}

func (s *HistoryService) Clients() []string {
	page := s.Get(HistoryFilter{Limit: 0})
	return page.Clients
}

// GetCapture fetches a body only when the user has explicitly enabled it.
// The raw response is returned directly and is never passed to Store.
func (s *HistoryService) GetCapture(captureID string) (string, error) {
	if s.settings == nil || !s.settings.get().ShowHistoryBodies {
		return "", errors.New("request bodies are disabled in Settings")
	}
	if captureID == "" {
		return "", errors.New("capture is not available")
	}
	info := s.sup.Info()
	if info.State != supervisor.Starting && info.State != supervisor.Running {
		return "", errors.New("llama-swap is not running")
	}
	endpoint := info.URL + "/api/captures/" + url.PathEscape(captureID)
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, endpoint, nil)
	if err != nil {
		return "", err
	}
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("capture returned %s", resp.Status)
	}
	var raw json.RawMessage
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		return "", err
	}
	return string(raw), nil
}

// SaveCapture is the only path that writes a capture to disk, and it always
// asks the user for the destination first.
func (s *HistoryService) SaveCapture(captureID string) (string, error) {
	raw, err := s.GetCapture(captureID)
	if err != nil {
		return "", err
	}
	path, err := application.Get().Dialog.SaveFile().
		SetMessage("Choose where to save this request capture").
		SetFilename("packstring-capture.json").
		AddFilter("JSON", "*.json").PromptForSingleSelection()
	if err != nil || path == "" {
		return "", err
	}
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		return "", err
	}
	return path, nil
}
