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

// Parser joins the two timing lines belonging to one request.
type Parser struct {
	pending map[key]Record
}

const pendingWindow = 15 * time.Minute

// NewParser creates a parser for one model log stream.
func NewParser() *Parser { return &Parser{pending: map[key]Record{}} }

// Add consumes a line and returns a request when its generation timing is
// observed. A generation line is enough to emit a record if prompt timing was
// omitted by the server.
func (p *Parser) Add(model, line string, arrivedAt time.Time) (Record, bool) {
	parsed, ok := ParseLine(line, model, arrivedAt)
	if !ok {
		return Record{}, false
	}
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
	return r, true
}
