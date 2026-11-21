package configstore

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

// ErrUnsafeEdit means the edit couldn't be applied without risking other
// content (unusual YAML such as multi-line plain scalars or non-empty flow
// mappings). The caller should send the user to the raw editor.
var ErrUnsafeEdit = errors.New("this part of the config can't be edited by forms; use the raw editor")

// text is a config file split into lines, keeping the original line endings.
type text struct {
	lines []string // without line endings
	eol   string
	final bool // original ended with a line ending
}

func splitText(s string) text {
	eol := "\n"
	if strings.Contains(s, "\r\n") {
		eol = "\r\n"
	}
	final := strings.HasSuffix(s, "\n")
	body := strings.TrimSuffix(strings.TrimSuffix(s, "\n"), "\r")
	if s == "" {
		return text{eol: eol}
	}
	raw := strings.Split(body, "\n")
	for i := range raw {
		raw[i] = strings.TrimSuffix(raw[i], "\r")
	}
	return text{lines: raw, eol: eol, final: final}
}

func (t text) join() string {
	s := strings.Join(t.lines, t.eol)
	if t.final {
		s += t.eol
	}
	return s
}

// byteCol converts a 1-based rune column to a 0-based byte offset in line.
func byteCol(line string, col int) int {
	off := 0
	for i := 1; i < col && off < len(line); i++ {
		_, size := utf8.DecodeRuneInString(line[off:])
		off += size
	}
	return off
}

func indentOf(line string) int { return len(line) - len(strings.TrimLeft(line, " ")) }

func isBlankOrComment(line string) bool {
	tr := strings.TrimSpace(line)
	return tr == "" || strings.HasPrefix(tr, "#")
}

func parseRoot(src string) (*yaml.Node, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(src), &doc); err != nil {
		return nil, err
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 {
		return nil, errors.New("config is empty")
	}
	return doc.Content[0], nil
}

// find walks a key path through mappings. It returns the key and value nodes.
func find(root *yaml.Node, path []string) (key, val *yaml.Node) {
	n := root
	for _, p := range path {
		v, k := child(n, p)
		if v == nil {
			return nil, nil
		}
		key, n = k, deref(v)
	}
	return key, n
}

// SetValue sets the scalar at path (e.g. ["models","qwen","ttl"]) to value
// (string, bool, int or float) and returns the new text. If the key doesn't
// exist it is added to its parent mapping. Only the changed bytes are touched.
func SetValue(src string, path []string, value any) (string, error) {
	if len(path) == 0 {
		return "", errors.New("empty path")
	}
	root, err := parseRoot(src)
	if err != nil {
		return "", err
	}
	key, val := find(root, path)
	if val == nil {
		return AddMapping(src, path[:len(path)-1], path[len(path)-1], value)
	}
	if val.Kind != yaml.ScalarNode || key == nil {
		return "", ErrUnsafeEdit
	}
	t := splitText(src)
	li := val.Line - 1
	if li < 0 || li >= len(t.lines) {
		return "", ErrUnsafeEdit
	}
	keyIndent := key.Column - 1
	start := byteCol(t.lines[li], val.Column)

	str, isStr := value.(string)
	block := val.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0
	if block {
		end := blockEnd(t, li, keyIndent)
		if isStr && strings.Contains(str, "\n") || isStr {
			rendered := renderBlock(str, keyIndent+2)
			head := t.lines[li][:start] + rendered[0]
			newLines := append([]string{head}, rendered[1:]...)
			t.lines = splice(t.lines, li, end, newLines)
		} else {
			t.lines = splice(t.lines, li, end, []string{t.lines[li][:start] + renderScalar(value, val.Style)})
		}
	} else {
		tokEnd, ok := scalarEnd(t.lines[li], start)
		if !ok {
			return "", ErrUnsafeEdit
		}
		if isStr && strings.Contains(str, "\n") {
			rendered := renderBlock(str, keyIndent+2)
			rest := t.lines[li][tokEnd:] // keep a trailing comment
			newLines := append([]string{t.lines[li][:start] + rendered[0] + rest}, rendered[1:]...)
			t.lines = splice(t.lines, li, li+1, newLines)
		} else {
			t.lines[li] = t.lines[li][:start] + renderScalar(value, val.Style) + t.lines[li][tokEnd:]
		}
	}
	out := t.join()
	if err := verify(src, out, path, value); err != nil {
		return "", err
	}
	return out, nil
}

