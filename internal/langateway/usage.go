package langateway

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const usageDaysKept = 90

// Usage is the usage reported by one OpenAI-compatible response. A nil token
// means that response did not report that token count.
type Usage struct {
	PromptTokens    *int64
	GeneratedTokens *int64
}

// ModelUsage is the current local-day total for one model and key. Token
// totals are what responses reported; TokensPartial means at least one
// response reported no usage, so the true total is higher.
type ModelUsage struct {
	Model           string `json:"model"`
	Requests        int    `json:"requests"`
	PromptTokens    *int64 `json:"promptTokens,omitempty"`
	GeneratedTokens *int64 `json:"generatedTokens,omitempty"`
	TokensPartial   bool   `json:"tokensPartial,omitempty"`
}

// KeyUsage is additive status data. It never contains a request body.
type KeyUsage struct {
	KeyID           string       `json:"keyId"`
	Label           string       `json:"label"`
	Day             string       `json:"day"`
	Requests        int          `json:"requests"`
	PromptTokens    *int64       `json:"promptTokens,omitempty"`
	GeneratedTokens *int64       `json:"generatedTokens,omitempty"`
	TokensPartial   bool         `json:"tokensPartial,omitempty"`
	Models          []ModelUsage `json:"models,omitempty"`
}

type usageCount struct {
	Requests             int   `json:"requests"`
	PromptTokens         int64 `json:"promptTokens"`
	GeneratedTokens      int64 `json:"generatedTokens"`
	PromptTokensKnown    bool  `json:"promptTokensKnown"`
	GeneratedTokensKnown bool  `json:"generatedTokensKnown"`
}

type usageKey struct {
	Label  string                `json:"label"`
	Models map[string]usageCount `json:"models"`
}

type usageFile struct {
	Days map[string]map[string]usageKey `json:"days"`
}

type usageTicket struct {
	keyID string
	label string
	model string
	day   string
}

// UsageStore persists small, body-free daily counters for one gateway.
type UsageStore struct {
	mu   sync.Mutex
	path string
	now  func() time.Time
	data usageFile
}

func NewUsageStore(path string) (*UsageStore, error) {
	return NewUsageStoreWithNow(path, time.Now)
}

func NewUsageStoreWithNow(path string, now func() time.Time) (*UsageStore, error) {
	if now == nil {
		now = time.Now
	}
	s := &UsageStore{path: path, now: now, data: usageFile{Days: map[string]map[string]usageKey{}}}
	if path == "" {
		return s, nil
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if len(b) > 0 {
		if err := json.Unmarshal(b, &s.data); err != nil {
			return nil, fmt.Errorf("read LAN usage: %w", err)
		}
	}
	if s.data.Days == nil {
		s.data.Days = map[string]map[string]usageKey{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pruneLocked(dayFor(now())) {
		if err := s.saveLocked(); err != nil {
			return nil, err
		}
	}
	return s, nil
}

func dayFor(t time.Time) string { return t.Local().Format("2006-01-02") }

func (s *UsageStore) RecordRequest(keyID, label, model string, now time.Time) (usageTicket, error) {
	keyID = strings.TrimSpace(keyID)
	model = strings.TrimSpace(model)
	ticket := usageTicket{keyID: keyID, label: safeLabel(label), model: model, day: dayFor(now)}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked(ticket.day)
	keys := s.data.Days[ticket.day]
	if keys == nil {
		keys = map[string]usageKey{}
		s.data.Days[ticket.day] = keys
	}
	key := keys[keyID]
	if key.Models == nil {
		key.Models = map[string]usageCount{}
	}
	key.Label = ticket.label
	count, exists := key.Models[model]
	if !exists {
		count.PromptTokensKnown = true
		count.GeneratedTokensKnown = true
	}
	count.Requests++
	key.Models[model] = count
	keys[keyID] = key
	if err := s.saveLocked(); err != nil {
		return ticket, err
	}
	return ticket, nil
}

// Finish adds only the response's reported usage. A missing usage object
// leaves both token totals unknown, without estimating them.
func (s *UsageStore) Finish(ticket usageTicket, usage *Usage) {
	s.mu.Lock()
	defer s.mu.Unlock()
	keys := s.data.Days[ticket.day]
	if keys == nil {
		return
	}
	key := keys[ticket.keyID]
	if key.Models == nil {
		return
	}
	count := key.Models[ticket.model]
	// Always add what was reported; a missing report only marks the total as
	// partial. Dropping later counts would let one unreported response
	// switch off the daily token limit.
	if usage == nil || usage.PromptTokens == nil {
		count.PromptTokensKnown = false
	} else if *usage.PromptTokens > 0 {
		count.PromptTokens += *usage.PromptTokens
	}
	if usage == nil || usage.GeneratedTokens == nil {
		count.GeneratedTokensKnown = false
	} else if *usage.GeneratedTokens > 0 {
		count.GeneratedTokens += *usage.GeneratedTokens
	}
	key.Models[ticket.model] = count
	keys[ticket.keyID] = key
	_ = s.saveLocked()
}

func (s *UsageStore) Snapshot(now time.Time) []KeyUsage {
	s.mu.Lock()
	defer s.mu.Unlock()
	today := dayFor(now)
	keys := s.data.Days[today]
	var out []KeyUsage
	for keyID, key := range keys {
		item := KeyUsage{KeyID: keyID, Label: key.Label, Day: today, PromptTokens: new(int64), GeneratedTokens: new(int64)}
		models := make([]string, 0, len(key.Models))
		for model := range key.Models {
			models = append(models, model)
		}
		sort.Strings(models)
		for _, model := range models {
			count := key.Models[model]
			item.Requests += count.Requests
			prompt, generated := count.PromptTokens, count.GeneratedTokens
			partial := !count.PromptTokensKnown || !count.GeneratedTokensKnown
			modelUsage := ModelUsage{Model: model, Requests: count.Requests, PromptTokens: &prompt, GeneratedTokens: &generated, TokensPartial: partial}
			*item.PromptTokens += prompt
			*item.GeneratedTokens += generated
			item.TokensPartial = item.TokensPartial || partial
			item.Models = append(item.Models, modelUsage)
		}
		out = append(out, item)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].KeyID < out[j].KeyID })
	return out
}

// TotalTokens is today's reported prompt plus generated tokens for a key.
// Responses without usage add nothing, so it is a lower bound.
func (s *UsageStore) TotalTokens(keyID string, now time.Time) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	var total int64
	for _, count := range s.data.Days[dayFor(now)][keyID].Models {
		total += count.PromptTokens + count.GeneratedTokens
	}
	return total
}

func (s *UsageStore) pruneLocked(today string) bool {
	cutoff, err := time.ParseInLocation("2006-01-02", today, time.Local)
	if err != nil {
		return false
	}
	cutoff = cutoff.AddDate(0, 0, -(usageDaysKept - 1))
	changed := false
	for day := range s.data.Days {
		date, err := time.ParseInLocation("2006-01-02", day, time.Local)
		if err != nil || date.Before(cutoff) {
			delete(s.data.Days, day)
			changed = true
		}
	}
	return changed
}

func (s *UsageStore) saveLocked() error {
	if s.path == "" {
		return nil
	}
	b, err := json.MarshalIndent(s.data, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".lan-usage-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	// Safety net; the explicit Close below still reports write errors.
	defer tmp.Close()
	keep := false
	defer func() {
		if !keep {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, s.path); err != nil {
		return err
	}
	keep = true
	return nil
}
