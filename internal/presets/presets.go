// Package presets contains the llama-server settings that Packstring can
// reuse without knowing anything about the host platform.
package presets

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// Option is one llama-server option. HasValue distinguishes a flag such as
// --jinja from an option whose value happens to be the empty string.
type Option struct {
	Flag     string `json:"flag"`
	Value    string `json:"value,omitempty"`
	HasValue bool   `json:"hasValue"`
}

// Preset is a named, reusable set of llama-server options.
type Preset struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	ModelPath   string   `json:"modelPath,omitempty"` // empty means usable for every model
	Options     []Option `json:"options"`
	BuiltIn     bool     `json:"builtIn"`
}

var (
	ErrBuiltIn  = errors.New("built-in presets cannot be changed")
	ErrNotFound = errors.New("preset not found")
)

type optionSpec struct {
	canonical string
	aliases   []string
	value     bool
}

// These are the settings Packstring can safely overlay. Device, split, model
// and port deliberately do not appear here: placement owns them. GPU layers
// are tuneable runtime settings, so they are safe when the preset is scoped to
// a model (and remain useful in the general preset picker too).
var optionSpecs = []optionSpec{
	// Aliases are exactly those llama-server's --help lists (see
	// TestSpecsMatchRealHelp). Guessing is dangerous: -t is --threads and -l is
	// --logit-bias, not --temp and --repeat-last-n.
	{canonical: "--ctx-size", aliases: []string{"-c"}, value: true},
	{canonical: "--batch-size", aliases: []string{"-b"}, value: true},
	{canonical: "--ubatch-size", aliases: []string{"-ub"}, value: true},
	{canonical: "--cache-type-k", aliases: []string{"-ctk"}, value: true},
	{canonical: "--cache-type-v", aliases: []string{"-ctv"}, value: true},
	{canonical: "--flash-attn", aliases: []string{"-fa"}, value: true},
	{canonical: "--gpu-layers", aliases: []string{"-ngl", "--n-gpu-layers"}, value: true},
	{canonical: "--n-cpu-moe", aliases: []string{"-ncmoe"}, value: true},
	{canonical: "--threads", aliases: []string{"-t"}, value: true},
	{canonical: "--temp", aliases: []string{"--temperature"}, value: true},
	{canonical: "--top-k", value: true},
	{canonical: "--top-p", value: true},
	{canonical: "--min-p", value: true},
	{canonical: "--typical-p", aliases: []string{"--typical"}, value: true},
	{canonical: "--repeat-last-n", value: true},
	{canonical: "--repeat-penalty", value: true},
	{canonical: "--presence-penalty", value: true},
	{canonical: "--frequency-penalty", value: true},
	{canonical: "--dry-multiplier", value: true},
	{canonical: "--dry-base", value: true},
	{canonical: "--dry-allowed-length", value: true},
	{canonical: "--dry-penalty-last-n", value: true},
	{canonical: "--seed", aliases: []string{"-s"}, value: true},
	{canonical: "--parallel", aliases: []string{"-np"}, value: true},
	// Not --no-jinja: FromCommand would record it as --jinja. llama-server
	// applies flags in order, so an appended --jinja still wins.
	{canonical: "--jinja", value: false},
	{canonical: "--embeddings", aliases: []string{"--embedding"}, value: false},
	{canonical: "--pooling", value: true},
	{canonical: "--rope-scaling", value: true},
	{canonical: "--rope-freq-base", value: true},
	{canonical: "--rope-freq-scale", value: true},
}

var specsByFlag = func() map[string]optionSpec {
	m := make(map[string]optionSpec)
	for _, s := range optionSpecs {
		m[s.canonical] = s
		for _, alias := range s.aliases {
			m[alias] = s
		}
	}
	return m
}()

