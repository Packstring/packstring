// Package toolcall checks the small OpenAI-compatible response used by the
// model smoke test. It deliberately accepts only a real tool_calls entry.
package toolcall

import (
	"encoding/json"
	"fmt"
	"strings"
)

type Result struct {
	Passed    bool   `json:"passed"`
	Message   string `json:"message"`
	Reply     string `json:"reply"`
	Function  string `json:"function"`
	Arguments string `json:"arguments"`
}

func CheckReply(body []byte, wantFunction string) Result {
	result := Result{Reply: truncate(string(body), 1200)}
	var response struct {
		Choices []struct {
			Message struct {
				Content   any `json:"content"`
				ToolCalls []struct {
					Function struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		result.Message = "The reply was not valid JSON; likely fix: check the chat template and --jinja."
		return result
	}
	if len(response.Choices) == 0 {
		result.Message = "The reply had no choices; likely fix: check the chat template and --jinja."
		return result
	}
	message := response.Choices[0].Message
	if len(message.ToolCalls) == 0 {
		if text, ok := message.Content.(string); ok && strings.TrimSpace(text) != "" {
			result.Message = "The model described the tool call in content instead of tool_calls; likely fix: choose the model's tool template and enable --jinja."
		} else {
			result.Message = "The reply had no tool call; likely fix: choose the model's tool template and enable --jinja."
		}
		return result
	}
	call := message.ToolCalls[0].Function
	result.Function, result.Arguments = call.Name, call.Arguments
	if call.Name != wantFunction {
		result.Message = fmt.Sprintf("The model called %q, not %q; likely fix: choose the model's tool template and enable --jinja.", call.Name, wantFunction)
		return result
	}
	var args struct {
		City string `json:"city"`
	}
	if err := json.Unmarshal([]byte(call.Arguments), &args); err != nil || strings.TrimSpace(args.City) == "" {
		result.Message = "The tool call name was right, but its arguments were not valid JSON with a city field; likely fix: choose the model's tool template and enable --jinja."
		return result
	}
	result.Passed = true
	result.Message = "Tool call passed."
	return result
}

func truncate(s string, max int) string {
	s = strings.TrimSpace(s)
	if len(s) <= max {
		return s
	}
	return strings.ToValidUTF8(s[:max], "") + "…"
}