// AddMapping adds key: value under the mapping at parentPath. value may be a
// scalar, a map/slice/struct (rendered as a nested block) or a *yaml.Node.
func AddMapping(src string, parentPath []string, key string, value any) (string, error) {
	root, err := parseRoot(src)
	if err != nil {
		return "", err
	}
	parentKey, parent := root, root
	if len(parentPath) > 0 {
		parentKey, parent = find(root, parentPath)
	}
	if parent == nil {
		return "", fmt.Errorf("%s does not exist", strings.Join(parentPath, "."))
	}
	if parent.Kind != yaml.MappingNode {
		return "", fmt.Errorf("%s is not a mapping", strings.Join(parentPath, "."))
	}
	if v, _ := child(parent, key); v != nil {
		return "", fmt.Errorf("%s already exists", strings.Join(append(append([]string{}, parentPath...), key), "."))
	}
	t := splitText(src)

	var childIndent, insertAt int
	switch {
	case parent.Style&yaml.FlowStyle != 0:
		if len(parent.Content) != 0 {
			return "", ErrUnsafeEdit
		}
		// "models: {}" -> "models:\n  key: value"
		li := parent.Line - 1
		line := t.lines[li]
		open := byteCol(line, parent.Column)
		closeIdx := strings.Index(line[open:], "}")
		if open >= len(line) || line[open] != '{' || closeIdx < 0 {
			return "", ErrUnsafeEdit
		}
		closeIdx += open
		before := strings.TrimRight(line[:open], " ")
		t.lines[li] = before + line[closeIdx+1:]
		childIndent = parentKey.Column - 1 + 2
		if len(parentPath) == 0 {
			childIndent = 0
		}
		insertAt = li + 1
	case len(parent.Content) == 0:
		return "", ErrUnsafeEdit
	default:
		firstKey := parent.Content[0]
		childIndent = firstKey.Column - 1
		lastKey := parent.Content[len(parent.Content)-2]
		insertAt = mappingEnd(t, lastKey.Line-1, childIndent)
	}

	newLines, err := renderEntry(key, value, childIndent)
	if err != nil {
		return "", err
	}
	t.lines = splice(t.lines, insertAt, insertAt, newLines)
	if !t.final && insertAt >= len(t.lines)-len(newLines) {
		t.final = true
	}
	out := t.join()
	if err := verify(src, out, append(append([]string{}, parentPath...), key), value); err != nil {
		return "", err
	}
	return out, nil
}

// blockEnd returns the index of the first line after a block scalar that
// starts on line li (excluding trailing blank lines).
func blockEnd(t text, li, keyIndent int) int {
	end := li + 1
	last := li + 1
	for i := li + 1; i < len(t.lines); i++ {
		l := t.lines[i]
		if strings.TrimSpace(l) == "" {
			continue
		}
		if indentOf(l) <= keyIndent {
			break
		}
		last = i + 1
	}
	if last > end {
		end = last
	}
	return end
}

// mappingEnd returns the line index just after the entry that starts on line
// li, for a mapping whose keys are at childIndent.
func mappingEnd(t text, li, childIndent int) int {
	end := li + 1
	for i := li + 1; i < len(t.lines); i++ {
		l := t.lines[i]
		if isBlankOrComment(l) {
			continue
		}
		if indentOf(l) <= childIndent {
			break
		}
		end = i + 1
	}
	return end
}

// scalarEnd finds where a single-line scalar token starting at off ends.
func scalarEnd(line string, off int) (int, bool) {
	if off >= len(line) {
		return off, true
	}
	switch line[off] {
	case '"':
		for i := off + 1; i < len(line); i++ {
			if line[i] == '\\' {
				i++
				continue
			}
			if line[i] == '"' {
				return i + 1, true
			}
		}
		return 0, false // continues on the next line
	case '\'':
		for i := off + 1; i < len(line); i++ {
			if line[i] == '\'' {
				if i+1 < len(line) && line[i+1] == '\'' {
					i++
					continue
				}
				return i + 1, true
			}
		}
		return 0, false
	}
	end := len(line)
	for i := off; i < len(line); i++ {
		if line[i] == '#' && i > off && (line[i-1] == ' ' || line[i-1] == '\t') {
			end = i
			break
		}
	}
	return off + len(strings.TrimRight(line[off:end], " \t")), true
}

func splice(lines []string, from, to int, repl []string) []string {
	out := make([]string, 0, len(lines)-(to-from)+len(repl))
	out = append(out, lines[:from]...)
	out = append(out, repl...)
	return append(out, lines[to:]...)
}

