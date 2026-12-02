package lanes

import (
	"errors"
	"sort"
	"strconv"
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

func quoteLikeValue(value, oldRaw string) string {
	if len(oldRaw) >= 2 && ((oldRaw[0] == '"' && oldRaw[len(oldRaw)-1] == '"') || (oldRaw[0] == '\'' && oldRaw[len(oldRaw)-1] == '\'')) {
		return string(oldRaw[0]) + value + string(oldRaw[0])
	}
	return quoteIfNeeded(value)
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

// RewriteChatTemplate replaces optional template flags while preserving the
// rest of the command. A template file also needs --jinja for llama-server.
func RewriteChatTemplate(raw, template, templateFile string) (string, error) {
	if template != "" && templateFile != "" {
		return "", errors.New("chat template name and template file cannot both be set")
	}
	sp := spans(raw)
	if len(sp) == 0 {
		return "", errors.New("empty cmd")
	}
	type edit struct {
		start, end int
		text       string
	}
	var edits []edit
	found := false
	jinja := false
	value := template
	flagName := "--chat-template"
	if templateFile != "" {
		value = templateFile
		flagName = "--chat-template-file"
	}
	// A value never starts with "-": a bare flag followed by another flag
	// has no value to replace.
	valueToken := func(i int) bool { return i < len(sp) && !strings.HasPrefix(raw[sp[i].start:sp[i].end], "-") }
	for i := 1; i < len(sp); i++ {
		tok := raw[sp[i].start:sp[i].end]
		flag, oldValue, eq := strings.Cut(tok, "=")
		switch flag {
		case "--jinja":
			jinja = true
		case "--chat-template", "--chat-template-file":
			if found || value == "" {
				start, end := sp[i].start, sp[i].end
				if !eq && valueToken(i+1) {
					end = sp[i+1].end
					i++
				}
				for start > 0 && (raw[start-1] == ' ' || raw[start-1] == '\t') {
					start--
				}
				edits = append(edits, edit{start: start, end: end})
				continue
			}
			found = true
			if eq {
				edits = append(edits, edit{start: sp[i].start, end: sp[i].end, text: flagName + "=" + quoteLikeValue(value, oldValue)})
				continue
			}
			if valueToken(i + 1) {
				edits = append(edits, edit{start: sp[i].start, end: sp[i+1].end, text: flagName + " " + quoteLikeValue(value, raw[sp[i+1].start:sp[i+1].end])})
				i++
			} else {
				edits = append(edits, edit{start: sp[i].start, end: sp[i].end, text: flagName + " " + quoteIfNeeded(value)})
			}
		}
	}
	if templateFile != "" && !jinja {
		insert := sp[len(sp)-1].end
		edits = append(edits, edit{start: insert, end: insert, text: " --jinja"})
	}
	if value != "" && !found {
		insert := sp[len(sp)-1].end
		edits = append(edits, edit{start: insert, end: insert, text: " " + flagName + " " + quoteIfNeeded(value)})
	}
	sort.SliceStable(edits, func(i, j int) bool { return edits[i].start > edits[j].start })
	out := raw
	for _, e := range edits {
		out = out[:e.start] + e.text + out[e.end:]
	}
	return out, nil
}

// RewriteDevices changes only the explicit --device value. Unlike Retarget it
// preserves split flags, because a reorder fix must not change placement size.
func RewriteDevices(raw string, devices []string) (string, error) {
	sp := spans(raw)
	if len(sp) == 0 {
		return "", errors.New("empty cmd")
	}
	value := strings.Join(devices, ",")
	type edit struct {
		start, end int
		text       string
	}
	var edits []edit
	found := false
	for i := 1; i < len(sp); i++ {
		tok := raw[sp[i].start:sp[i].end]
		flag, _, hasEq := strings.Cut(tok, "=")
		if flag != "--device" && flag != "-dev" {
			continue
		}
		found = true
		if hasEq {
			if strings.Contains(tok, "${") {
				return "", ErrMacroDevice
			}
			edits = append(edits, edit{sp[i].start, sp[i].end, flag + "=" + value})
			continue
		}
		if i+1 >= len(sp) {
			return "", errors.New("--device has no value")
		}
		old := raw[sp[i+1].start:sp[i+1].end]
		if strings.Contains(old, "${") {
			return "", ErrMacroDevice
		}
		edits = append(edits, edit{sp[i+1].start, sp[i+1].end, quoteLikeValue(value, old)})
		i++
	}
	if !found {
		return "", errors.New("--device is not present")
	}
	sort.SliceStable(edits, func(a, b int) bool { return edits[a].start > edits[b].start })
	out := raw
	for _, e := range edits {
		out = out[:e.start] + e.text + out[e.end:]
	}
	return out, nil
}

// RetargetDevices changes the binary and the explicit device list while
// preserving split and tuning flags. It is used when a measured backend is
// selected for a model that spans more than one GPU.
func RetargetDevices(raw string, devices []string, newBinary string) (string, error) {
	if strings.TrimSpace(newBinary) == "" {
		return "", errors.New("binary path is empty")
	}
	out, err := RewriteDevices(raw, devices)
	if err != nil {
		return "", err
	}
	sp := spans(out)
	if len(sp) == 0 {
		return "", errors.New("empty cmd")
	}
	return out[:sp[0].start] + quoteIfNeeded(newBinary) + out[sp[0].end:], nil
}

// Rewrite replaces tuneable llama-server options in a raw command. It edits
// only the flag/value spans, so comments, line breaks and unrelated arguments
// remain in place. Empty settings mean that the option was not supplied.
func Rewrite(raw string, s Tuning) (string, error) {
	sp := spans(raw)
	if len(sp) == 0 {
		return "", errors.New("empty cmd")
	}
	wanted := map[string]string{
		"-c": s.Ctx, "-b": s.Batch, "-ub": s.UBatch,
		"-ctk": s.KV, "-ctv": s.KVV, "-fa": s.FlashAttn,
		"-ngl": s.GPULayers, "-ncmoe": s.CPUMoE, "-t": s.Threads, "--cache-ram": s.CacheRam,
		"-np": s.Parallel, "--temp": s.Temp, "--top-p": s.TopP,
		"--repeat-penalty": s.RepeatPenalty,
	}
	aliases := map[string]string{
		"--ctx-size": "-c", "--batch-size": "-b", "--ubatch-size": "-ub",
		"--cache-type-k": "-ctk", "--cache-type-v": "-ctv", "--flash-attn": "-fa",
		"--gpu-layers": "-ngl", "--n-gpu-layers": "-ngl", "--n-cpu-moe": "-ncmoe",
		"--threads": "-t", "--parallel": "-np", "--temperature": "--temp",
	}
	type edit struct {
		start, end int
		text       string
	}
	var edits []edit
	found := map[string]bool{}
	valueToken := func(i int) bool {
		if i >= len(sp) {
			return false
		}
		t := raw[sp[i].start:sp[i].end]
		if !strings.HasPrefix(t, "-") || t == "-" {
			return true
		}
		_, err := strconv.ParseFloat(unquote(t), 64)
		return err == nil
	}
	for i := 1; i < len(sp); i++ {
		tok := raw[sp[i].start:sp[i].end]
		flag, oldValue, eq := strings.Cut(tok, "=")
		canonical := flag
		if short, ok := aliases[strings.ToLower(flag)]; ok {
			canonical = short
		}
		value, ok := wanted[canonical]
		if !ok {
			continue
		}
		found[canonical] = true
		if value == "" {
			// Cleared in the Tune dialog: drop the flag (and its value) so
			// llama-server's default applies. The dialog sends every field,
			// starting from the command's own values, so empty means removed.
			start, end := sp[i].start, sp[i].end
			if !eq && i+1 < len(sp) && valueToken(i+1) {
				end = sp[i+1].end
				i++
			}
			for start > 0 && (raw[start-1] == ' ' || raw[start-1] == '\t') {
				start--
			}
			edits = append(edits, edit{start, end, ""})
			continue
		}
		if eq {
			edits = append(edits, edit{sp[i].start, sp[i].end, flag + "=" + quoteLikeValue(value, oldValue)})
			continue
		}
		if i+1 < len(sp) && valueToken(i+1) {
			edits = append(edits, edit{sp[i+1].start, sp[i+1].end, quoteLikeValue(value, raw[sp[i+1].start:sp[i+1].end])})
			i++
		} else {
			edits = append(edits, edit{sp[i].end, sp[i].end, " " + value})
		}
	}
	// Missing values are appended after the last real argument, before any
	// trailing newline. This keeps a final comment on its own line.
	insert := sp[len(sp)-1].end
	var additions strings.Builder
	for _, flag := range []string{"-c", "-b", "-ub", "-ctk", "-ctv", "-fa", "-ngl", "-ncmoe", "-t", "--cache-ram", "-np", "--temp", "--top-p", "--repeat-penalty"} {
		if wanted[flag] != "" && !found[flag] {
			additions.WriteString(" ")
			additions.WriteString(flag)
			additions.WriteString(" ")
			additions.WriteString(wanted[flag])
		}
	}
	if additions.Len() > 0 {
		edits = append(edits, edit{insert, insert, additions.String()})
	}
	sort.SliceStable(edits, func(i, j int) bool { return edits[i].start > edits[j].start })
	out := raw
	for _, e := range edits {
		out = out[:e.start] + e.text + out[e.end:]
	}
	return RewriteChatTemplate(out, s.ChatTemplate, s.ChatTemplateFile)
}
