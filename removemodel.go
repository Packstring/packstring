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

// PreviewRemove builds a config without writing it.
func (m *ModelsService) PreviewRemove(id string) (ConfigPreview, error) {
	d, err := m.loadConfig()
	if err != nil {
		return ConfigPreview{}, err
	}
	preview, err := previewRemoveText(d.Text, d.Hash, id)
	if errors.Is(err, configstore.ErrUnsafeEdit) {
		return ConfigPreview{}, fmt.Errorf("couldn't remove it safely (%v); delete %s in the Config tab", err, id)
	}
	if err != nil {
		return ConfigPreview{}, err
	}
	return preview, nil
}

// SaveRemove writes a previously reviewed removal. The model file stays on
// disk and the other running models are loaded again after the reload.
func (m *ModelsService) SaveRemove(id string, p ConfigPreview) RemoveResult {
	fail := func(msg string) RemoveResult {
		logEvent(id, logstore.Warn, "Couldn't remove %s: %s", id, msg)
		return RemoveResult{Error: msg}
	}
	prev := slices.DeleteFunc(m.lanes.RunningIDs(), func(x string) bool { return x == id })
	m.lanes.expectStop(id) // the reload stops it; that isn't a crash
	res, err := m.cfg.save(p.Text, p.BaseHash, false)
	switch {
	case err != nil:
		return fail(err.Error())
	case res.Conflict:
		return fail("config.yaml changed on disk meanwhile; try again")
	case !res.Saved:
		msg := "llama-swap rejected the change"
		if len(res.Problems) > 0 {
			msg += ": " + res.Problems[0].Message
		}
		return fail(msg)
	}
	logEvent(id, logstore.Info, "Removed %s from config.yaml (the previous version is in Config → History)", id)
	m.lanes.restoreAfterReload(prev, "")
	return RemoveResult{Removed: true}
}