// BuiltIns returns a fresh copy of the built-in presets.
func BuiltIns() []Preset {
	// Contexts stay useful on ordinary cards, KV compression leaves room for
	// the desktop, and parallelism is modest so one request remains responsive.
	return clonePresets([]Preset{
		{Name: "Chat", Description: "Balanced chat defaults", BuiltIn: true, Options: []Option{
			value("--ctx-size", "8192"), value("--cache-type-k", "f16"), value("--cache-type-v", "f16"),
			value("--flash-attn", "on"), value("--temp", "0.7"), value("--top-p", "0.9"),
			value("--repeat-penalty", "1.1"), value("--parallel", "1"), flag("--jinja"),
		}},
		{Name: "Coding", Description: "Steadier output for code", BuiltIn: true, Options: []Option{
			value("--ctx-size", "16384"), value("--cache-type-k", "q8_0"), value("--cache-type-v", "q8_0"),
			value("--flash-attn", "on"), value("--temp", "0.2"), value("--top-p", "0.9"),
			value("--parallel", "2"), flag("--jinja"),
		}},
		{Name: "Research / long context", Description: "More context with conservative sampling", BuiltIn: true, Options: []Option{
			value("--ctx-size", "32768"), value("--cache-type-k", "q8_0"), value("--cache-type-v", "q8_0"),
			value("--flash-attn", "on"), value("--temp", "0.5"), value("--top-p", "0.95"),
			value("--parallel", "2"), flag("--jinja"),
		}},
		{Name: "Tool calling", Description: "Predictable tool and JSON-oriented replies", BuiltIn: true, Options: []Option{
			value("--ctx-size", "16384"), value("--cache-type-k", "f16"), value("--cache-type-v", "f16"),
			value("--flash-attn", "on"), value("--temp", "0.2"), value("--top-p", "0.9"),
			value("--parallel", "2"), flag("--jinja"),
		}},
		{Name: "Embeddings", Description: "Embedding responses instead of chat text", BuiltIn: true, Options: []Option{
			value("--ctx-size", "8192"), value("--cache-type-k", "q8_0"), value("--cache-type-v", "q8_0"),
			value("--flash-attn", "on"), flag("--embeddings"),
		}},
	})
}

func value(flag, v string) Option { return Option{Flag: flag, Value: v, HasValue: true} }
func flag(flag string) Option     { return Option{Flag: flag} }

func clonePresets(in []Preset) []Preset {
	out := make([]Preset, len(in))
	for i, p := range in {
		out[i] = p
		out[i].Options = append([]Option(nil), p.Options...)
	}
	return out
}

func sameModelPath(a, b string) bool {
	if a == "" || b == "" {
		return a == b
	}
	return strings.EqualFold(strings.ReplaceAll(a, "\\", "/"), strings.ReplaceAll(b, "\\", "/"))
}

// Normalize validates options and stores their long flag names.
func Normalize(p Preset) (Preset, error) {
	p.Name = strings.TrimSpace(p.Name)
	if p.Name != "" && len([]rune(p.Name)) > 80 {
		return Preset{}, errors.New("preset name is too long")
	}
	seen := map[string]bool{}
	for i := range p.Options {
		s, ok := specsByFlag[strings.ToLower(strings.TrimSpace(p.Options[i].Flag))]
		if !ok {
			return Preset{}, fmt.Errorf("unsupported llama-server option %q", p.Options[i].Flag)
		}
		if seen[s.canonical] {
			return Preset{}, fmt.Errorf("preset repeats option %q", s.canonical)
		}
		seen[s.canonical] = true
		p.Options[i].Flag = s.canonical
		if !s.value && p.Options[i].HasValue {
			return Preset{}, fmt.Errorf("option %q does not take a value", s.canonical)
		}
		if s.value && !p.Options[i].HasValue {
			return Preset{}, fmt.Errorf("option %q needs a value", s.canonical)
		}
	}
	return p, nil
}

type commandArg struct {
	raw      string
	value    string
	flagRaw  string
	valueRaw string
	eq       bool
}

func tokenize(cmd string) []commandArg {
	var lines []string
	for _, line := range strings.Split(strings.ReplaceAll(cmd, "\r\n", "\n"), "\n") {
		if t := strings.TrimSpace(line); t != "" && !strings.HasPrefix(t, "#") {
			lines = append(lines, line)
		}
	}
	s := strings.Join(lines, " ")
	var out []commandArg
	for i := 0; i < len(s); {
		for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		if i == len(s) {
			break
		}
		start := i
		var b strings.Builder
		var quote byte
		for i < len(s) {
			c := s[i]
			if quote != 0 {
				if c == quote {
					quote = 0
				} else {
					b.WriteByte(c)
				}
				i++
				continue
			}
			if c == '\'' || c == '"' {
				quote = c
				i++
				continue
			}
			if c == ' ' || c == '\t' {
				break
			}
			b.WriteByte(c)
			i++
		}
		raw := s[start:i]
		arg := commandArg{raw: raw, value: b.String()}
		if eq := strings.IndexByte(arg.value, '='); eq > 0 && strings.HasPrefix(arg.value, "-") {
			arg.eq = true
			arg.flagRaw = raw[:strings.IndexByte(raw, '=')]
			arg.valueRaw = raw[strings.IndexByte(raw, '=')+1:]
		} else {
			arg.flagRaw = raw
		}
		out = append(out, arg)
	}
	return out
}

func isLikelyFlag(value string) bool {
	if !strings.HasPrefix(value, "-") || value == "-" {
		return false
	}
	if _, err := strconv.ParseFloat(value, 64); err == nil {
		return false // negative numeric values are option values
	}
	return true
}

