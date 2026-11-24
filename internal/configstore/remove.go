package configstore

import (
	"fmt"
	"reflect"
	"strings"

	"gopkg.in/yaml.v3"
)

// RemoveModel deletes models.<id> and takes id out of every group's members
// list, editing only those lines so the rest of the file (comments, order,
// formatting) is untouched.
func RemoveModel(src, id string) (string, error) {
	out, err := RemoveMapping(src, []string{"models", id})
	if err != nil {
		return "", err
	}
	root, err := parseRoot(out)
	if err != nil {
		return "", err
	}
	_, groups := find(root, []string{"groups"})
	if groups == nil || groups.Kind != yaml.MappingNode {
		return out, nil
	}
	// Remove from the last line up, so earlier line numbers stay valid.
	var lines []int
	for i := 1; i < len(groups.Content); i += 2 {
		_, members := find(deref(groups.Content[i]), []string{"members"})
		if members == nil || members.Kind != yaml.SequenceNode {
			continue
		}
		for _, item := range members.Content {
			if item.Value != id {
				continue
			}
			if members.Style&yaml.FlowStyle != 0 {
				return "", fmt.Errorf("group %s lists %s in a [..] list; remove it there by hand: %w", groups.Content[i-1].Value, id, ErrUnsafeEdit)
			}
			lines = append(lines, item.Line-1)
		}
	}
	if len(lines) == 0 {
		return out, nil
	}
	t := splitText(out)
	for i := len(lines) - 1; i >= 0; i-- {
		li := lines[i]
		if li < 0 || li >= len(t.lines) || !strings.HasPrefix(strings.TrimSpace(t.lines[li]), "-") {
			return "", ErrUnsafeEdit
		}
		t.lines = splice(t.lines, li, li+1, nil)
	}
	res := t.join()
	if err := verifyRemoved(src, res, id); err != nil {
		return "", err
	}
	return res, nil
}

// RemoveMapping deletes the key at path (and its whole value) from a block
// mapping. Removing a mapping's last key leaves "parent: {}".
func RemoveMapping(src string, path []string) (string, error) {
	if len(path) == 0 {
		return "", ErrUnsafeEdit
	}
	root, err := parseRoot(src)
	if err != nil {
		return "", err
	}
	parentKey, parent := root, root
	if len(path) > 1 {
		parentKey, parent = find(root, path[:len(path)-1])
	}
	key, val := find(root, path)
	if key == nil || val == nil {
		return "", fmt.Errorf("%s doesn't exist", strings.Join(path, "."))
	}
	if parent == nil || parent.Kind != yaml.MappingNode || parent.Style&yaml.FlowStyle != 0 {
		return "", ErrUnsafeEdit
	}
	t := splitText(src)
	li := key.Line - 1
	end := mappingEnd(t, li, key.Column-1)
	t.lines = splice(t.lines, li, end, nil)
	if len(parent.Content) == 2 && len(path) > 1 { // it was the only key
		pli := parentKey.Line - 1
		line := t.lines[pli]
		body, comment := line, ""
		if i := strings.Index(line, " #"); i >= 0 {
			body, comment = line[:i], line[i:]
		}
		trimmed := strings.TrimRight(body, " ")
		if !strings.HasSuffix(trimmed, ":") {
			return "", ErrUnsafeEdit
		}
		t.lines[pli] = trimmed + " {}" + body[len(trimmed):] + comment // keep the comment's spacing
	}
	out := t.join()
	if err := verifyMappingRemoved(src, out, path); err != nil {
		return "", err
	}
	return out, nil
}

// verifyMappingRemoved checks the edit removed exactly path and nothing else.
func verifyMappingRemoved(oldSrc, newSrc string, path []string) error {
	var before, after any
	if err := yaml.Unmarshal([]byte(oldSrc), &before); err != nil {
		return err
	}
	if err := yaml.Unmarshal([]byte(newSrc), &after); err != nil {
		return fmt.Errorf("edit broke the YAML: %w", err)
	}
	m := before
	for _, p := range path[:len(path)-1] {
		mm, ok := m.(map[string]any)
		if !ok {
			return ErrUnsafeEdit
		}
		m = mm[p]
	}
	mm, ok := m.(map[string]any)
	if !ok {
		return ErrUnsafeEdit
	}
	delete(mm, path[len(path)-1])
	if !reflect.DeepEqual(before, after) {
		return ErrUnsafeEdit
	}
	return nil
}

// verifyRemoved checks the model and its group memberships are gone and
// nothing else changed.
func verifyRemoved(oldSrc, newSrc, id string) error {
	var before, after map[string]any
	if err := yaml.Unmarshal([]byte(oldSrc), &before); err != nil {
		return err
	}
	if err := yaml.Unmarshal([]byte(newSrc), &after); err != nil {
		return fmt.Errorf("edit broke the YAML: %w", err)
	}
	if models, ok := before["models"].(map[string]any); ok {
		delete(models, id)
		if len(models) == 0 {
			before["models"] = map[string]any{}
		}
	}
	if groups, ok := before["groups"].(map[string]any); ok {
		for _, g := range groups {
			gm, ok := g.(map[string]any)
			if !ok {
				continue
			}
			if members, ok := gm["members"].([]any); ok {
				kept := []any{}
				for _, x := range members {
					if x != id {
						kept = append(kept, x)
					}
				}
				if len(kept) == 0 {
					gm["members"] = nil // an emptied block list reads as null
				} else {
					gm["members"] = kept
				}
			}
		}
	}
	if !reflect.DeepEqual(before, after) {
		return ErrUnsafeEdit
	}
	return nil
}
