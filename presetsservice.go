package main

import (
	"fmt"
	"log"
	"path/filepath"
	"strings"

	"github.com/packstring/packstring/internal/presets"
)

// PresetsService exposes reusable llama-server settings. Built-ins are always
// returned even when a user's presets file is missing or damaged.
type PresetsService struct {
	store *presets.Store
}

func NewPresetsService(st *settingsStore) *PresetsService {
	path := filepath.Join(filepath.Dir(st.path), "presets.json")
	s := presets.NewStore(path)
	if err := s.Load(); err != nil {
		log.Printf("presets: %v (using built-ins)", err)
	}
	return &PresetsService{store: s}
}

// List returns built-ins followed by the user's presets.
func (s *PresetsService) List() []presets.Preset { return s.store.List() }

// ListForModel includes general presets and settings saved for this model
// file, but doesn't leak another model's scoped settings into the picker.
func (s *PresetsService) ListForModel(modelPath string) []presets.Preset {
	return s.store.ListForModel(modelPath)
}

// Save creates or updates a user preset. Built-ins cannot be overwritten.
func (s *PresetsService) Save(p presets.Preset) error { return s.store.Save(p) }

// Delete removes a user preset.
func (s *PresetsService) Delete(name string) error { return s.store.Delete(name) }

// Rename changes a user preset's name.
func (s *PresetsService) Rename(oldName, newName string) error {
	return s.store.Rename(oldName, newName)
}

// Apply overlays a named preset on a llama-server command line.
func (s *PresetsService) Apply(cmd string, presetName string) (string, error) {
	p, ok := s.find(presetName)
	if !ok {
		return "", fmt.Errorf("preset %q not found", presetName)
	}
	return presets.Apply(cmd, p)
}

// FormFlags are the options the Add model form sets itself; its fields show
// the preset's values when one is picked, then win over the preset.
var FormFlags = []string{"--ctx-size", "--cache-type-k", "--cache-type-v", "--flash-attn"}

// applyBeneathForm overlays a preset on a command built from the Add model
// form, leaving the form's own settings as the user set them.
func (s *PresetsService) applyBeneathForm(cmd, presetName string) (string, error) {
	p, ok := s.find(presetName)
	if !ok {
		return "", fmt.Errorf("preset %q not found", presetName)
	}
	return presets.Apply(cmd, presets.Without(p, FormFlags...))
}

// FromCommand extracts the options Packstring can safely reuse from cmd.
func (s *PresetsService) FromCommand(cmd string) presets.Preset {
	return presets.FromCommand(cmd)
}

func (s *PresetsService) find(name string) (presets.Preset, bool) {
	for _, p := range s.store.List() {
		if strings.EqualFold(p.Name, strings.TrimSpace(name)) {
			return p, true
		}
	}
	return presets.Preset{}, false
}
