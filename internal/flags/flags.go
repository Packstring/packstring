package flags

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Flag is one option from llama-server's help output.
type Flag struct {
	Names       []string `json:"names"`
	Name        string   `json:"name"` // canonical spelling, the first name
	Aliases     []string `json:"aliases"`
	TakesValue  bool     `json:"takesValue"`
	Type        string   `json:"type"`
	Default     string   `json:"default"`
	EnvVar      string   `json:"envVar"`
	Description string   `json:"description"`
}

// Catalogue is the set of options supported by one llama-server build.
// A nil or empty catalogue means that the build could not be checked.
type Catalogue []Flag

// Has reports whether name is one of the catalogue's spellings.
func (c Catalogue) Has(name string) bool {
	name = strings.TrimSpace(strings.SplitN(name, "=", 2)[0])
	for _, f := range c {
		for _, n := range f.Names {
			if n == name {
				return true
			}
		}
	}
	return false
}

var flagNameRE = regexp.MustCompile(`^--?[A-Za-z][A-Za-z0-9_-]*$`)

// Parse reads the text printed by llama-server --help. Help is formatted as a
// two-column listing, so continuation lines are joined onto the preceding
// option rather than being parsed as independent options.
func Parse(help string) Catalogue {
	var out Catalogue
	var current *Flag
	var desc []string

	flush := func() {
		if current == nil {
			return
		}
		text := strings.TrimSpace(strings.Join(desc, " "))
		if m := envRE.FindStringSubmatch(text); m != nil {
			current.EnvVar = m[1]
			text = strings.TrimSpace(envRE.ReplaceAllString(text, ""))
		}
		if m := defaultRE.FindStringSubmatch(text); m != nil {
			current.Default = strings.TrimSpace(m[1])
		}
		current.Description = text
		out = append(out, *current)
		current = nil
		desc = nil
	}

	// Split rather than bufio.Scanner: the text is already in memory, and a
	// Scanner fails on lines over 64 KB.
	for _, line := range strings.Split(help, "\n") {
		line = strings.TrimRight(line, "\r") // also "\r\r\n" from a double CRLF conversion
		names, value, description, ok := parseFlagLine(line)
		if ok {
			flush()
			current = &Flag{Name: names[0], Names: names, Aliases: names[1:], TakesValue: value != "", Type: value}
			desc = append(desc, description)
			continue
		}
		if current == nil {
			continue
		}
		if text := strings.TrimSpace(line); text != "" {
			desc = append(desc, text)
		} else {
			flush()
		}
	}
	flush()
	return out
}

var (
	envRE     = regexp.MustCompile(`\(env:\s*([A-Za-z_][A-Za-z0-9_]*)\)`)
	defaultRE = regexp.MustCompile(`\(default:\s*([^)]*)\)`)
)

// parseFlagLine separates the option column from its description. The help
// output uses one space before a value placeholder and at least two before the
// description; aliases are comma-separated and begin with another dash.
func parseFlagLine(line string) (names []string, value, description string, ok bool) {
	line = strings.TrimLeft(line, " \t")
	if line == "" || !strings.HasPrefix(line, "-") {
		return nil, "", "", false
	}
	i := 0
	for {
		start := i
		for i < len(line) && line[i] != ' ' && line[i] != '\t' && line[i] != ',' {
			i++
		}
		name := line[start:i]
		if !flagNameRE.MatchString(name) {
			return nil, "", "", false
		}
		names = append(names, name)
		if i < len(line) && line[i] == ',' {
			i++
		}
		spaceStart := i
		for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
			i++
		}
		spaces := i - spaceStart
		if i >= len(line) {
			return names, "", "", true
		}
		if line[i] == '-' {
			continue
		}
		if spaces <= 1 {
			start = i
			for i < len(line) && line[i] != ' ' && line[i] != '\t' {
				i++
			}
			value = line[start:i]
			spaceStart = i
			for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
				i++
			}
			if i < len(line) {
				description = strings.TrimSpace(line[i:])
			}
			return names, value, description, true
		}
		description = strings.TrimSpace(line[i:])
		return names, "", description, true
	}
}

// Unknown returns option-looking arguments that are absent from c. The first
// argument may be the executable; it is ignored because it does not start
// with a dash. Numeric negative values such as -1 are not options.
func Unknown(args []string, c Catalogue) []string {
	if len(c) == 0 {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			break
		}
		if !strings.HasPrefix(a, "-") || a == "-" || isNumber(a) { // "-" means stdin/stdout
			continue
		}
		name := strings.SplitN(a, "=", 2)[0]
		if c.Has(name) {
			if !strings.Contains(a, "=") && takesValue(c, name) && i+1 < len(args) {
				i++
			}
			continue
		}
		if !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	return out
}

func takesValue(c Catalogue, name string) bool {
	for _, f := range c {
		if f.TakesValue {
			for _, n := range f.Names {
				if n == name {
					return true
				}
			}
		}
	}
	return false
}

func isNumber(s string) bool {
	_, err := strconv.ParseFloat(s, 64)
	return err == nil
}

// ExecFunc runs a llama-server help command. It is injectable so cache tests
// do not need a real GPU build or a platform-specific executable.
type ExecFunc func(context.Context, string, []string) ([]byte, error)

// Cache remembers a catalogue until the binary's size or modification time
// changes. Environment is part of the key because backend DLL search paths can
// change what a configured build reports.
type Cache struct {
	mu      sync.Mutex
	entries map[string]cacheEntry
	Exec    ExecFunc
}

type cacheEntry struct {
	mod  time.Time
	size int64
	cat  Catalogue
	err  error
}

// List returns the help catalogue for binary, running it with a ten-second
// timeout on a cache miss.
func (c *Cache) List(ctx context.Context, binary string, env []string) (Catalogue, error) {
	if p, err := exec.LookPath(binary); err == nil { // a bare name found on PATH
		binary = p
	}
	st, err := os.Stat(binary)
	if err != nil {
		return nil, err
	}
	key := binary + "\x00" + strings.Join(env, "\x00")
	c.mu.Lock()
	if e, ok := c.entries[key]; ok && e.mod.Equal(st.ModTime()) && e.size == st.Size() {
		c.mu.Unlock()
		return e.cat, e.err
	}
	c.mu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	run := c.Exec
	if run == nil {
		run = execHelp
	}
	out, err := run(ctx, binary, env)
	cat := Parse(string(out))
	if err != nil && len(cat) == 0 {
		err = fmt.Errorf("--help: %w", err)
	}
	c.mu.Lock()
	if c.entries == nil {
		c.entries = map[string]cacheEntry{}
	}
	c.entries[key] = cacheEntry{mod: st.ModTime(), size: st.Size(), cat: cat, err: err}
	c.mu.Unlock()
	return cat, err
}

func execHelp(ctx context.Context, binary string, env []string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, binary, "--help")
	if len(env) > 0 {
		cmd.Env = append(os.Environ(), env...)
	}
	hideWindow(cmd)
	return cmd.CombinedOutput()
}
