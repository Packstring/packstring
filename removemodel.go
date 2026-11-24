package main

import (
	"errors"
	"fmt"
	"slices"

	"github.com/packstring/packstring/internal/configstore"
	"github.com/packstring/packstring/internal/logstore"
)

// RemoveResult is what Remove did.
type RemoveResult struct {
	Removed bool   `json:"removed"`
	Error   string `json:"error"`
}

// Remove takes a model out of config.yaml (and out of any group's members).
// Its file stays on disk. The previous config is kept as a backup, so it can
// be restored from Config → History. llama-swap stops every model when it
// reloads the file; the others that were running are loaded again, the
// removed one isn't.
func (m *ModelsService) Remove(id string) RemoveResult {
	fail := func(f string, a ...any) RemoveResult {
		msg := fmt.Sprintf(f, a...)
		logEvent(id, logstore.Warn, "Couldn't remove %s: %s", id, msg)
		return RemoveResult{Error: msg}
	}
	d, err := m.loadConfig()
	if err != nil {
		return fail("%v", err)
	}
	text, err := configstore.RemoveModel(d.Text, id)
	if errors.Is(err, configstore.ErrUnsafeEdit) {
		return fail("couldn't remove it safely (%v); delete %s in the Config tab", err, id)
	}
	if err != nil {
		return fail("%v", err)
	}
	prev := slices.DeleteFunc(m.lanes.RunningIDs(), func(x string) bool { return x == id })
	m.lanes.expectStop(id) // the reload stops it; that isn't a crash
	res, err := m.cfg.save(text, d.Hash, false)
	switch {
	case err != nil:
		return fail("%v", err)
	case res.Conflict:
		return fail("config.yaml changed on disk meanwhile; try again")
	case !res.Saved:
		msg := "llama-swap rejected the change"
		if len(res.Problems) > 0 {
			msg += ": " + res.Problems[0].Message
		}
		return fail("%s", msg)
	}
	logEvent(id, logstore.Info, "Removed %s from config.yaml (the previous version is in Config → History)", id)
	m.lanes.RestoreAfterReload(prev, "")
	return RemoveResult{Removed: true}
}
