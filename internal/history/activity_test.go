package history

import (
	"encoding/json"
	"testing"
)

func TestParseActivityPageV274(t *testing.T) {
	page, err := ParseActivityPage([]byte(`{"data":[{"id":1,"timestamp":"2026-11-25T19:11:10+08:00","src":"ip:127.0.0.1","model":"inkling-2-mini-ud-q4-k-xl","task":"chat","route":"local","req_path":"/v1/chat/completions","resp_content_type":"application/json; charset=utf-8","resp_status_code":200,"tokens":{"cache_tokens":0,"draft_tokens":-1,"draft_acc_tokens":-1,"input_tokens":18,"output_tokens":79,"reasoning_tokens":-1,"prompt_per_second":47.799497043070005,"tokens_per_second":42.57999853699492},"duration_ms":12513,"capture_id":"26112511-HjFL","has_capture":true,"metadata":{"fifo_priority":"0"}}],"page":1,"limit":25,"total":1,"total_pages":1}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Data) != 1 || page.Data[0].ID != 1 || page.Data[0].ResponseStatus != 200 {
		t.Fatalf("page = %+v", page)
	}
	if page.Data[0].Timestamp.Format("-0700") != "+0800" || page.Data[0].Tokens.InputTokens != 18 || page.Data[0].Tokens.TokensPerSecond < 42.5 {
		t.Fatalf("activity = %+v", page.Data[0])
	}
	if !page.Data[0].HasCapture || page.Data[0].CaptureID == "" {
		t.Fatalf("capture = %+v", page.Data[0])
	}
}

func TestParseStringWrappedModelStatus(t *testing.T) {
	raw, _ := json.Marshal(`[{"id":"model-a","name":"Model A","state":"starting"}]`)
	statuses, err := ParseModelStatuses(raw)
	if err != nil || len(statuses) != 1 || statuses[0].ID != "model-a" || statuses[0].State != "starting" {
		t.Fatalf("statuses = %#v, err = %v", statuses, err)
	}
}

func TestActivityKeyIncludesRun(t *testing.T) {
	if ActivityKey("run-one", 1) == ActivityKey("run-two", 1) {
		t.Fatal("activity IDs from separate llama-swap runs collided")
	}
	if ActivityKey("run-one", 1) != "run-one:1" {
		t.Fatalf("key = %q", ActivityKey("run-one", 1))
	}
}

func TestParseModelStatusesAcceptsSupportedShapes(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
		want int
	}{
		{"array", `[{"id":"a","state":"ready"}]`, 1},
		{"wrapped", `{"models":[{"id":"a","state":"starting"}]}`, 1},
		{"map fills id", `{"a":{"name":"A","state":"ready"}}`, 1},
		{"single", `{"id":"a","state":"stopped"}`, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseModelStatuses(json.RawMessage(tc.raw))
			if err != nil || len(got) != tc.want || got[0].ID != "a" {
				t.Fatalf("statuses = %+v, err = %v", got, err)
			}
		})
	}
	if _, err := ParseEvent([]byte(`{"data":{}}`)); err == nil {
		t.Fatal("event without type was accepted")
	}
}
