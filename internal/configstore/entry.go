package configstore

import (
	"errors"
	"reflect"
	"strings"

	"gopkg.in/yaml.v3"
)

// entrySpan returns the lines [from, to) holding the key at path and its
// value, plus the key's indent. A sequence written at the key's own indent
// ("env:\n- a") is included.
func entrySpan(src string, path []string) (t text, from, to, indent int, err error) {
	root, err := parseRoot(src)
	if err != nil {
		return text{}, 0, 0, 0, err
	}
	key, val := find(root, path)
	if key == nil || val == nil {
		return text{}, 0, 0, 0, errors.New(strings.Join(path, ".") + " does not exist")
	}
	t = splitText(src)
	from = key.Line - 1
	indent = key.Column - 1
	if from < 0 || from >= len(t.lines) || indentOf(t.lines[from]) != indent {
		return text{}, 0, 0, 0, ErrUnsafeEdit // e.g. a key inside a flow mapping
	}
	to = mappingEnd(t, from, indent)
	if val.Kind == yaml.SequenceNode && val.Style&yaml.FlowStyle == 0 {
		for i := to; i < len(t.lines); i++ {
			l := t.lines[i]
			if isBlankOrComment(l) {
				continue
			}
			if indentOf(l) == indent && strings.HasPrefix(strings.TrimSpace(l), "-") {
				to = mappingEnd(t, i, indent)
				if to <= i {
					to = i + 1
				}
				continue
			}
			break
		}
	}
	return t, from, to, indent, nil
}

// ReplaceEntry replaces the value at path (any kind: scalar, list, map) with
// value, rendered as a block. If path doesn't exist it is added. Other lines
// are untouched.
func ReplaceEntry(src string, path []string, value any) (string, error) {
	if len(path) == 0 {
		return "", errors.New("empty path")
	}
	root, err := parseRoot(src)
	if err != nil {
		return "", err
	}
	if _, v := find(root, path); v == nil {
		return AddMapping(src, path[:len(path)-1], path[len(path)-1], value)
	}
	t, from, to, indent, err := entrySpan(src, path)
	if err != nil {
		return "", err
	}
	lines, err := renderEntry(path[len(path)-1], value, indent)
	if err != nil {
		return "", err
	}
	t.lines = splice(t.lines, from, to, lines)
	out := t.join()
	if err := verify(src, out, path, value); err != nil {
		return "", err
	}
	return out, nil
}

// DeleteEntry removes the key at path and its value. Missing paths are a
// no-op.
func DeleteEntry(src string, path []string) (string, error) {
	if len(path) == 0 {
		return "", errors.New("empty path")
	}
	root, err := parseRoot(src)
	if err != nil {
		return "", err
	}
	if _, v := find(root, path); v == nil {
		return src, nil
	}
	parentKey, parent := root, root
	if len(path) > 1 {
		parentKey, parent = find(root, path[:len(path)-1])
	}
	if parent != nil && parent.Kind == yaml.MappingNode && len(parent.Content) == 2 && parentKey != root {
		// Removing the only key would leave "parent:" as null; not our call.
		return "", ErrUnsafeEdit
	}
	t, from, to, _, err := entrySpan(src, path)
	if err != nil {
		return "", err
	}
	t.lines = splice(t.lines, from, to, nil)
	out := t.join()

	var before, after any
	if err := yaml.Unmarshal([]byte(src), &before); err != nil {
		return "", err
	}
	if err := yaml.Unmarshal([]byte(out), &after); err != nil {
		return "", ErrUnsafeEdit
	}
	before = normalize(before)
	if !deleteIn(before, path) || !reflect.DeepEqual(before, normalize(after)) {
		return "", ErrUnsafeEdit
	}
	return out, nil
}

func deleteIn(doc any, path []string) bool {
	m, ok := doc.(map[string]any)
	if !ok {
		return false
	}
	if len(path) == 1 {
		delete(m, path[0])
		return true
	}
	return deleteIn(m[path[0]], path[1:])
}
