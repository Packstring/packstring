// Package history contains the llama-swap activity wire types and the small
// Packstring-owned history store.
package history

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"time"
)

// Tokens is the timing data reported by llama-swap for a completed request.
type Tokens struct {
	CacheTokens     int64   `json:"cache_tokens"`
	DraftTokens     int64   `json:"draft_tokens"`
	DraftAccTokens  int64   `json:"draft_acc_tokens"`
	InputTokens     int64   `json:"input_tokens"`
	OutputTokens    int64   `json:"output_tokens"`
	ReasoningTokens int64   `json:"reasoning_tokens"`
	PromptPerSecond float64 `json:"prompt_per_second"`
	TokensPerSecond float64 `json:"tokens_per_second"`
}

// Activity is the body of one /api/metrics/activity row. Metadata is used
// only to recover the optional LAN session label; it is not stored by the app.
type Activity struct {
	ID             int64          `json:"id"`
	Timestamp      time.Time      `json:"timestamp"`
	Src            string         `json:"src"`
	Model          string         `json:"model"`
	Task           string         `json:"task"`
	Route          string         `json:"route"`
	RequestPath    string         `json:"req_path"`
	ResponseType   string         `json:"resp_content_type"`
	ResponseStatus int            `json:"resp_status_code"`
	Tokens         Tokens         `json:"tokens"`
	DurationMS     float64        `json:"duration_ms"`
	CaptureID      string         `json:"capture_id"`
	HasCapture     bool           `json:"has_capture"`
	ClientLabel    string         `json:"client_label,omitempty"`
	Metadata       map[string]any `json:"metadata"`
}

// ActivityPage is the paginated response from llama-swap v274.
type ActivityPage struct {
	Data       []Activity `json:"data"`
	Page       int        `json:"page"`
	Limit      int        `json:"limit"`
	Total      int        `json:"total"`
	TotalPages int        `json:"total_pages"`
}

// Event is one decoded /api/events message.
type Event struct {
	Type string          `json:"type"`
	Data json.RawMessage `json:"data"`
}

// ModelStatus is the model state shape sent inside a modelStatus event.
type ModelStatus struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	State string `json:"state"`
}

// Transition is stored separately from activity rows so request/load links
// can be reconstructed after Packstring or llama-swap restarts.
type Transition struct {
	RunID string    `json:"run_id"`
	At    time.Time `json:"at"`
	ID    string    `json:"id"`
	Name  string    `json:"name"`
	State string    `json:"state"`
}

// Line is the JSONL unit written by Store. Activity rows deliberately contain
// no request or response body.
type Line struct {
	Kind       string      `json:"kind"`
	Key        string      `json:"key,omitempty"`
	RunID      string      `json:"run_id"`
	Activity   *Activity   `json:"activity,omitempty"`
	Transition *Transition `json:"transition,omitempty"`
}

func ActivityKey(runID string, id int64) string {
	return runID + ":" + strconv.FormatInt(id, 10)
}

// ParseActivityPage validates the real v274 response shape before it reaches
// the service, including timestamps with an explicit offset.
func ParseActivityPage(b []byte) (ActivityPage, error) {
	var page ActivityPage
	if err := json.Unmarshal(b, &page); err != nil {
		return ActivityPage{}, err
	}
	return page, nil
}

// ParseEvent decodes the outer SSE JSON object.
func ParseEvent(b []byte) (Event, error) {
	var event Event
	if err := json.Unmarshal(bytes.TrimSpace(b), &event); err != nil {
		return Event{}, err
	}
	if event.Type == "" {
		return Event{}, fmt.Errorf("llama-swap event has no type")
	}
	return event, nil
}

// ParseModelStatuses accepts the string-wrapped status payload used by
// llama-swap, plus the object/array forms used by older development builds.
func ParseModelStatuses(raw json.RawMessage) ([]ModelStatus, error) {
	var decoded json.RawMessage
	if err := json.Unmarshal(raw, &decoded); err == nil && len(decoded) > 0 && decoded[0] == '"' {
		var text string
		if err := json.Unmarshal(raw, &text); err != nil {
			return nil, err
		}
		decoded = json.RawMessage(text)
	} else {
		decoded = raw
	}

	var list []ModelStatus
	if len(bytes.TrimSpace(decoded)) > 0 && bytes.TrimSpace(decoded)[0] == '[' {
		if err := json.Unmarshal(decoded, &list); err != nil {
			return nil, err
		}
		return list, nil
	}
	var one ModelStatus
	if err := json.Unmarshal(decoded, &one); err == nil && one.ID != "" {
		return []ModelStatus{one}, nil
	}
	var wrapped struct {
		Models []ModelStatus `json:"models"`
	}
	if err := json.Unmarshal(decoded, &wrapped); err == nil && wrapped.Models != nil {
		return wrapped.Models, nil
	}
	var byID map[string]ModelStatus
	if err := json.Unmarshal(decoded, &byID); err != nil {
		return nil, err
	}
	for id, status := range byID {
		if status.ID == "" {
			status.ID = id
		}
		if status.ID != "" {
			list = append(list, status)
		}
	}
	return list, nil
}