func canonicalFlag(arg string) (optionSpec, bool) {
	flag := arg
	if i := strings.IndexByte(flag, '='); i >= 0 {
		flag = flag[:i]
	}
	s, ok := specsByFlag[strings.ToLower(flag)]
	return s, ok
}

func quoteLike(value, oldRaw string) string {
	if len(oldRaw) >= 2 && ((oldRaw[0] == '"' && oldRaw[len(oldRaw)-1] == '"') || (oldRaw[0] == '\'' && oldRaw[len(oldRaw)-1] == '\'')) {
		return string(oldRaw[0]) + value + string(oldRaw[0])
	}
	if strings.ContainsAny(value, " \t") {
		return `"` + value + `"`
	}
	return value
}

// Apply overlays a preset on cmd. Existing aliases and equals syntax are
// retained, while missing options are appended in preset order.
func Apply(cmd string, p Preset) (string, error) {
	p, err := Normalize(p)
	if err != nil {
		return "", err
	}
	desired := make(map[string]Option, len(p.Options))
	for _, o := range p.Options {
		desired[o.Flag] = o
	}
	args := tokenize(cmd)
	found := map[string]bool{}
	out := make([]string, 0, len(args)+len(p.Options))
	for i := 0; i < len(args); i++ {
		s, ok := canonicalFlag(args[i].value)
		o, wanted := desired[s.canonical]
		if !ok || !wanted {
			out = append(out, args[i].raw)
			continue
		}
		if found[s.canonical] {
			if !args[i].eq && s.value && i+1 < len(args) && !isLikelyFlag(args[i+1].value) {
				i++
			}
			continue
		}
		found[s.canonical] = true
		arg := args[i]
		if arg.eq {
			if o.HasValue {
				out = append(out, arg.flagRaw+"="+quoteLike(o.Value, arg.valueRaw))
			} else {
				out = append(out, arg.flagRaw)
			}
			continue
		}
		out = append(out, arg.flagRaw)
		if !o.HasValue {
			if s.value && i+1 < len(args) && !isLikelyFlag(args[i+1].value) {
				i++ // remove the old value when a value-taking option is cleared
			}
			continue
		}
		if i+1 < len(args) && !isLikelyFlag(args[i+1].value) {
			out = append(out, quoteLike(o.Value, args[i+1].raw))
			i++
		} else {
			out = append(out, quoteLike(o.Value, ""))
		}
	}
	for _, o := range p.Options {
		if found[o.Flag] {
			continue
		}
		out = append(out, o.Flag)
		if o.HasValue {
			out = append(out, quoteLike(o.Value, ""))
		}
	}
	return strings.Join(out, " "), nil
}

// Without returns p minus the given options (canonical long names), for
// callers whose own form already sets them.
func Without(p Preset, flags ...string) Preset {
	p.Options = slices.DeleteFunc(slices.Clone(p.Options), func(o Option) bool {
		return slices.Contains(flags, o.Flag)
	})
	return p
}

// FromCommand extracts only preset-able options, using canonical long flags.
func FromCommand(cmd string) Preset {
	args := tokenize(cmd)
	var options []Option
	seen := map[string]bool{}
	for i := 0; i < len(args); i++ {
		s, ok := canonicalFlag(args[i].value)
		if !ok || seen[s.canonical] {
			continue
		}
		seen[s.canonical] = true
		o := Option{Flag: s.canonical}
		if args[i].eq && s.value {
			o.HasValue = true
			o.Value = args[i].value[strings.IndexByte(args[i].value, '=')+1:]
		} else if s.value && i+1 < len(args) && !isLikelyFlag(args[i+1].value) {
			o.HasValue = true
			o.Value = args[i+1].value
			i++
		} else if s.canonical == "--flash-attn" {
			// llama.cpp accepts bare -fa as the old spelling for on.
			o.HasValue = true
			o.Value = "on"
		} else if s.value {
			continue // a value option with nothing after it: not worth saving
		}
		options = append(options, o)
	}
	return Preset{Options: options}
}

// Store keeps user presets in one atomically-written JSON file.
type Store struct {
	mu     sync.Mutex
	path   string
	users  []Preset
	loaded bool
}

func NewStore(path string) *Store { return &Store{path: path} }

// Load reads user presets. A missing file is the normal first-run state.
func (s *Store) Load() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loadLocked()
}

func (s *Store) List() []Preset {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append(BuiltIns(), clonePresets(s.users)...)
}

