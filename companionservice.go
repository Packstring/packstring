package main

import (
	"errors"
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/packstring/packstring/internal/companion"
	"github.com/packstring/packstring/internal/configstore"
	"github.com/packstring/packstring/internal/lanes"
)

// CompanionService prepares a reviewed config diff. It never writes the
// llama-swap config itself; ConfigService.Save owns validation and backups.
type CompanionService struct {
	sup     *SupervisorService
	lanes   *LanesService
	config  *ConfigService
	catalog *CatalogService
}

func NewCompanionService(sup *SupervisorService, lanes *LanesService, config *ConfigService, catalog *CatalogService) *CompanionService {
	return &CompanionService{sup: sup, lanes: lanes, config: config, catalog: catalog}
}

// Preview builds selectors from local models and peer model listings. It only
// produces a reviewed config diff; ConfigService.Save remains the sole writer.
func (s *CompanionService) Preview() (ConfigPreview, error) {
	info := s.sup.Info()
	if !companion.Supports(info.Version, companion.FitVersion) {
		return ConfigPreview{}, errors.New(companion.Need(info.Version, companion.FitVersion))
	}
	if info.Config == "" {
		return ConfigPreview{}, errors.New("no config file: check Settings")
	}
	doc, err := configstore.New(info.Config).Load()
	if err != nil {
		return ConfigPreview{}, err
	}
	var catalog Catalog
	if s.catalog != nil {
		catalog, err = s.catalog.Get()
		if err != nil {
			return ConfigPreview{}, err
		}
	}
	text, notes, warnings, err := emitCompanionConfig(doc.Text, companionPlacements(s.lanes.Get(), catalog), workloadProfiles(s.sup.settings.get()))
	if err != nil {
		return ConfigPreview{}, err
	}
	return ConfigPreview{Current: doc.Text, Text: normalizeConfigText(text), BaseHash: doc.Hash, ID: "companion", Notes: notes, Warnings: warnings}, nil
}

func companionPlacements(view LanesView, catalog Catalog) []companion.Placement {
	local := map[string]bool{}
	var ordered []lanes.Model
	addLocal := func(model lanes.Model) {
		if model.ID != "" && !local[model.ID] {
			local[model.ID] = true
			ordered = append(ordered, model)
		}
	}
	for _, lane := range view.Lanes {
		for _, model := range lane.Models {
			addLocal(model)
		}
	}
	for _, group := range [][]lanes.Model{view.Split, view.Unpinned} {
		for _, model := range group {
			addLocal(model)
		}
	}
	placements := make([]companion.Placement, 0, len(ordered))
	for _, model := range ordered {
		p := companion.Placement{ModelID: model.ID, ModelFile: model.Cmd.Model, LocalTarget: model.ID}
		for _, model := range catalog.Models {
			if model.Source != "llama-swap-peer" || model.TargetID == "" || !sameCatalogModel(p.ModelID, model) {
				continue
			}
			p.PeerTargets = append(p.PeerTargets, model.TargetID)
		}
		placements = append(placements, p)
	}
	return placements
}

func sameCatalogModel(localID string, peer CatalogModel) bool {
	if strings.EqualFold(localID, peer.ID) {
		return true
	}
	for _, alias := range peer.Aliases {
		if strings.EqualFold(localID, alias) {
			return true
		}
	}
	return false
}

func workloadProfiles(set Settings) []companion.WorkloadProfile {
	out := make([]companion.WorkloadProfile, 0, len(set.Profiles))
	for _, profile := range set.Profiles {
		out = append(out, companion.WorkloadProfile{Name: profile.Name, Description: profile.Note, ModelIDs: append([]string(nil), profile.ModelIDs...)})
	}
	return out
}

func emitCompanionConfig(src string, placements []companion.Placement, profiles []companion.WorkloadProfile) (string, []string, []string, error) {
	var notes []string
	var warnings []string
	mode, err := configstore.RoutingMode(src)
	if err != nil {
		return "", nil, nil, err
	}
	selectors := companion.Selectors(placements)
	selectors, err = avoidSelectorModelCollisions(src, selectors)
	if err != nil {
		return "", nil, nil, err
	}
	var fit, spillover []companion.Selector
	for _, selector := range selectors {
		if selector.Strategy == "fit" {
			fit = append(fit, selector)
		} else if selector.Strategy == "spillover" {
			spillover = append(spillover, selector)
		}
	}
	if len(fit) > 0 && mode == "capacity" {
		src, err = addFragmentEntries(src, nil, companion.EmitSelectors(fit), "selectors", &warnings)
		if err != nil {
			return "", nil, nil, err
		}
		notes = append(notes, "Fit selectors use only local entries sharing a model file, in Packstring's lane preference order.")
	} else if len(fit) > 0 {
		warnings = append(warnings, "Fit selectors were not emitted because llama-swap is using the "+firstNonEmpty(mode, "default")+" router; fit selectors need the capacity router.")
	}
	if len(spillover) > 0 {
		src, err = addFragmentEntries(src, nil, companion.EmitSelectors(spillover), "selectors", &warnings)
		if err != nil {
			return "", nil, nil, err
		}
		notes = append(notes, "Spillover selectors try the local model first, then matching peer models with a four-request reservation.")
	}
	if len(profiles) > 0 {
		warnings = append(warnings, "Workload profiles were not emitted: Packstring profiles contain model membership, but no clear llama-swap pin mapping.")
	}
	if len(fit) == 0 && len(spillover) == 0 {
		warnings = append(warnings, "No compatible duplicate local model files or matching peers were found, so no selectors were added.")
	}
	return src, notes, warnings, nil
}

