package configstore

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"
	"gopkg.in/yaml.v3"
)

// SchemaVersion is the llama-swap release the vendored schema came from.
const SchemaVersion = "v274"

//go:embed schema/config-schema.json
var schemaJSON []byte

// Problem is one validation finding, positioned in the YAML text when possible.
type Problem struct {
	Line    int    `json:"line"`   // 1-based; 0 = unknown
	Column  int    `json:"column"` // 1-based; 0 = unknown
	Path    string `json:"path"`   // JSON pointer, e.g. /models/qwen/cmd
	Message string `json:"message"`
	Source  string `json:"source"` // yaml | schema | llama-swap
}

// SchemaJSONText returns the vendored schema, e.g. for the UI's YAML editor.
func SchemaJSONText() string { return string(schemaJSON) }

var (
	schemaOnce sync.Once
	schema     *jsonschema.Schema
	schemaErr  error
)

func compiledSchema() (*jsonschema.Schema, error) {
	schemaOnce.Do(func() {
		doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(schemaJSON))
		if err != nil {
			schemaErr = err
			return
		}
		c := jsonschema.NewCompiler()
		const url = "file:///llama-swap-config-schema.json"
		if err := c.AddResource(url, doc); err != nil {
			schemaErr = err
			return
		}
		schema, schemaErr = c.Compile(url)
	})
	return schema, schemaErr
}

var yamlLineRe = regexp.MustCompile(`line (\d+)`)

// Validate parses text and checks it against the llama-swap schema.
// An empty result means the config is valid as far as the schema can tell.
func Validate(text []byte) []Problem {
	var root yaml.Node
	if err := yaml.Unmarshal(text, &root); err != nil {
		p := Problem{Message: err.Error(), Source: "yaml"}
		if m := yamlLineRe.FindStringSubmatch(err.Error()); m != nil {
			p.Line, _ = strconv.Atoi(m[1])
		}
		return []Problem{p}
	}
	inst, err := toJSONValue(text)
	if err != nil {
		return []Problem{{Message: err.Error(), Source: "yaml"}}
	}
	sch, err := compiledSchema()
	if err != nil {
		return []Problem{{Message: "internal: schema: " + err.Error(), Source: "schema"}}
	}
	verr := sch.Validate(inst)
	if verr == nil {
		return nil
	}
	var ve *jsonschema.ValidationError
	if !errors.As(verr, &ve) {
		return []Problem{{Message: verr.Error(), Source: "schema"}}
	}
	seen := map[string]bool{}
	var out []Problem
	for _, u := range ve.BasicOutput().Errors {
		if u.Error == nil {
			continue
		}
		// Format checks (uri, email...) run before llama-swap expands macros
		// like ${PORT}, so they misfire on valid configs. llama-swap -validate
		// checks the expanded values instead.
		if _, isFormat := u.Error.Kind.(*kind.Format); isFormat {
			continue
		}
		msg := u.Error.String()
		// Skip the generic wrappers ("oneOf failed", etc.) when a more specific error exists.
		key := u.InstanceLocation + "|" + msg
		if seen[key] || strings.HasPrefix(msg, "doesn't validate with") {
			continue
		}
		seen[key] = true
		line, col := locate(&root, u.InstanceLocation)
		out = append(out, Problem{Line: line, Column: col, Path: u.InstanceLocation, Message: msg, Source: "schema"})
	}
	if len(out) == 0 && !onlyFormatErrors(ve) {
		ptr := ""
		for _, p := range ve.InstanceLocation {
			ptr += "/" + p
		}
		line, col := locate(&root, ptr)
		out = append(out, Problem{Line: line, Column: col, Path: ptr, Message: ve.Error(), Source: "schema"})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Line < out[j].Line })
	return out
}

