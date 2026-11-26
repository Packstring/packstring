package langateway

import "testing"

func TestRoutingConflictsHonorsNonExclusiveGroups(t *testing.T) {
	conflicts, err := routingConflicts([]byte(`
models:
  a: {aliases: [alpha]}
  b: {}
  c: {}
groups:
  amd: {swap: true, exclusive: false, members: [a]}
  nvidia: {swap: false, exclusive: false, members: [b]}
  exclusive: {members: [c]}
`))
	if err != nil {
		t.Fatal(err)
	}
	if conflicts("alpha", "b") {
		t.Fatal("non-exclusive groups should coexist")
	}
	if !conflicts("a", "c") {
		t.Fatal("exclusive group should conflict")
	}
	if conflicts("a", "a") {
		t.Fatal("a model must not conflict with itself")
	}
}

func TestRoutingConflictsHonorsCapacityPools(t *testing.T) {
	conflicts, err := routingConflicts([]byte(`
routing:
  router:
    use: capacity
    settings:
      capacity:
        pools: {gpu0: 10, gpu1: 10}
models:
  a: {capacities: {gpu0: 6}}
  b: {capacities: {gpu0: 5}}
  c: {capacities: {gpu1: 5}}
`))
	if err != nil {
		t.Fatal(err)
	}
	if !conflicts("a", "b") {
		t.Fatal("over-capacity models should conflict")
	}
	if conflicts("a", "c") {
		t.Fatal("models on separate pools should coexist")
	}
}

func TestRoutingCapacityChecksAllLoadedModels(t *testing.T) {
	rules, err := newRoutingRules([]byte(`
routing:
  router:
    use: capacity
    settings:
      capacity:
        pools: {gpu0: 10}
models:
  a: {capacities: {gpu0: 4}}
  b: {capacities: {gpu0: 4}}
  c: {capacities: {gpu0: 4}}
`))
	if err != nil {
		t.Fatal(err)
	}
	if rules.canLoad("c", []string{"a", "b"}) {
		t.Fatal("capacity check ignored the complete loaded set")
	}
}