// ListForModel keeps the built-in and general presets visible while adding
// only saved settings that belong to this model file.
func (s *Store) ListForModel(modelPath string) []Preset {
	s.mu.Lock()
	defer s.mu.Unlock()
	all := append(BuiltIns(), clonePresets(s.users)...)
	return slices.DeleteFunc(all, func(p Preset) bool { return p.ModelPath != "" && !sameModelPath(p.ModelPath, modelPath) })
}

func (s *Store) Save(p Preset) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.loaded {
		if err := s.loadLocked(); err != nil {
			return err
		}
	}
	if p.BuiltIn {
		return ErrBuiltIn
	}
	var err error
	p, err = Normalize(p)
	if err != nil {
		return err
	}
	if p.Name == "" {
		return errors.New("preset name is required")
	}
	for _, builtIn := range BuiltIns() {
		if strings.EqualFold(builtIn.Name, p.Name) {
			return ErrBuiltIn
		}
	}
	for i := range s.users {
		if strings.EqualFold(s.users[i].Name, p.Name) {
			next := clonePresets(s.users)
			next[i] = p
			if err := s.writeUsersLocked(next); err != nil {
				return err
			}
			s.users = next
			return nil
		}
	}
	next := append(clonePresets(s.users), p)
	if err := s.writeUsersLocked(next); err != nil {
		return err
	}
	s.users = next
	return nil
}

func (s *Store) Delete(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.loaded {
		if err := s.loadLocked(); err != nil {
			return err
		}
	}
	for i, p := range s.users {
		if strings.EqualFold(p.Name, strings.TrimSpace(name)) {
			next := append(clonePresets(s.users[:i]), s.users[i+1:]...)
			if err := s.writeUsersLocked(next); err != nil {
				return err
			}
			s.users = next
			return nil
		}
	}
	for _, p := range BuiltIns() {
		if strings.EqualFold(p.Name, strings.TrimSpace(name)) {
			return ErrBuiltIn
		}
	}
	return ErrNotFound
}

func (s *Store) Rename(oldName, newName string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.loaded {
		if err := s.loadLocked(); err != nil {
			return err
		}
	}
	for _, p := range BuiltIns() {
		if strings.EqualFold(p.Name, strings.TrimSpace(oldName)) {
			return ErrBuiltIn
		}
		if strings.EqualFold(p.Name, strings.TrimSpace(newName)) {
			return fmt.Errorf("preset %q already exists", newName)
		}
	}
	idx := -1
	for i, p := range s.users {
		if strings.EqualFold(p.Name, strings.TrimSpace(oldName)) {
			idx = i
		}
		if strings.EqualFold(p.Name, strings.TrimSpace(newName)) && !strings.EqualFold(oldName, newName) {
			return fmt.Errorf("preset %q already exists", newName)
		}
	}
	if idx < 0 {
		return ErrNotFound
	}
	candidate := s.users[idx]
	candidate.Name = strings.TrimSpace(newName)
	if candidate.Name == "" {
		return errors.New("preset name is required")
	}
	var err error
	candidate, err = Normalize(candidate)
	if err != nil {
		return err
	}
	next := clonePresets(s.users)
	next[idx] = candidate
	if err := s.writeUsersLocked(next); err != nil {
		return err
	}
	s.users = next
	return nil
}

func (s *Store) loadLocked() error {
	b, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		s.users, s.loaded = nil, true
		return nil
	}
	if err != nil {
		return err
	}
	var users []Preset
	if err := json.Unmarshal(b, &users); err != nil {
		// Move the damaged file aside, so saving a preset afterwards doesn't
		// silently overwrite presets the user might recover by hand.
		s.users, s.loaded = nil, true
		if mvErr := os.Rename(s.path, s.path+".bad"); mvErr != nil {
			return fmt.Errorf("read presets: %w (and couldn't move it aside: %v)", err, mvErr)
		}
		return fmt.Errorf("read presets: %w (moved to %s.bad)", err, filepath.Base(s.path))
	}
	// Skip a preset that no longer validates rather than all of them: the
	// next save rewrites the file from what's kept here.
	var bad []string
	kept := users[:0]
	for _, u := range users {
		u.BuiltIn = false
		n, err := Normalize(u)
		if err != nil {
			bad = append(bad, fmt.Sprintf("%q: %v", u.Name, err))
			continue
		}
		kept = append(kept, n)
	}
	s.users, s.loaded = kept, true
	if len(bad) > 0 {
		return fmt.Errorf("skipped presets: %s", strings.Join(bad, "; "))
	}
	return nil
}

func (s *Store) writeUsersLocked(users []Preset) error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(users, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	// os.Rename replaces an existing file on Windows too (MoveFileEx with
	// MOVEFILE_REPLACE_EXISTING), as configstore relies on.
	if err := os.Rename(tmp, s.path); err != nil {
		return err
	}
	return nil
}