// renderBlock renders s as a literal block scalar. The first element is the
// indicator ("|" or "|-"); the rest are the indented content lines.
func renderBlock(s string, indent int) []string {
	ind := "|-"
	if strings.HasSuffix(s, "\n") {
		ind = "|"
		s = strings.TrimSuffix(s, "\n")
	}
	pad := strings.Repeat(" ", indent)
	out := []string{ind}
	for _, l := range strings.Split(s, "\n") {
		if l == "" {
			out = append(out, "")
		} else {
			out = append(out, pad+l)
		}
	}
	return out
}

// renderScalar renders a one-line scalar, keeping the original quote style when possible.
func renderScalar(v any, style yaml.Style) string {
	s, ok := v.(string)
	if !ok {
		b, _ := json.Marshal(v) // numbers and bools are valid YAML too
		return string(b)
	}
	if style&yaml.SingleQuotedStyle != 0 {
		return "'" + strings.ReplaceAll(s, "'", "''") + "'"
	}
	if style&yaml.DoubleQuotedStyle == 0 && plainSafe(s) {
		return s
	}
	b, _ := json.Marshal(s) // JSON string escapes are valid YAML double-quoted
	return string(b)
}

// plainSafe reports whether s can be written unquoted and read back as the same string.
func plainSafe(s string) bool {
	if s == "" || strings.TrimSpace(s) != s || strings.Contains(s, " #") {
		return false
	}
	var m map[string]any
	if err := yaml.Unmarshal([]byte("k: "+s), &m); err != nil {
		return false
	}
	got, ok := m["k"].(string)
	return ok && got == s
}

// renderEntry renders "key: value" lines at indent.
func renderEntry(key string, value any, indent int) ([]string, error) {
	pad := strings.Repeat(" ", indent)
	k := renderScalar(key, 0)
	switch v := value.(type) {
	case string:
		if strings.Contains(v, "\n") {
			b := renderBlock(v, indent+2)
			return append([]string{pad + k + ": " + b[0]}, b[1:]...), nil
		}
		return []string{pad + k + ": " + renderScalar(v, 0)}, nil
	case bool, int, int64, float64, float32, uint, uint64, int32:
		return []string{pad + k + ": " + renderScalar(v, 0)}, nil
	}
	var node yaml.Node
	if n, ok := value.(*yaml.Node); ok {
		node = *n
	} else if err := node.Encode(value); err != nil {
		return nil, err
	}
	var sb strings.Builder
	enc := yaml.NewEncoder(&sb)
	enc.SetIndent(2)
	if err := enc.Encode(&node); err != nil {
		return nil, err
	}
	enc.Close()
	body := strings.Split(strings.TrimSuffix(sb.String(), "\n"), "\n")
	out := []string{pad + k + ":"}
	for _, l := range body {
		if l == "" {
			out = append(out, "")
		} else {
			out = append(out, pad+"  "+l)
		}
	}
	return out, nil
}

// verify checks that newSrc equals oldSrc with exactly path set to value.
func verify(oldSrc, newSrc string, path []string, value any) error {
	var before, after any
	if err := yaml.Unmarshal([]byte(oldSrc), &before); err != nil {
		return err
	}
	if err := yaml.Unmarshal([]byte(newSrc), &after); err != nil {
		return fmt.Errorf("%w (result did not parse: %v)", ErrUnsafeEdit, err)
	}
	want, err := plain(value)
	if err != nil {
		return err
	}
	before = normalize(before)
	if before == nil {
		before = map[string]any{}
	}
	if !setIn(before, path, want) {
		return ErrUnsafeEdit
	}
	if !reflect.DeepEqual(before, normalize(after)) {
		return ErrUnsafeEdit
	}
	return nil
}

// plain converts value to what yaml.Unmarshal would produce for it.
func plain(value any) (any, error) {
	b, err := yaml.Marshal(value)
	if err != nil {
		return nil, err
	}
	var v any
	if err := yaml.Unmarshal(b, &v); err != nil {
		return nil, err
	}
	return normalize(v), nil
}

func setIn(doc any, path []string, value any) bool {
	m, ok := doc.(map[string]any)
	if !ok {
		return false
	}
	if len(path) == 1 {
		m[path[0]] = value
		return true
	}
	next, ok := m[path[0]]
	if !ok || next == nil {
		next = map[string]any{}
		m[path[0]] = next
	}
	return setIn(next, path[1:], value)
}
