package configstore

import (
	"errors"
	"fmt"
	"sort"

	"gopkg.in/yaml.v3"
)

// NewModel is a model Packstring adds to config.yaml.
type NewModel struct {
	ID          string         `json:"id"`
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Cmd         string         `json:"cmd"`
	Env         []string       `json:"env"`
	Capacities  map[string]int `json:"capacities"` // pool -> MiB
}

// ErrOtherRouter means the config already uses llama-swap's group or matrix
// router. Packstring places models with the capacity router (one pool per
// GPU) and won't switch a hand-built routing setup on its own.
var ErrOtherRouter = errors.New("config.yaml uses group or matrix routing; Packstring needs capacity routing (one VRAM pool per GPU)")

// RoutingMode reports which router the config uses: "capacity", "group",
// "matrix", or "" when nothing is set (llama-swap then swaps one model at a
// time, like a single group).
func RoutingMode(src string) (string, error) {
	root, err := parseRoot(src)
	if err != nil {
		return "", err
	}
	if _, v := find(root, []string{"routing", "router", "use"}); v != nil && v.Kind == yaml.ScalarNode {
		return v.Value, nil
	}
	if _, v := find(root, []string{"routing", "router", "settings", "groups"}); v != nil {
		return "group", nil
	}
	if _, v := find(root, []string{"routing", "router", "settings", "matrix"}); v != nil {
		return "matrix", nil
	}
	if v, _ := child(root, "groups"); v != nil {
		return "group", nil
	}
	if v, _ := child(root, "matrix"); v != nil {
		return "matrix", nil
	}
	return "", nil
}

// CapacityPools returns routing.router.settings.capacity.pools.
func CapacityPools(src string) map[string]int {
	root, err := parseRoot(src)
	if err != nil {
		return nil
	}
	_, n := find(root, []string{"routing", "router", "settings", "capacity", "pools"})
	n = deref(n)
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	out := map[string]int{}
	for i := 0; i+1 < len(n.Content); i += 2 {
		var v int
		if deref(n.Content[i+1]).Decode(&v) == nil {
			out[n.Content[i].Value] = v
		}
	}
	return out
}

// AddModel adds m under models and makes sure the capacity router is on with
// the given pools. Existing pools keep their sizes; missing ones are added.
// Comments and formatting elsewhere in the file are untouched.
func AddModel(src string, m NewModel, pools map[string]int) (string, error) {
	mode, err := RoutingMode(src)
	if err != nil {
		return "", err
	}
	if mode != "" && mode != "capacity" {
		return "", ErrOtherRouter
	}
	root, _ := parseRoot(src)
	if models, _ := child(root, "models"); models != nil {
		if v, _ := child(deref(models), m.ID); v != nil {
			return "", fmt.Errorf("a model called %q already exists", m.ID)
		}
	}

	// Routing first, so a failed model edit leaves nothing half-done in the
	// caller's text (the caller only saves the final result).
	if src, err = ensureCapacity(src, pools); err != nil {
		return "", err
	}

	node := modelNode(m)
	root, _ = parseRoot(src)
	if models, _ := child(root, "models"); models == nil {
		wrap := &yaml.Node{Kind: yaml.MappingNode, Content: []*yaml.Node{str(m.ID), node}}
		return AddMapping(src, nil, "models", wrap)
	}
	return AddMapping(src, []string{"models"}, m.ID, node)
}

// EnsurePools turns on the capacity router and adds any missing pools
// (existing pools keep their sizes).
func EnsurePools(src string, pools map[string]int) (string, error) {
	mode, err := RoutingMode(src)
	if err != nil {
		return "", err
	}
	if mode != "" && mode != "capacity" {
		return "", ErrOtherRouter
	}
	return ensureCapacity(src, pools)
}

func ensureCapacity(src string, pools map[string]int) (string, error) {
	root, err := parseRoot(src)
	if err != nil {
		return "", err
	}
	if _, v := find(root, []string{"routing"}); v == nil {
		n := mapNode("router", mapNode2(
			"use", str("capacity"),
			"settings", mapNode("capacity", mapNode("pools", poolsNode(pools))),
		))
		return AddMapping(src, nil, "routing", n)
	}
	if _, v := find(root, []string{"routing", "router", "use"}); v == nil {
		if _, r := find(root, []string{"routing", "router"}); r == nil {
			return AddMapping(src, []string{"routing"}, "router", mapNode2(
				"use", str("capacity"),
				"settings", mapNode("capacity", mapNode("pools", poolsNode(pools))),
			))
		}
		if src, err = SetValue(src, []string{"routing", "router", "use"}, "capacity"); err != nil {
			return "", err
		}
	}
	// Create settings.capacity.pools as far as it's missing, then the pools.
	path := []string{"routing", "router", "settings", "capacity", "pools"}
	for i := 3; i <= len(path); i++ {
		root, _ = parseRoot(src)
		if _, v := find(root, path[:i]); v != nil {
			continue
		}
		var rest *yaml.Node = poolsNode(pools)
		for j := len(path) - 1; j >= i; j-- {
			rest = mapNode(path[j], rest)
		}
		return AddMapping(src, path[:i-1], path[i-1], rest)
	}
	have := CapacityPools(src)
	names := make([]string, 0, len(pools))
	for k := range pools {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		if _, ok := have[k]; ok {
			continue
		}
		if src, err = AddMapping(src, path, k, pools[k]); err != nil {
			return "", err
		}
	}
	return src, nil
}

func str(s string) *yaml.Node { return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: s} }

func intNode(v int) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: fmt.Sprint(v)}
}

func mapNode(k string, v *yaml.Node) *yaml.Node {
	return &yaml.Node{Kind: yaml.MappingNode, Content: []*yaml.Node{str(k), v}}
}

func mapNode2(k1 string, v1 *yaml.Node, k2 string, v2 *yaml.Node) *yaml.Node {
	return &yaml.Node{Kind: yaml.MappingNode, Content: []*yaml.Node{str(k1), v1, str(k2), v2}}
}

func poolsNode(pools map[string]int) *yaml.Node {
	n := &yaml.Node{Kind: yaml.MappingNode}
	names := make([]string, 0, len(pools))
	for k := range pools {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		n.Content = append(n.Content, str(k), intNode(pools[k]))
	}
	return n
}

// modelNode renders a model with its keys in a readable order and cmd as a
// literal block, one flag group per line.
func modelNode(m NewModel) *yaml.Node {
	n := &yaml.Node{Kind: yaml.MappingNode}
	add := func(k string, v *yaml.Node) { n.Content = append(n.Content, str(k), v) }
	if m.Name != "" {
		add("name", str(m.Name))
	}
	if m.Description != "" {
		add("description", str(m.Description))
	}
	cmd := str(m.Cmd)
	cmd.Style = yaml.LiteralStyle
	add("cmd", cmd)
	if len(m.Env) > 0 {
		seq := &yaml.Node{Kind: yaml.SequenceNode}
		for _, e := range m.Env {
			s := str(e)
			s.Style = yaml.DoubleQuotedStyle
			seq.Content = append(seq.Content, s)
		}
		add("env", seq)
	}
	if len(m.Capacities) > 0 {
		add("capacities", poolsNode(m.Capacities))
	}
	return n
}
