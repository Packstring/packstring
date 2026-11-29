package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestSubcommandArgumentParsing(t *testing.T) {
	var out bytes.Buffer
	if err := run([]string{"version"}, strings.NewReader(""), &out); err != nil || strings.TrimSpace(out.String()) != agentVersion {
		t.Fatalf("version = %q, %v", out.String(), err)
	}
	if err := run([]string{"enroll", "--label", ""}, strings.NewReader(""), &out); err == nil {
		t.Fatal("empty enrollment label accepted")
	}
	if err := run([]string{"revoke"}, strings.NewReader(""), &out); err == nil {
		t.Fatal("missing revoke ID accepted")
	}
	if err := run([]string{"unknown"}, strings.NewReader(""), &out); err == nil {
		t.Fatal("unknown subcommand accepted")
	}
}