func onlyFormatErrors(ve *jsonschema.ValidationError) bool {
	for _, u := range ve.BasicOutput().Errors {
		if u.Error == nil {
			continue
		}
		if _, ok := u.Error.Kind.(*kind.Format); !ok && !strings.HasPrefix(u.Error.String(), "doesn't validate with") {
			return false
		}
	}
	return true
}

// toJSONValue decodes YAML into the plain JSON types the schema validator expects.
func toJSONValue(text []byte) (any, error) {
	var v any
	if err := yaml.Unmarshal(text, &v); err != nil {
		return nil, err
	}
	if v == nil {
		v = map[string]any{}
	}
	b, err := json.Marshal(normalize(v))
	if err != nil {
		return nil, fmt.Errorf("config contains values that are not valid JSON: %w", err)
	}
	return jsonschema.UnmarshalJSON(bytes.NewReader(b))
}

// normalize converts map[any]any (from non-string YAML keys) into map[string]any.
func normalize(v any) any {
	switch t := v.(type) {
	case map[string]any:
		for k, x := range t {
			t[k] = normalize(x)
		}
		return t
	case map[any]any:
		m := make(map[string]any, len(t))
		for k, x := range t {
			m[fmt.Sprint(k)] = normalize(x)
		}
		return m
	case []any:
		for i, x := range t {
			t[i] = normalize(x)
		}
		return t
	}
	return v
}

// ValidateWithBinary runs `llama-swap -validate` on text, which also catches
// semantic errors the schema can't (unknown pools, bad macros, ...).
// It returns nil when llama-swap accepts the config.
func ValidateWithBinary(ctx context.Context, binary string, text []byte) ([]Problem, error) {
	dir, err := os.MkdirTemp("", "packstring-validate-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	f := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(f, text, 0o600); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "-config", f, "-validate")
	hideWindow(cmd)
	out, err := cmd.CombinedOutput()
	if err == nil {
		return nil, nil
	}
	var ee *exec.ExitError
	if !errors.As(err, &ee) {
		return nil, err // couldn't run it at all
	}
	msg := strings.TrimSpace(string(out))
	if msg == "" {
		msg = err.Error()
	}
	return []Problem{{Message: msg, Source: "llama-swap"}}, nil
}

// locate maps a JSON pointer (/models/foo/cmd) to a line/column in the YAML.
// When the exact node doesn't exist (e.g. a missing required key) it returns
// the deepest existing ancestor.
func locate(root *yaml.Node, pointer string) (int, int) {
	n := root
	if n.Kind == yaml.DocumentNode && len(n.Content) > 0 {
		n = n.Content[0]
	}
	line, col := n.Line, n.Column
	for _, tok := range splitPointer(pointer) {
		next, keyNode := child(n, tok)
		if next == nil {
			break
		}
		if keyNode != nil {
			line, col = keyNode.Line, keyNode.Column
		} else {
			line, col = next.Line, next.Column
		}
		n = next
	}
	return line, col
}

func splitPointer(p string) []string {
	if p == "" || p == "/" {
		return nil
	}
	parts := strings.Split(strings.TrimPrefix(p, "/"), "/")
	for i, s := range parts {
		parts[i] = strings.ReplaceAll(strings.ReplaceAll(s, "~1", "/"), "~0", "~")
	}
	return parts
}

// child returns the value node for key/index tok, plus the key node for mappings.
func child(n *yaml.Node, tok string) (*yaml.Node, *yaml.Node) {
	n = deref(n)
	switch n.Kind {
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			if n.Content[i].Value == tok {
				return n.Content[i+1], n.Content[i]
			}
		}
	case yaml.SequenceNode:
		if i, err := strconv.Atoi(tok); err == nil && i >= 0 && i < len(n.Content) {
			return n.Content[i], nil
		}
	}
	return nil, nil
}

func deref(n *yaml.Node) *yaml.Node {
	for n != nil && n.Kind == yaml.AliasNode && n.Alias != nil {
		n = n.Alias
	}
	return n
}
