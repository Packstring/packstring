package langateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"

	"gopkg.in/yaml.v3"
)

// HTTPConfigSource combines llama-swap's /running response with the routing
// rules in the config Packstring last wrote. It is deliberately conservative
// for routing engines the app cannot interpret yet.
type HTTPConfigSource struct {
	Upstream   string
	ConfigPath string
	Client     *http.Client
}

func (s *HTTPConfigSource) State(ctx context.Context) (RuntimeState, error) {
	client := s.Client
	if client == nil {
		client = http.DefaultClient
	}
	if strings.TrimSpace(s.Upstream) == "" {
		return RuntimeState{}, errors.New("llama-swap upstream is empty")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(s.Upstream, "/")+"/running", nil)
	if err != nil {
		return RuntimeState{}, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return RuntimeState{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return RuntimeState{}, fmt.Errorf("llama-swap /running: %s", resp.Status)
	}
	var body struct {
		Running []struct {
			Model string `json:"model"`
			State string `json:"state"`
		} `json:"running"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return RuntimeState{}, err
	}
	running := make(map[string]string, len(body.Running))
	for _, model := range body.Running {
		if model.Model != "" && (model.State == "ready" || model.State == "starting") {
			running[model.Model] = model.State
		}
	}
	conflicts := allConflict
	var canLoad func(string, []string) bool
	var canonical func(string) string
	if s.ConfigPath != "" {
		if text, err := os.ReadFile(s.ConfigPath); err == nil {
			if rules, parseErr := newRoutingRules(text); parseErr == nil {
				conflicts = rules.conflicts
				canLoad = rules.canLoad
				canonical = rules.canonical
			}
		}
	}
	return RuntimeState{Running: running, Conflicts: conflicts, CanLoad: canLoad, Canonical: canonical}, nil
}

func allConflict(requested, loaded string) bool { return requested != loaded }

type routingFile struct {
	Models  map[string]routingModel `yaml:"models"`
	Groups  map[string]routingGroup `yaml:"groups"`
	Routing routingRoot             `yaml:"routing"`
}

type routingModel struct {
	Aliases    []string       `yaml:"aliases"`
	Capacities map[string]int `yaml:"capacities"`
}

type routingGroup struct {
	Swap      *bool    `yaml:"swap"`
	Exclusive *bool    `yaml:"exclusive"`
	Members   []string `yaml:"members"`
}

type routingRoot struct {
	Router routingRouter `yaml:"router"`
}

type routingRouter struct {
	Use      string          `yaml:"use"`
	Settings routingSettings `yaml:"settings"`
}

type routingSettings struct {
	Capacity routingCapacity         `yaml:"capacity"`
	Groups   map[string]routingGroup `yaml:"groups"`
}

type routingCapacity struct {
	Pools map[string]int `yaml:"pools"`
}

type modelGroup struct {
	name      string
	swap      bool
	exclusive bool
}

type routingRules struct {
	models      map[string]routingModel
	aliases     map[string]string
	modelGroups map[string]modelGroup
	use         string
	pools       map[string]int
}

func routingConflicts(text []byte) (func(string, string) bool, error) {
	rules, err := newRoutingRules(text)
	if err != nil {
		return nil, err
	}
	return rules.conflicts, nil
}

func newRoutingRules(text []byte) (*routingRules, error) {
	var cfg routingFile
	if err := yaml.Unmarshal(text, &cfg); err != nil {
		return nil, err
	}
	groups := cfg.Groups
	if cfg.Routing.Router.Settings.Groups != nil {
		groups = cfg.Routing.Router.Settings.Groups
	}
	modelGroups := map[string]modelGroup{}
	for name, group := range groups {
		swap, exclusive := true, true
		if group.Swap != nil {
			swap = *group.Swap
		}
		if group.Exclusive != nil {
			exclusive = *group.Exclusive
		}
		for _, member := range group.Members {
			modelGroups[member] = modelGroup{name: name, swap: swap, exclusive: exclusive}
		}
	}
	aliases := map[string]string{}
	for id, model := range cfg.Models {
		aliases[id] = id
		for _, alias := range model.Aliases {
			aliases[alias] = id
		}
	}
	use := strings.ToLower(cfg.Routing.Router.Use)
	if use == "" {
		use = "group"
	}
	return &routingRules{models: cfg.Models, aliases: aliases, modelGroups: modelGroups, use: use, pools: cfg.Routing.Router.Settings.Capacity.Pools}, nil
}

func (r *routingRules) canonical(model string) string {
	if canonical, ok := r.aliases[model]; ok {
		return canonical
	}
	return model
}

func (r *routingRules) conflicts(requested, loaded string) bool {
	rq := r.canonical(requested)
	lk := r.canonical(loaded)
	if rq == lk {
		return false
	}
	switch r.use {
	case "capacity":
		return capacityConflict(r.models[rq].Capacities, r.models[lk].Capacities, r.pools)
	case "group":
		a, aok := r.modelGroups[rq]
		b, bok := r.modelGroups[lk]
		if !aok || !bok {
			return true
		}
		if a.name == b.name {
			return a.swap
		}
		return a.exclusive || b.exclusive
	default:
		return true
	}
}

func (r *routingRules) canLoad(requested string, loaded []string) bool {
	requested = r.canonical(requested)
	if len(loaded) == 0 {
		return true
	}
	if r.use != "capacity" {
		for _, model := range loaded {
			if r.conflicts(requested, model) {
				return false
			}
		}
		return true
	}
	used := map[string]int{}
	add := func(model string) {
		for pool, amount := range r.models[r.canonical(model)].Capacities {
			used[pool] += amount
		}
	}
	add(requested)
	for _, model := range loaded {
		add(model)
	}
	for pool, amount := range used {
		if limit, ok := r.pools[pool]; !ok || amount > limit {
			return false
		}
	}
	return true
}

func capacityConflict(a, b map[string]int, pools map[string]int) bool {
	for pool, limit := range pools {
		if a[pool]+b[pool] > limit {
			return true
		}
	}
	for pool := range a {
		if _, ok := pools[pool]; !ok && a[pool]+b[pool] > 0 {
			return true
		}
	}
	for pool := range b {
		if _, ok := pools[pool]; !ok && a[pool]+b[pool] > 0 {
			return true
		}
	}
	return false
}
