package configstore

import (
	"errors"
	"strings"
	"testing"
)

const starter = `# llama-swap configuration, created by Packstring.
# Edit by hand or from Packstring; comments are preserved.

healthCheckTimeout: 300

models: {}
`

func cudaModel(id string) NewModel {
	return NewModel{
		ID:         id,
		Name:       "Decider 4B",
		Cmd:        "C:\\lms\\cuda12\\llama-server.exe --port ${PORT}\n-m C:\\m\\decider.gguf\n--device CUDA0 -ngl 999 -c 4096\n",
		Env:        []string{`PATH=C:\lms\vendor\cuda12;${env.PATH}`},
		Capacities: map[string]int{"rtx-4070-ti-super": 3100},
	}
}

func TestAddModelToStarter(t *testing.T) {
	pools := map[string]int{"rx-7900-xtx": 23500, "rtx-4070-ti-super": 15000}
	out, err := AddModel(starter, cudaModel("decider"), pools)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "# llama-swap configuration, created by Packstring.\n# Edit by hand") {
		t.Errorf("header comments lost:\n%s", out)
	}
	if mode, _ := RoutingMode(out); mode != "capacity" {
		t.Errorf("routing mode = %q\n%s", mode, out)
	}
	if got := CapacityPools(out); got["rx-7900-xtx"] != 23500 || got["rtx-4070-ti-super"] != 15000 {
		t.Errorf("pools = %v", got)
	}
	ms, err := Models(out)
	if err != nil || len(ms) != 1 {
		t.Fatalf("models = %+v, %v\n%s", ms, err, out)
	}
	m := ms[0]
	if m.ID != "decider" || m.Capacities["rtx-4070-ti-super"] != 3100 || len(m.Env) != 1 || !strings.Contains(m.Cmd, "--device CUDA0") {
		t.Errorf("model = %+v\n%s", m, out)
	}
	if probs := Validate([]byte(out)); len(probs) != 0 {
		t.Errorf("schema problems: %+v\n%s", probs, out)
	}

	// A second model reuses the pools and adds a missing one.
	pools["igpu"] = 400
	out2, err := AddModel(out, NewModel{ID: "chat", Cmd: "x --port ${PORT}", Capacities: map[string]int{"rx-7900-xtx": 10000}}, pools)
	if err != nil {
		t.Fatal(err)
	}
	if got := CapacityPools(out2); len(got) != 3 || got["igpu"] != 400 {
		t.Errorf("pools after second add = %v\n%s", got, out2)
	}
	if _, err := AddModel(out2, NewModel{ID: "chat", Cmd: "x"}, pools); err == nil {
		t.Error("duplicate id accepted")
	}
}

func TestAddModelRefusesGroupRouting(t *testing.T) {
	src := "models:\n  a:\n    cmd: x --port ${PORT}\ngroups:\n  g:\n    members: [a]\n"
	if _, err := AddModel(src, cudaModel("b"), map[string]int{"gpu": 1}); !errors.Is(err, ErrOtherRouter) {
		t.Errorf("err = %v, want ErrOtherRouter", err)
	}
}

func TestAddModelExistingRoutingSection(t *testing.T) {
	src := "models:\n  a:\n    cmd: x --port ${PORT}\nrouting:\n  router:\n    use: capacity\n"
	out, err := AddModel(src, cudaModel("b"), map[string]int{"gpu0": 1000})
	if err != nil {
		t.Fatal(err)
	}
	if got := CapacityPools(out); got["gpu0"] != 1000 {
		t.Errorf("pools = %v\n%s", got, out)
	}
}

func TestEnsurePoolsDoesNotOverwriteExistingCapacity(t *testing.T) {
	src := "routing:\n  router:\n    use: capacity\n    settings:\n      capacity:\n        pools:\n          gpu0: 100\n"
	out, err := EnsurePools(src, map[string]int{"gpu0": 999, "gpu1": 200})
	if err != nil {
		t.Fatal(err)
	}
	pools := CapacityPools(out)
	if pools["gpu0"] != 100 || pools["gpu1"] != 200 {
		t.Fatalf("pools = %v; existing pool was changed or new pool missing", pools)
	}
}
