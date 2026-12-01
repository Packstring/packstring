package main

import (
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"sync"
	"time"

	"github.com/packstring/packstring/internal/companion"
	"github.com/packstring/packstring/internal/metrics"
	"github.com/packstring/packstring/internal/perf"
	"github.com/packstring/packstring/internal/supervisor"
	"github.com/packstring/packstring/internal/swapclient"
)

const (
	perfWindowSize = 15 * time.Minute
	perfMaxRecords = 500
)

// PerfRequest is one completed request, with rates calculated from the
// llama-server timing lines.
type PerfRequest struct {
	Slot                      int       `json:"slot"`
	Task                      int       `json:"task"`
	PromptTokens              int       `json:"promptTokens"`
	PromptMS                  float64   `json:"promptMs"`
	PromptTokensPerSecond     float64   `json:"promptTokensPerSecond"`
	GeneratedTokens           int       `json:"generatedTokens"`
	GenerationMS              float64   `json:"generationMs"`
	GenerationTokensPerSecond float64   `json:"generationTokensPerSecond"`
	PromptProcessingMS        float64   `json:"promptProcessingMs"`
	ArrivedAt                 time.Time `json:"arrivedAt"`
}

// PerfWindow contains request rates for a fixed recent period.
type PerfWindow struct {
	Requests                         int     `json:"requests"`
	RequestsPerMinute                float64 `json:"requestsPerMinute"`
	PromptAverageTokensPerSecond     float64 `json:"promptAverageTokensPerSecond"`
	PromptP50TokensPerSecond         float64 `json:"promptP50TokensPerSecond"`
	PromptP95TokensPerSecond         float64 `json:"promptP95TokensPerSecond"`
	GenerationAverageTokensPerSecond float64 `json:"generationAverageTokensPerSecond"`
	GenerationP50TokensPerSecond     float64 `json:"generationP50TokensPerSecond"`
	GenerationP95TokensPerSecond     float64 `json:"generationP95TokensPerSecond"`
	PromptProcessingAverageMS        float64 `json:"promptProcessingAverageMs"`
	// Running is how many of Requests are still generating. They count at
	// their generation speed so far; prompt figures come only from finished
	// requests (llama-server reports prompt time when a request ends).
	Running int `json:"running"`
}

// PerfPoint is a request-sized point for the two sparklines.
type PerfPoint struct {
	At                        time.Time `json:"at"`
	PromptTokensPerSecond     float64   `json:"promptTokensPerSecond"`
	GenerationTokensPerSecond float64   `json:"generationTokensPerSecond"`
}

// PerfModel is the live and recent view for one running model.
type PerfModel struct {
	ID             string       `json:"id"`
	Name           string       `json:"name"`
	LastRequest    *PerfRequest `json:"lastRequest"`
	OneMinute      PerfWindow   `json:"oneMinute"`
	FifteenMinutes PerfWindow   `json:"fifteenMinutes"`
	BusySlots      int          `json:"busySlots"`
	TotalSlots     int          `json:"totalSlots"`
	SlotsKnown     bool         `json:"slotsKnown"`
	Series         []PerfPoint  `json:"series"`
	Live           []PerfLive   `json:"live"`  // requests generating right now
	State          string       `json:"state"` // llama-swap's: "starting" while loading, "ready", "stopping", …
}

// PerfLive is a request still generating, from llama-server's progress line
// (printed about every 3 seconds).
type PerfLive struct {
	Slot                   int     `json:"slot"`
	Task                   int     `json:"task"`
	Generated              int     `json:"generated"`
	TokensPerSecond        float64 `json:"tokensPerSecond"`        // last 3 seconds
	AverageTokensPerSecond float64 `json:"averageTokensPerSecond"` // since it started generating
}

// perfLiveMaxAge drops progress that has stopped arriving (cancelled or
// crashed requests): lines come every ~3 s and the page polls every 2 s.
const perfLiveMaxAge = 7 * time.Second

// PerfView is returned by the Performance page's polling call.
type PerfView struct {
	Models []PerfModel `json:"models"`
	// LlamaSwapGPUs contains optional v278 GPU-only gauges. They remain
	// separate from Packstring's own adapter samples because a stable PCI/UUID
	// label is not available from every Windows adapter provider.
	LlamaSwapGPUs []metrics.GPU `json:"llamaSwapGPUs,omitempty"`
	Error         string        `json:"error"`
	// Now is when this view was made. The charts measure "minutes ago" from
	// it, so they agree with the request times whatever the page's clock says.
	Now time.Time `json:"now"`
}

