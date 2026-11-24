package lanes

import (
	"errors"
	"sort"
	"strings"
)

// ErrMacroDevice means --device is set through a macro, so Packstring can't
// change it without changing what the macro means for other models.
var ErrMacroDevice = errors.New("--device comes from a macro; change it in the Config tab")

type span struct{ start, end int } // byte offsets of one argument in the raw cmd

// spans splits cmd like Split does, but returns where each argument is,
// so edits can keep the user's line breaks, comments and spacing.
func spans(cmd string) []span {
	var out []span
	inComment := false
	lineStart := true
	start := -1
	var quote byte
	for i := 0; i < len(cmd); i++ {
		c := cmd[i]
		if c == '\n' {
			if quote == 0 && start >= 0 {
				out = append(out, span{start, i})
				start = -1
			}
			inComment, lineStart = false, true
			continue
		}
		if inComment {
			continue
		}
		if lineStart && (c == ' ' || c == '\t' || c == '\r') {
			continue
		}
		if lineStart && c == '#' {
			inComment = true
			continue
		}
		lineStart = false
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
			if start < 0 {
				start = i
			}
		case c == ' ' || c == '\t' || c == '\r':
			if start >= 0 {
				out = append(out, span{start, i})
				start = -1
			}
		default:
			if start < 0 {
				start = i
			}
		}
	}
	if start >= 0 {
		out = append(out, span{start, len(cmd)})
	}
	return out
}

func unquote(s string) string {
	if len(s) >= 2 && (s[0] == '"' || s[0] == '\'') && s[len(s)-1] == s[0] {
		return s[1 : len(s)-1]
	}
	return s
}

func quoteIfNeeded(s string) string {
	if strings.ContainsAny(s, " \t") {
		return `"` + s + `"`
	}
	return s
}

// splitFlags are dropped when a model moves onto a single GPU.
var splitFlags = map[string]bool{
	"-sm": true, "--split-mode": true, "-ts": true, "--tensor-split": true, "-mg": true, "--main-gpu": true,
}

// Retarget rewrites a raw (unexpanded) llama-server cmd to run on one
// device: --device becomes dev (added after the binary if missing), split
// flags are removed, and with newBinary != "" the binary is replaced.
func Retarget(raw, dev, newBinary string) (string, error) {
	sp := spans(raw)
	if len(sp) == 0 {
		return "", errors.New("empty cmd")
	}
	type edit struct {
		start, end int
		text       string
	}
	var edits []edit
	devFound := false
	for i := 1; i < len(sp); i++ {
		tok := raw[sp[i].start:sp[i].end]
		flag, _, hasEq := strings.Cut(tok, "=")
		switch {
		case flag == "--device" || flag == "-dev":
			devFound = true
			if hasEq {
				if strings.Contains(tok, "${") {
					return "", ErrMacroDevice
				}
				edits = append(edits, edit{sp[i].start, sp[i].end, flag + "=" + dev})
				continue
			}
			if i+1 >= len(sp) {
				return "", errors.New("--device has no value")
			}
			if strings.Contains(raw[sp[i+1].start:sp[i+1].end], "${") {
				return "", ErrMacroDevice
			}
			edits = append(edits, edit{sp[i+1].start, sp[i+1].end, dev})
			i++
		case splitFlags[flag]:
			// Remove the flag, its value, and the space before the flag.
			start, end := sp[i].start, sp[i].end
			if !hasEq && i+1 < len(sp) {
				end = sp[i+1].end
				i++
			}
			for start > 0 && (raw[start-1] == ' ' || raw[start-1] == '\t') {
				start--
			}
			edits = append(edits, edit{start, end, ""})
		}
	}
	if newBinary != "" {
		edits = append(edits, edit{sp[0].start, sp[0].end, quoteIfNeeded(newBinary)})
	}
	if !devFound {
		edits = append(edits, edit{sp[0].end, sp[0].end, " --device " + dev})
	}
	// Equal-offset edits must keep insertion order so a split-flag removal
	// cannot consume a device insertion added at the same offset.
	sort.SliceStable(edits, func(a, b int) bool { return edits[a].start > edits[b].start })
	out := raw
	for _, e := range edits {
		out = out[:e.start] + e.text + out[e.end:]
	}
	return out, nil
}
