package main

import (
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/packstring/packstring/internal/configstore"
	"github.com/packstring/packstring/internal/diagnose"
	"github.com/packstring/packstring/internal/lanes"
	"github.com/packstring/packstring/internal/library"
	"github.com/packstring/packstring/internal/loadstage"
	"github.com/packstring/packstring/internal/logstore"
)

// streamSettle is how long to wait after a failure before reading the log:
// llama-server's last lines reach it through llama-swap's log stream a moment
// after llama-swap reports the failure.
const streamSettle = 1500 * time.Millisecond

// diagnoseFailure explains why id failed to load (or stopped) and records it
// for the lane card and the log. since is when the attempt started.
func (s *LanesService) diagnoseFailure(id string, since time.Time, loadErr string, crashed bool) {
	time.Sleep(streamSettle)
	in := diagnose.Input{Model: id, LoadError: loadErr, Crashed: crashed}
	if oplog != nil {
		es, _ := oplog.Query(logstore.Filter{
			Model:   id,
			Sources: []string{logstore.Upstream, logstore.Proxy},
			From:    since.Add(-2 * time.Second),
			Limit:   400,
		})
		for _, e := range es {
			in.Lines = append(in.Lines, e.Text)
		}
	}
	if exe, extra := s.buildOf(id); exe != "" {
		in.Framework = library.FrameworkOf(exe)
		in.MissingDLLs = library.Explain(library.MissingDLLs(exe, extra))
	}
	d := diagnose.Diagnose(in)

	s.mu.Lock()
	// Stale: the model is being loaded again, or has been ready since this
	// failure, so the diagnosis no longer describes it.
	if t, ok := s.ready[id]; s.loading[id] || (ok && !t.Before(since)) {
		s.mu.Unlock()
		return
	}
	s.diag[id] = d
	s.mu.Unlock()
	logEvent(id, logstore.Error, "Diagnosis for %s: %s", id, d.Title)
}

// buildOf returns the llama-server a model runs and the PATH folders its env
// adds (where a build's runtime DLLs may come from).
func (s *LanesService) buildOf(id string) (string, []string) {
	if s.sup == nil {
		return "", nil
	}
	info := s.sup.Info()
	b, err := os.ReadFile(info.Config)
	if err != nil {
		return "", nil
	}
	text := string(b)
	ms, err := configstore.Models(text)
	if err != nil {
		return "", nil
	}
	for _, m := range ms {
		if m.ID != id {
			continue
		}
		c := lanes.Parse(lanes.Expand(m.Cmd, m.ID, m.Macros, configstore.GlobalMacros(text)))
		if !c.LlamaServer {
			return "", nil
		}
		var extra []string
		for _, e := range library.ExpandEnv(m.Env) {
			// Windows env names ignore case: PATH, Path and path are one.
			if k, v, ok := strings.Cut(e, "="); ok && strings.EqualFold(k, "PATH") {
				extra = append(extra, filepath.SplitList(v)...)
			}
		}
		return c.Binary, extra
	}
	return "", nil
}

// checkExit decides whether a model that left the ready state crashed.
// llama-swap also stops models on its own (to make room for another, on its
// ttl, or on a config reload), so it only counts as a crash when the model
// printed a warning or error just before it went.
func (s *LanesService) checkExit(id string, readySince time.Time) {
	time.Sleep(streamSettle)
	// A reload or unload may be marked only after the stop was seen (the
	// config watcher and llama-swap both poll), so check again now.
	s.mu.Lock()
	t, planned := s.stopping[id]
	s.mu.Unlock()
	if planned && time.Since(t) < 2*time.Minute {
		return
	}
	if oplog == nil {
		return
	}
	recent, _ := oplog.Query(logstore.Filter{
		Model:    id,
		Sources:  []string{logstore.Upstream, logstore.Proxy},
		MinLevel: logstore.Warn,
		From:     time.Now().Add(-30 * time.Second),
		Limit:    50,
	})
	if !hasCrashSign(recent) {
		logEvent(id, logstore.Info, "%s stopped (llama-swap unloaded it)", id)
		return
	}
	logEvent(id, logstore.Error, "%s stopped unexpectedly", id)
	s.diagnoseFailure(id, maxTime(readySince, time.Now().Add(-5*time.Minute)), "", true)
}

// hasCrashSign: an error from the model or llama-swap, or a llama-swap
// warning about it. llama-server's own warnings don't count: it prints
// several at every start-up (no API key, flash attention on CPU...).
func hasCrashSign(es []logstore.Entry) bool {
	for _, e := range es {
		if e.Level == logstore.Error || (e.Source == logstore.Proxy && e.Level == logstore.Warn) {
			return true
		}
	}
	return false
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// expectStop marks models Packstring itself is about to stop (unload, or a
// config reload), so their stopping isn't mistaken for a crash.
func (s *LanesService) expectStop(ids ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range ids {
		s.stopping[id] = time.Now()
	}
}

// watchExits notices models that were ready and have gone without
// Packstring stopping them, and diagnoses each. It runs on every Get (the
// lanes page polls), so a crash is caught the next time anyone looks.
// Call with s.mu held; state is llama-swap's model states (nil = unknown).
func (s *LanesService) watchExits(state map[string]string) {
	if state == nil {
		clear(s.ready) // llama-swap is down or restarting: start over
		clear(s.stages)
		return
	}
	now := time.Now()
	for id, seen := range s.ready {
		if state[id] == "ready" {
			continue
		}
		delete(s.ready, id)
		if t, ok := s.stopping[id]; ok && now.Sub(t) < 2*time.Minute {
			continue // we stopped it
		}
		if state[id] == "starting" || s.loading[id] {
			continue // being restarted
		}
		go s.checkExit(id, seen)
	}
	for id, st := range state {
		if st == "ready" {
			delete(s.stages, id)
			if _, ok := s.ready[id]; !ok {
				s.ready[id] = now
				delete(s.diag, id)     // it works now
				delete(s.stopping, id) // a new run: an earlier unload doesn't cover it
				go s.calibrateWhenReady(id, now)
			}
		} else if st == "starting" {
			if s.loadErr[id] == "" {
				if s.stages == nil {
					s.stages = map[string]*loadstage.Tracker{}
				}
				if s.stages[id] == nil {
					s.stages[id] = loadstage.New(now)
				}
			}
		} else {
			delete(s.stages, id)
		}
	}
	for id, t := range s.stopping {
		if now.Sub(t) > 2*time.Minute {
			delete(s.stopping, id)
		}
	}
}
