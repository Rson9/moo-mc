package brain

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/minorcell/moo-mc/agent/internal/tools"
)

func TestResponsesAPISSEToolCallAndHeaders(t *testing.T) {
	var gotPath string
	var gotActorHdr string
	var gotAuth string
	var gotBody map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotActorHdr = r.Header.Get("x-openai-actor-authorization")
		gotAuth = r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)

		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "event: response.created\n")
		fmt.Fprint(w, "data: {\"type\":\"response.created\"}\n\n")
		fmt.Fprint(w, "event: response.output_item.done\n")
		fmt.Fprint(w, "data: {\"type\":\"response.output_item.done\",\"item\":{\"type\":\"function_call\",\"call_id\":\"call_abc\",\"name\":\"observe\",\"arguments\":\"{\\\"mode\\\":\\\"scan\\\"}\"}}\n\n")
		fmt.Fprint(w, "event: response.completed\n")
		fmt.Fprint(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"status\":\"completed\",\"output\":[{\"type\":\"function_call\",\"call_id\":\"call_abc\",\"name\":\"observe\",\"arguments\":\"{\\\"mode\\\":\\\"scan\\\"}\"}],\"usage\":{\"input_tokens\":500,\"output_tokens\":25,\"total_tokens\":525,\"input_tokens_details\":{\"cached_tokens\":384}}}}\n\n")
	}))
	defer srv.Close()

	b := New(Config{
		BaseURL:      srv.URL + "/v1",
		WireAPI:      "responses",
		Model:        "deepseek-flash",
		APIKey:       "sk-test",
		ExtraHeaders: map[string]string{"x-openai-actor-authorization": "local-image-extension"},
	})
	msgs := []Message{
		{Role: "system", Content: "sys prompt"},
		{Role: "user", Content: "hello"},
		{Role: "assistant", ToolCalls: []ToolCall{{ID: "call_0", Type: "function", Function: struct {
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		}{Name: "go", Arguments: `{"x":1}`}}}},
		{Role: "tool", ToolCallID: "call_0", Content: `{"ok":true}`},
	}
	tdefs := []tools.ToolDef{{
		Type: "function",
		Function: tools.ToolFunction{
			Name:        "observe",
			Description: "scan",
			Parameters:  map[string]any{"type": "object"},
		},
	}}

	res, err := b.chat(context.Background(), msgs, tdefs, "auto", 2048, 5*time.Second)
	if err != nil {
		t.Fatalf("chatResponsesAPI failed: %v", err)
	}
	if gotPath != "/v1/responses" {
		t.Fatalf("path = %q, want /v1/responses", gotPath)
	}
	if gotActorHdr != "local-image-extension" || gotAuth != "Bearer sk-test" {
		t.Fatalf("headers mismatch: actor=%q auth=%q", gotActorHdr, gotAuth)
	}
	if gotBody["stream"] != true || gotBody["instructions"] != "sys prompt" {
		t.Fatalf("unexpected request body: %+v", gotBody)
	}
	if len(res.ToolCalls) != 1 || res.ToolCalls[0].ID != "call_abc" || res.ToolCalls[0].Function.Name != "observe" {
		t.Fatalf("unexpected tool calls: %+v", res.ToolCalls)
	}
	if res.Usage.PromptTokens != 500 || res.Usage.CachedTokens != 384 || res.Usage.TotalTokens != 525 {
		t.Fatalf("unexpected usage: %+v", res.Usage)
	}
}
