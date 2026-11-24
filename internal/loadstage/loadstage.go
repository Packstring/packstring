// Package loadstage recognises the broad phases llama-server prints while it
// loads a model. It deliberately depends only on log text and time.
package loadstage

import (
	"regexp"
	"strings"
	"time"
)

// Stage is one step in a llama-server load.
type Stage string

const (
	Starting          Stage = "starting"
	LoadingWeights    Stage = "loading-weights"
	AllocatingKVCache Stage = "allocating-kv-cache"
	WarmingUp         Stage = "warming-up"
	Ready             Stage = "ready"
)

const (
	stageNone = Stage("")
)

// "llama_server: initializing" is the first line current builds print at the
// default verbosity; the other forms are older builds.
var processStartRE = regexp.MustCompile(`(?i)llama_server:\s*initializing|(?:^|\s)(?:main|srv)\s*:\s*(?:build|version)\s*=|llama-server(?:\.exe)?\s+(?:version|starting)|starting\s+llama-server|main\s*:\s*starting\s+server`)

// Detect maps one llama-server line to a load stage. Empty means that the
// line does not identify a phase; wording differs between builds.
func Detect(line string) Stage {
	l := strings.ToLower(line)
	switch {
	case strings.Contains(l, "server is listening"),
		strings.Contains(l, "server is ready"),
		strings.Contains(l, "model loaded"):
		return Ready
	// At the default verbosity (-lv 3) current builds print the threadpool line
	// once weights and context are in place, just before the warm-up run.
	case strings.Contains(l, "warming up"), strings.Contains(l, "warmup"), strings.Contains(l, "warm-up"),
		strings.Contains(l, "threadpool init"):
		return WarmingUp
	// llama_context lines (only some models print one at -lv 3) mean the
	// weights are in and the context, with its KV cache, is being set up.
	case strings.Contains(l, "llama_kv_cache"), strings.Contains(l, "llama_context:"),
		(strings.Contains(l, "kv cache") && (strings.Contains(l, "alloc") || strings.Contains(l, "init") || strings.Contains(l, "size"))):
		return AllocatingKVCache
	case strings.Contains(l, "load_tensors"),
		strings.Contains(l, "loading tensors"),
		strings.Contains(l, "loading weights"),
		strings.Contains(l, "loading model"),
		strings.Contains(l, "offloading") && strings.Contains(l, "layer"),
		strings.Contains(l, "loaded ") && strings.Contains(l, " tensors"):
		return LoadingWeights
	case processStartRE.MatchString(line):
		return Starting
	default:
		return stageNone
	}
}

// Snapshot is the tracker state needed by the lane view.
type Snapshot struct {
	Stage          Stage
	StageStartedAt time.Time
	LoadStartedAt  time.Time
}

// Tracker keeps the furthest stage reached in one load attempt.
type Tracker struct {
	stage          Stage
	stageStartedAt time.Time
	loadStartedAt  time.Time
}

// New starts a tracker at the stage llama-swap reports before any log line
// has arrived.
func New(at time.Time) *Tracker {
	t := &Tracker{}
	t.Reset(at)
	return t
}

// Reset starts a new load attempt at starting.
func (t *Tracker) Reset(at time.Time) {
	if at.IsZero() {
		at = time.Now()
	}
	t.stage = Starting
	t.stageStartedAt = at
	t.loadStartedAt = at
}

// Observe advances the tracker when line identifies a later stage. A process
// start marker is a new attempt even if the previous one never reached ready.
func (t *Tracker) Observe(line string, at time.Time) {
	stage := Detect(line)
	if stage == stageNone {
		return
	}
	if at.IsZero() {
		at = time.Now()
	}
	if stage == Starting {
		t.Reset(at)
		return
	}
	if t.loadStartedAt.IsZero() {
		t.Reset(at)
	}
	if stageRank(stage) <= stageRank(t.stage) {
		return
	}
	t.stage = stage
	t.stageStartedAt = at
}

// Snapshot returns a copy safe for the caller to expose.
func (t *Tracker) Snapshot() Snapshot {
	if t == nil {
		return Snapshot{}
	}
	return Snapshot{Stage: t.stage, StageStartedAt: t.stageStartedAt, LoadStartedAt: t.loadStartedAt}
}

func stageRank(stage Stage) int {
	switch stage {
	case Starting:
		return 0
	case LoadingWeights:
		return 1
	case AllocatingKVCache:
		return 2
	case WarmingUp:
		return 3
	case Ready:
		return 4
	default:
		return -1
	}
}
