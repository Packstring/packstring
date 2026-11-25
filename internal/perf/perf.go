// Package perf parses the timing records llama-server prints when a request
// finishes. It deliberately has no log or HTTP dependencies so the parser can
// be tested with captured lines.
package perf

import (
	"regexp"
	"strconv"
	"time"
)

// Kind identifies which half of a request a timing line contains.
type Kind string

const (
	Prompt     Kind = "prompt"
	Generation Kind = "generation"
)

// Line is the parsed part of one print_timing line. The caller combines the
// prompt and generation lines with the same model, slot, and task.
type Line struct {
	Model        string
	Slot         int
	Task         int
	Kind         Kind
	Tokens       int
	Milliseconds float64
	ArrivedAt    time.Time
}

// Record is a completed request assembled from its prompt and generation
// timing lines. A zero token count means llama-server did not report that half.
type Record struct {
	Model           string
	Slot            int
	Task            int
	PromptTokens    int
	PromptMS        float64
	GeneratedTokens int
	GenerationMS    float64
	ArrivedAt       time.Time
}

// The "m.ss.mmm.uuu I " prefix is optional: llama-server prints it with its
// default log timestamps, but builds or options without them give the bare
// "slot print_timing: ..." line.
var timingRE = regexp.MustCompile(`(?i)^\s*(?:[0-9]+\.[0-9]{2}\.[0-9]{3}\.[0-9]{3}\s+)?(?:[A-Z]\s+)?slot\s+print_timing\s*:\s*id\s*(-?[0-9]+)\s*\|\s*task\s*(-?[0-9]+)\s*\|\s*(prompt\s+eval\s+time|eval\s+time)\s*=\s*([0-9]+(?:\.[0-9]+)?)\s*ms\s*/\s*([0-9]+)\s*tokens`)

// ParseLine parses one llama-server timing line. Unrelated or malformed lines
// return false; spacing between the fields is intentionally not significant.
func ParseLine(line, model string, arrivedAt time.Time) (Line, bool) {
	m := timingRE.FindStringSubmatch(line)
	if m == nil {
		return Line{}, false
	}
	slot, errSlot := strconv.Atoi(m[1])
	task, errTask := strconv.Atoi(m[2])
	ms, errMS := strconv.ParseFloat(m[4], 64)
	tokens, errTokens := strconv.Atoi(m[5])
	if errSlot != nil || errTask != nil || errMS != nil || errTokens != nil {
		return Line{}, false
	}
	kind := Generation
	if m[3][0] == 'p' || m[3][0] == 'P' {
		kind = Prompt
	}
	return Line{Model: model, Slot: slot, Task: task, Kind: kind, Tokens: tokens, Milliseconds: ms, ArrivedAt: arrivedAt}, true
}

type key struct {
	model string
	slot  int
	task  int
}

// Progress is a request still generating. llama-server prints a progress
// line about every 3 seconds while it generates:
//
//	slot print_timing: id  0 | task 571 | n_gen =   2653, tg =  44.00 t/s, tg_3s =  44.11 t/s
//
// tg is the average so far and tg_3s the speed over the last 3 seconds.
type Progress struct {
	Model                  string
	Slot                   int
	Task                   int
	Generated              int
	TokensPerSecond        float64 // over the last 3 seconds
	AverageTokensPerSecond float64 // since generation started
	SeenAt                 time.Time
}

// Anchored like timingRE, so the pattern inside other text (a prompt echoed
// in a log line) isn't mistaken for progress.
var progressRE = regexp.MustCompile(`(?i)^\s*(?:[0-9]+\.[0-9]{2}\.[0-9]{3}\.[0-9]{3}\s+)?(?:[A-Z]\s+)?slot\s+print_timing\s*:\s*id\s*(-?[0-9]+)\s*\|\s*task\s*(-?[0-9]+)\s*\|\s*n_gen\s*=\s*([0-9]+)\s*,\s*tg\s*=\s*([0-9]+(?:\.[0-9]+)?)\s*t/s\s*,\s*tg_3s\s*=\s*([0-9]+(?:\.[0-9]+)?)\s*t/s`)

