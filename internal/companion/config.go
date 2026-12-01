// Package companion contains pure llama-swap companion decisions. It does
// not know about Wails, files, or the live supervisor.
package companion

import (
	"crypto/sha256"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

const (
	PeersVersion   = 276
	FitVersion     = 273
	MetricsVersion = 278
)

type Placement struct {
	ModelID     string
	ModelFile   string
	LocalTarget string
	PeerTargets []string
}

type WorkloadProfile struct {
	Name        string
	Description string
	ModelIDs    []string
}

type Selector struct {
	ID          string
	Name        string
	Description string
	Strategy    string
	Targets     []string
	Spillover   int
}

// Selectors emits the two selector strategies that Packstring can derive
// without guessing at llama-swap's routing state:
//   - fit for two or more local entries using the same model file
//   - spillover for a local entry followed by a peer serving the same model
//
// Placement order is intentional: callers provide Packstring's lane
// preference order and it becomes the selector preference order.
func Selectors(placements []Placement) []Selector {
	type localGroup struct {
		file    string
		targets []string
	}
	groups := map[string]*localGroup{}
	var groupOrder []string
	seenLocal := map[string]bool{}
	for _, p := range placements {
		id := strings.TrimSpace(p.ModelID)
		if id == "" || seenLocal[id] {
			continue
		}
		seenLocal[id] = true
		file := strings.ToLower(strings.TrimSpace(p.ModelFile))
		// Windows accepts either slash, so one file can be written two ways.
		file = strings.ReplaceAll(file, "\\", "/")
		if file == "" {
			continue
		}
		g := groups[file]
		if g == nil {
			g = &localGroup{file: file}
			groups[file] = g
			groupOrder = append(groupOrder, file)
		}
		g.targets = append(g.targets, id)
	}
	out := make([]Selector, 0, len(groups)+len(placements))
	usedIDs := map[string]bool{}
	for _, file := range groupOrder {
		g := groups[file]
		if len(g.targets) < 2 {
			continue
		}
		selector := selectorID("fit", g.targets[0])
		if usedIDs[selector] {
			sum := sha256.Sum256([]byte(file))
			selector += "-" + fmt.Sprintf("%x", sum[:4])
		}
		usedIDs[selector] = true
		out = append(out, Selector{ID: selector, Name: g.targets[0], Strategy: "fit", Targets: g.targets})
	}
	for _, p := range placements {
		local := strings.TrimSpace(p.LocalTarget)
		if local == "" {
			local = strings.TrimSpace(p.ModelID)
		}
		if local == "" {
			continue
		}
		targets := []string{local}
		for _, target := range p.PeerTargets {
			target = strings.TrimSpace(target)
			if target != "" && !contains(targets, target) {
				targets = append(targets, target)
			}
		}
		if len(targets) < 2 {
			continue
		}
		selector := selectorID("spillover", local)
		if usedIDs[selector] {
			sum := sha256.Sum256([]byte(local + "\x00" + strings.Join(targets[1:], "\x00")))
			selector += "-" + fmt.Sprintf("%x", sum[:4])
		}
		usedIDs[selector] = true
		out = append(out, Selector{ID: selector, Name: local, Strategy: "spillover", Targets: targets, Spillover: 4})
	}
	return out
}

// EmitSelectors is a deterministic YAML fragment for the selectors mapping.
func EmitSelectors(selectors []Selector) string {
	var b strings.Builder
	b.WriteString("selectors:\n")
	for _, s := range sortedSelectors(selectors) {
		b.WriteString("  ")
		b.WriteString(yamlKey(s.ID))
		b.WriteString(":\n    strategy: ")
		b.WriteString(yamlString(s.Strategy))
		b.WriteString("\n    targets:\n")
		for _, target := range s.Targets {
			b.WriteString("      - ")
			b.WriteString(yamlString(target))
			b.WriteByte('\n')
		}
		if s.Strategy == "spillover" && s.Spillover > 0 {
			b.WriteString("    settings:\n      spillover: ")
			b.WriteString(strconv.Itoa(s.Spillover))
			b.WriteByte('\n')
		}
		if s.Name != "" {
			b.WriteString("    name: ")
			b.WriteString(yamlString(s.Name))
			b.WriteByte('\n')
		}
		if s.Description != "" {
			b.WriteString("    description: ")
			b.WriteString(yamlString(s.Description))
			b.WriteByte('\n')
		}
	}
	return b.String()
}

func Supports(version string, minimum int) bool {
	version = strings.TrimSpace(strings.TrimLeft(version, "vV"))
	if version == "" {
		return false
	}
	n := version
	if i := strings.IndexFunc(n, func(r rune) bool { return r < '0' || r > '9' }); i >= 0 {
		n = n[:i]
	}
	got, err := strconv.Atoi(n)
	return err == nil && got >= minimum
}

func Need(version string, minimum int) string {
	return fmt.Sprintf("needs llama-swap v%d or newer", minimum)
}

func selectorID(strategy, id string) string { return "packstring-" + strategy + "-" + slug(id) }

func slug(value string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(value) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	return strings.Trim(b.String(), "-")
}

func yamlKey(value string) string { return yamlString(value) }

func yamlString(value string) string { return strconv.Quote(value) }

func sortedSelectors(in []Selector) []Selector {
	out := append([]Selector(nil), in...)
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}
