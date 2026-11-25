package main

import (
	"errors"
	"testing"
)

func TestPermanentSizeError(t *testing.T) {
	for msg, want := range map[string]bool{
		// Real errors seen on 2026-11-25.
		"read tensor info 0: GGMLType(143): This quantized type is currently unsupported": true,
		"gated: add a Hugging Face token to size it exactly":                              true,
		"context deadline exceeded":                                                       false,
		"unexpected status 429 Too Many Requests":                                         false,
	} {
		if got := permanentSizeError(errors.New(msg)); got != want {
			t.Errorf("permanentSizeError(%q) = %v, want %v", msg, got, want)
		}
	}
	if permanentSizeError(nil) {
		t.Error("nil error counted as permanent")
	}
}