type PerfService struct {
	sup *SupervisorService

	mu      sync.Mutex
	records map[string][]perf.Record
	parsers map[string]*perf.Parser
	now     func() time.Time
}

func NewPerfService(sup *SupervisorService) *PerfService {
	return &PerfService{sup: sup, records: map[string][]perf.Record{}, parsers: map[string]*perf.Parser{}, now: time.Now}
}

// acceptLogLine consumes the existing model log stream. llama-swap's own
// activity API could replace this log parsing in the future.
func (s *PerfService) acceptLogLine(model, line string, at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	parser := s.parsers[model]
	if parser == nil {
		parser = perf.NewParser()
		s.parsers[model] = parser
	}
	record, ok := parser.Add(model, line, at)
	if !ok {
		return
	}
	s.records[model] = append(s.records[model], record)
	s.trimLocked(model)
}

func (s *PerfService) trimLocked(model string) {
	rows := s.records[model]
	cut := s.now().Add(-perfWindowSize)
	rows = slicesDeleteBefore(rows, cut)
	if over := len(rows) - perfMaxRecords; over > 0 {
		clear(rows[:over]) // don't keep dropped records' strings alive
		rows = rows[over:]
	}
	s.records[model] = rows
}

// Get returns recent timings and current slot occupancy. Waiting requests are
// not exposed by llama-server, so this view intentionally does not invent a
// queue length.
func (s *PerfService) Get() PerfView {
	now := s.now()
	models, err := s.running()
	s.mu.Lock()
	byID := make(map[string][]perf.Record, len(s.records))
	for id, rows := range s.records {
		byID[id] = append([]perf.Record(nil), rows...)
	}
	liveByID := map[string][]PerfLive{}
	for id, parser := range s.parsers {
		for _, p := range parser.Live(now, perfLiveMaxAge) {
			liveByID[id] = append(liveByID[id], PerfLive{Slot: p.Slot, Task: p.Task, Generated: p.Generated, TokensPerSecond: p.TokensPerSecond, AverageTokensPerSecond: p.AverageTokensPerSecond})
		}
	}
	s.mu.Unlock()
	if err != nil {
		for id := range byID {
			models = append(models, runningPerfModel{ID: id, Name: id})
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var llamaSwapGPUs []metrics.GPU
	metricInfo := s.sup.Info()
	if metricInfo.State == supervisor.Running && metricInfo.URL != "" && companion.Supports(metricInfo.Version, companion.MetricsVersion) {
		if raw, metricErr := swapclient.NewClient(metricInfo.URL, nil).Metrics(ctx); metricErr == nil {
			if parsed, parseErr := metrics.Parse(raw); parseErr == nil {
				llamaSwapGPUs = metrics.ByGPU(parsed)
			}
		}
	}
	seen := map[string]bool{}
	out := PerfView{Now: now}
	var wg sync.WaitGroup
	for _, model := range models {
		if seen[model.ID] {
			continue
		}
		seen[model.ID] = true
		rows := byID[model.ID]
		item := PerfModel{ID: model.ID, Name: model.Name, State: model.State, BusySlots: -1, TotalSlots: -1, Series: series(rows, now)}
		item.Live = liveByID[model.ID]
		sort.Slice(item.Live, func(i, j int) bool { return item.Live[i].Slot < item.Live[j].Slot })
		item.LastRequest = lastRequest(rows)
		item.OneMinute = window(rows, item.Live, now, time.Minute)
		item.FifteenMinutes = window(rows, item.Live, now, perfWindowSize)
		out.Models = append(out.Models, item)
	}
	out.LlamaSwapGPUs = llamaSwapGPUs
	// Ask each ready model for its slots at once, so one slow model doesn't
	// add its wait to everyone else's. Each goroutine writes only its own item.
	for i := range out.Models {
		proxy, state := "", ""
		for _, model := range models {
			if model.ID == out.Models[i].ID {
				proxy, state = model.Proxy, model.State
				break
			}
		}
		if proxy == "" || state != "ready" {
			continue
		}
		wg.Add(1)
		go func(item *PerfModel, proxy string) {
			defer wg.Done()
			item.BusySlots, item.TotalSlots, item.SlotsKnown = slotsInfo(ctx, proxy)
		}(&out.Models[i], proxy)
	}
	wg.Wait()
	if err != nil {
		out.Error = err.Error()
	}
	sort.Slice(out.Models, func(i, j int) bool { return out.Models[i].ID < out.Models[j].ID })
	return out
}

type runningPerfModel struct {
	ID    string `json:"model"`
	Name  string `json:"name"`
	State string `json:"state"`
	Proxy string `json:"proxy"`
}

func (s *PerfService) running() ([]runningPerfModel, error) {
	info := s.sup.Info()
	if info.State != supervisor.Running {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, info.URL+"/running", nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, &httpError{status: resp.Status}
	}
	var body struct {
		Running []runningPerfModel `json:"running"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, err
	}
	return body.Running, nil
}

type httpError struct{ status string }

func (e *httpError) Error() string { return "llama-swap /running: " + e.status }

func slicesDeleteBefore(rows []perf.Record, cut time.Time) []perf.Record {
	first := 0
	for first < len(rows) && rows[first].ArrivedAt.Before(cut) {
		first++
	}
	clear(rows[:first]) // don't keep dropped records' strings alive
	return rows[first:]
}

func rate(tokens int, milliseconds float64) float64 {
	if tokens <= 0 || milliseconds <= 0 {
		return 0
	}
	return float64(tokens) * 1000 / milliseconds
}

func requestView(r perf.Record) PerfRequest {
	return PerfRequest{
		Slot: r.Slot, Task: r.Task, PromptTokens: r.PromptTokens, PromptMS: r.PromptMS,
		PromptTokensPerSecond: rate(r.PromptTokens, r.PromptMS), GeneratedTokens: r.GeneratedTokens,
		GenerationMS: r.GenerationMS, GenerationTokensPerSecond: rate(r.GeneratedTokens, r.GenerationMS),
		PromptProcessingMS: r.PromptMS, ArrivedAt: r.ArrivedAt,
	}
}

func lastRequest(rows []perf.Record) *PerfRequest {
	if len(rows) == 0 {
		return nil
	}
	last := rows[0]
	for _, r := range rows[1:] {
		if r.ArrivedAt.After(last.ArrivedAt) {
			last = r
		}
	}
	out := requestView(last)
	return &out
}

// window summarises finished requests in the period plus the ones still
// generating, so a long request shows up before it ends.
func window(rows []perf.Record, live []PerfLive, now time.Time, duration time.Duration) PerfWindow {
	cut := now.Add(-duration)
	var prompt, generation, processing []float64
	count := 0
	for _, r := range rows {
		if r.ArrivedAt.Before(cut) || r.ArrivedAt.After(now) {
			continue
		}
		count++
		if v := rate(r.PromptTokens, r.PromptMS); v > 0 {
			prompt = append(prompt, v)
		}
		if v := rate(r.GeneratedTokens, r.GenerationMS); v > 0 {
			generation = append(generation, v)
		}
		if r.PromptMS > 0 {
			processing = append(processing, r.PromptMS)
		}
	}
	// Live entries are at most perfLiveMaxAge old, so always inside the window.
	for _, l := range live {
		count++
		if l.AverageTokensPerSecond > 0 {
			generation = append(generation, l.AverageTokensPerSecond)
		}
	}
	sort.Float64s(prompt)
	sort.Float64s(generation)
	sort.Float64s(processing)
	return PerfWindow{
		Requests: count, RequestsPerMinute: float64(count) / duration.Minutes(),
		PromptAverageTokensPerSecond: average(prompt), PromptP50TokensPerSecond: percentile(prompt, .50), PromptP95TokensPerSecond: percentile(prompt, .95),
		GenerationAverageTokensPerSecond: average(generation), GenerationP50TokensPerSecond: percentile(generation, .50), GenerationP95TokensPerSecond: percentile(generation, .95),
		PromptProcessingAverageMS: average(processing),
		Running:                   len(live),
	}
}

func average(values []float64) float64 {
	if len(values) == 0 {
		return 0
	}
	var total float64
	for _, v := range values {
		total += v
	}
	return total / float64(len(values))
}

func percentile(values []float64, p float64) float64 {
	if len(values) == 0 {
		return 0
	}
	index := int(float64(len(values))*p+.999999) - 1
	if index < 0 {
		index = 0
	}
	return values[index]
}

func series(rows []perf.Record, now time.Time) []PerfPoint {
	cut := now.Add(-perfWindowSize)
	out := make([]PerfPoint, 0, len(rows))
	for _, r := range rows {
		if r.ArrivedAt.Before(cut) || r.ArrivedAt.After(now) {
			continue
		}
		out = append(out, PerfPoint{At: r.ArrivedAt, PromptTokensPerSecond: rate(r.PromptTokens, r.PromptMS), GenerationTokensPerSecond: rate(r.GeneratedTokens, r.GenerationMS)})
	}
	return out
}
