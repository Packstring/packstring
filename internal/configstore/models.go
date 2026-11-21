package configstore

import (
	"sort"

	"gopkg.in/yaml.v3"
)

// ModelSummary is what the model list shows. It is read-only; edits go through SetValue.
type ModelSummary struct {
	ID          string         `json:"id"`
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Cmd         string         `json:"cmd"`
	Env         []string       `json:"env"`
	TTL         int            `json:"ttl"`
	Aliases     []string       `json:"aliases"`
	Unlisted    bool           `json:"unlisted"`
	Capacities  map[string]int `json:"capacities"`
	// Macros are the model's own macros; GlobalMacros (below) has the
	// top-level ones. Cmd is as written, with macros unexpanded.
	Macros map[string]string `json:"macros"`
	Line   int               `json:"line"` // where the model's key is, for "show in raw editor"
}

// GlobalMacros returns the config's top-level macros. Values that aren't
// scalars (llama-swap allows numbers and bools too) are formatted as written.
func GlobalMacros(src string) map[string]string {
	root, err := parseRoot(src)
	if err != nil {
		return nil
	}
	n, _ := child(root, "macros")
	return scalarMap(deref(n))
}

func scalarMap(n *yaml.Node) map[string]string {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	out := map[string]string{}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if v := deref(n.Content[i+1]); v != nil && v.Kind == yaml.ScalarNode {
			out[n.Content[i].Value] = v.Value
		}
	}
	return out
}

type rawModel struct {
	Name        string         `yaml:"name"`
	Description string         `yaml:"description"`
	Cmd         string         `yaml:"cmd"`
	Env         []string       `yaml:"env"`
	TTL         int            `yaml:"ttl"`
	Aliases     []string       `yaml:"aliases"`
	Unlisted    bool           `yaml:"unlisted"`
	Capacities  map[string]int `yaml:"capacities"`
}

// Models lists the models in a config, in file order.
func Models(src string) ([]ModelSummary, error) {
	root, err := parseRoot(src)
	if err != nil {
		return nil, err
	}
	models, _ := child(root, "models")
	models = deref(models)
	if models == nil || models.Kind != yaml.MappingNode {
		return nil, nil
	}
	out := make([]ModelSummary, 0, len(models.Content)/2)
	for i := 0; i+1 < len(models.Content); i += 2 {
		k, v := models.Content[i], deref(models.Content[i+1])
		var m rawModel
		_ = v.Decode(&m) // a malformed model still lists, with empty fields
		var macros map[string]string
		if v != nil && v.Kind == yaml.MappingNode {
			mn, _ := child(v, "macros")
			macros = scalarMap(deref(mn))
		}
		out = append(out, ModelSummary{
			ID: k.Value, Name: m.Name, Description: m.Description, Cmd: m.Cmd, Env: m.Env,
			TTL: m.TTL, Aliases: m.Aliases, Unlisted: m.Unlisted, Capacities: m.Capacities,
			Macros: macros, Line: k.Line,
		})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Line < out[j].Line })
	return out, nil
}
