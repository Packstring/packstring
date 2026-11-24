package configstore

import (
	"errors"
	"strings"
	"testing"
)

const removeSrc = `# my llama-swap config
macros:
  vk: C:\llama\vk\llama-server.exe

models:
  # the big one
  chat:
    cmd: ${vk} -m chat.gguf --port ${PORT}
    ttl: 300
  embed:   # tiny
    cmd: |
      ${vk} -m embed.gguf
      --port ${PORT}

  coder:
    cmd: ${vk} -m coder.gguf --port ${PORT}

groups:
  daily:
    swap: true
    members:
      - chat
      - coder
  side:
    members:
      - embed
`

func TestRemoveModelKeepsTheRest(t *testing.T) {
	out, err := RemoveModel(removeSrc, "embed")
	if err != nil {
		t.Fatal(err)
	}
	for _, gone := range []string{"embed:", "embed.gguf", "- embed"} {
		if strings.Contains(out, gone) {
			t.Errorf("still has %q:\n%s", gone, out)
		}
	}
	for _, kept := range []string{"# my llama-swap config", "# the big one", "  chat:\n", "  coder:\n", "      - chat\n      - coder\n", "ttl: 300"} {
		if !strings.Contains(out, kept) {
			t.Errorf("lost %q:\n%s", kept, out)
		}
	}
}

func TestRemoveModelFromGroupMembers(t *testing.T) {
	out, err := RemoveModel(removeSrc, "chat")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "    members:\n      - coder\n") || strings.Contains(out, "- chat") {
		t.Errorf("group not updated:\n%s", out)
	}
}

func TestRemoveLastModelLeavesEmptyMapping(t *testing.T) {
	src := "models:   # all of them\n  only:\n    cmd: x --port ${PORT}\n"
	out, err := RemoveModel(src, "only")
	if err != nil {
		t.Fatal(err)
	}
	if out != "models: {}   # all of them\n" {
		t.Errorf("got %q", out)
	}
}

func TestRemoveModelRefusesUnsafeAndMissing(t *testing.T) {
	if _, err := RemoveModel(removeSrc, "nope"); err == nil {
		t.Error("removing a missing model should fail")
	}
	flow := "models:\n  a:\n    cmd: x\ngroups:\n  g:\n    members: [a]\n"
	if _, err := RemoveModel(flow, "a"); !errors.Is(err, ErrUnsafeEdit) {
		t.Errorf("flow-style members: err = %v, want ErrUnsafeEdit", err)
	}
	inline := "models: {a: {cmd: x}}\n"
	if _, err := RemoveModel(inline, "a"); !errors.Is(err, ErrUnsafeEdit) {
		t.Errorf("flow-style models: err = %v, want ErrUnsafeEdit", err)
	}
}
