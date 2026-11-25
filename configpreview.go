package main

import (
	"strings"

	"github.com/packstring/packstring/internal/configstore"
)

// ConfigPreview is the exact text and file version a UI save is based on.
// Keeping both here makes a reviewed diff safe from a second rewrite.
type ConfigPreview struct {
	Current  string   `json:"current"`
	Text     string   `json:"text"`
	BaseHash string   `json:"baseHash"`
	ID       string   `json:"id,omitempty"`
	Notes    []string `json:"notes"`
	Warnings []string `json:"warnings"`
}

func normalizeConfigText(text string) string {
	if text != "" && !strings.HasSuffix(text, "\n") {
		if strings.Contains(text, "\r\n") {
			return text + "\r\n"
		}
		return text + "\n"
	}
	return text
}

func previewAddText(current, baseHash string, model configstore.NewModel, pools map[string]int) (ConfigPreview, error) {
	text, err := configstore.AddModel(current, model, pools)
	if err != nil {
		return ConfigPreview{}, err
	}
	return ConfigPreview{Current: current, Text: normalizeConfigText(text), BaseHash: baseHash, ID: model.ID}, nil
}

func previewRemoveText(current, baseHash, id string) (ConfigPreview, error) {
	text, err := configstore.RemoveModel(current, id)
	if err != nil {
		return ConfigPreview{}, err
	}
	return ConfigPreview{Current: current, Text: normalizeConfigText(text), BaseHash: baseHash, ID: id}, nil
}