func avoidSelectorModelCollisions(src string, selectors []companion.Selector) ([]companion.Selector, error) {
	models, err := configstore.Models(src)
	if err != nil {
		return nil, err
	}
	reserved := map[string]bool{}
	for _, model := range models {
		reserved[model.ID] = true
		for _, alias := range model.Aliases {
			reserved[alias] = true
		}
	}
	for _, id := range mappingKeys(src, []string{"selectors"}) {
		reserved[id] = true
	}
	for _, selector := range selectors {
		for _, target := range selector.Targets {
			reserved[target] = true
		}
	}
	used := map[string]bool{}
	for i := range selectors {
		id := selectors[i].ID
		for reserved[id] || used[id] {
			id += "-selector"
		}
		selectors[i].ID = id
		used[id] = true
	}
	return selectors, nil
}

func mappingKeys(src string, path []string) []string {
	var doc yaml.Node
	if yaml.Unmarshal([]byte(src), &doc) != nil || len(doc.Content) == 0 {
		return nil
	}
	n := doc.Content[0]
	for _, part := range path {
		n = mappingChild(n, part)
		if n == nil {
			return nil
		}
	}
	if n.Kind != yaml.MappingNode {
		return nil
	}
	out := make([]string, 0, len(n.Content)/2)
	for i := 0; i+1 < len(n.Content); i += 2 {
		out = append(out, n.Content[i].Value)
	}
	return out
}

// addFragmentEntries adds only missing keys. It uses configstore's text
// splicer for every insertion, so comments and formatting outside generated
// entries survive. Existing keys are left for the raw editor and called out.
func addFragmentEntries(src string, parentPath []string, fragment, rootKey string, warnings *[]string) (string, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(fragment), &doc); err != nil || len(doc.Content) == 0 {
		return "", fmt.Errorf("companion fragment %s: %w", rootKey, err)
	}
	root := doc.Content[0]
	value := mappingChild(root, rootKey)
	if value == nil || value.Kind != yaml.MappingNode {
		return "", fmt.Errorf("companion fragment %s is not a mapping", rootKey)
	}
	var err error
	src, err = ensureMappingPath(src, parentPath, warnings)
	if err != nil {
		return "", err
	}
	path := append(append([]string(nil), parentPath...), rootKey)
	src, err = ensureMappingPath(src, path, warnings)
	if err != nil {
		return "", err
	}
	for i := 0; i+1 < len(value.Content); i += 2 {
		key, entry := value.Content[i].Value, value.Content[i+1]
		if mappingPathValue(src, append(path, key)) != nil {
			*warnings = append(*warnings, fmt.Sprintf("kept existing llama-swap %s.%s; review it in the raw editor", strings.Join(path, "."), key))
			continue
		}
		src, err = configstore.AddMapping(src, path, key, entry)
		if err != nil {
			return "", err
		}
	}
	return src, nil
}

func ensureMappingPath(src string, path []string, warnings *[]string) (string, error) {
	if len(path) == 0 || mappingPathValue(src, path) != nil {
		return src, nil
	}
	parent := path[:len(path)-1]
	var err error
	src, err = ensureMappingPath(src, parent, warnings)
	if err != nil {
		return "", err
	}
	return configstore.AddMapping(src, parent, path[len(path)-1], map[string]any{})
}

func mappingPathValue(src string, path []string) *yaml.Node {
	var doc yaml.Node
	if yaml.Unmarshal([]byte(src), &doc) != nil || len(doc.Content) == 0 {
		return nil
	}
	n := doc.Content[0]
	for _, part := range path {
		n = mappingChild(n, part)
		if n == nil {
			return nil
		}
	}
	return n
}

func mappingChild(n *yaml.Node, key string) *yaml.Node {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i+1]
		}
	}
	return nil
}
