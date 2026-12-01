package toolcall

import (
	"fmt"
	"strings"
	"testing"
)

func TestCheckReply(t *testing.T) {
	base := `{"choices":[{"message":%s}]}`
	for _, tc := range []struct {
		name, message string
		pass          bool
		want          string // part of the message, when set
	}{
		{"good call", `{"tool_calls":[{"function":{"name":"get_weather","arguments":"{\"city\":\"Paris\"}"}}]}`, true, ""},
		{"no call", `{"content":"get_weather({city: Paris})"}`, false, "in content"},
		{"empty content", `{"content":""}`, false, "no tool call"},
		{"null content", `{"content":null}`, false, "no tool call"},
		{"wrong name", `{"tool_calls":[{"function":{"name":"lookup","arguments":"{\"city\":\"Paris\"}"}}]}`, false, ""},
		{"bad arguments", `{"tool_calls":[{"function":{"name":"get_weather","arguments":"{city}"}}]}`, false, ""},
		{"content text", `{"content":"I will call get_weather next"}`, false, "in content"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := CheckReply([]byte(fmt.Sprintf(base, tc.message)), "get_weather")
			if got.Passed != tc.pass {
				t.Fatalf("passed=%v, message=%q", got.Passed, got.Message)
			}
			if tc.want != "" && !strings.Contains(got.Message, tc.want) {
				t.Fatalf("message %q does not mention %q", got.Message, tc.want)
			}
		})
	}
}