// ParseProgress parses one llama-server generation progress line.
func ParseProgress(line, model string, seenAt time.Time) (Progress, bool) {
	m := progressRE.FindStringSubmatch(line)
	if m == nil {
		return Progress{}, false
	}
	slot, e1 := strconv.Atoi(m[1])
	task, e2 := strconv.Atoi(m[2])
	gen, e3 := strconv.Atoi(m[3])
	avg, e4 := strconv.ParseFloat(m[4], 64)
	now, e5 := strconv.ParseFloat(m[5], 64)
	if e1 != nil || e2 != nil || e3 != nil || e4 != nil || e5 != nil {
		return Progress{}, false
	}
	return Progress{Model: model, Slot: slot, Task: task, Generated: gen, TokensPerSecond: now, AverageTokensPerSecond: avg, SeenAt: seenAt}, true
}

// Parser joins the two timing lines belonging to one request, and keeps the
// latest progress of requests still generating.
type Parser struct {
	pending map[key]Record
	live    map[key]Progress
}

const pendingWindow = 15 * time.Minute

// NewParser creates a parser for one model log stream.
func NewParser() *Parser { return &Parser{pending: map[key]Record{}, live: map[key]Progress{}} }

// Live returns requests that printed progress within maxAge of now. A
// request that ends without a final timing line (cancelled, crashed) simply
// ages out.
func (p *Parser) Live(now time.Time, maxAge time.Duration) []Progress {
	var out []Progress
	for k, pr := range p.live {
		if now.Sub(pr.SeenAt) > maxAge {
			delete(p.live, k)
			continue
		}
		out = append(out, pr)
	}
	return out
}

// dropOtherTasks forgets live progress of earlier tasks on a slot: a slot
// runs one request at a time, so once another task reports on it, those
// ended (usually cancelled without a final timing line).
func (p *Parser) dropOtherTasks(slot, task int) {
	for k := range p.live {
		if k.slot == slot && k.task != task {
			delete(p.live, k)
		}
	}
}

// Add consumes a line and returns a request when its generation timing is
// observed. A generation line is enough to emit a record if prompt timing was
// omitted by the server. Progress lines update Live and return false.
func (p *Parser) Add(model, line string, arrivedAt time.Time) (Record, bool) {
	if p.live == nil {
		p.live = map[key]Progress{}
	}
	if pr, ok := ParseProgress(line, model, arrivedAt); ok {
		p.dropOtherTasks(pr.Slot, pr.Task)
		p.live[key{model: model, slot: pr.Slot, task: pr.Task}] = pr
		return Record{}, false
	}
	parsed, ok := ParseLine(line, model, arrivedAt)
	if !ok {
		return Record{}, false
	}
	p.dropOtherTasks(parsed.Slot, parsed.Task)
	if p.pending == nil {
		p.pending = map[key]Record{}
	}
	if !arrivedAt.IsZero() {
		cut := arrivedAt.Add(-pendingWindow)
		for k, pending := range p.pending {
			if pending.ArrivedAt.Before(cut) {
				delete(p.pending, k)
			}
		}
	}
	k := key{model: parsed.Model, slot: parsed.Slot, task: parsed.Task}
	r := p.pending[k]
	r.Model, r.Slot, r.Task, r.ArrivedAt = parsed.Model, parsed.Slot, parsed.Task, parsed.ArrivedAt
	if r.ArrivedAt.IsZero() {
		r.ArrivedAt = parsed.ArrivedAt
	}
	if parsed.Kind == Prompt {
		r.PromptTokens, r.PromptMS = parsed.Tokens, parsed.Milliseconds
		p.pending[k] = r
		return Record{}, false
	}
	r.GeneratedTokens, r.GenerationMS = parsed.Tokens, parsed.Milliseconds
	delete(p.pending, k)
	delete(p.live, k) // finished: no longer "now"
	return r, true
}
