package brain

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/minorcell/moo-mc/agent/internal/tools"
)

func TestEscalateEffort(t *testing.T) {
	cases := []struct {
		base  string
		fails int
		want  string
	}{
		{"low", 0, "low"}, {"low", 1, "low"}, {"low", 2, "medium"}, {"low", 4, "high"},
		{"medium", 2, "high"}, {"high", 5, "high"}, {"xhigh", 3, "xhigh"}, {"", 3, ""},
	}
	for _, c := range cases {
		if got := escalateEffort(c.base, c.fails); got != c.want {
			t.Fatalf("escalateEffort(%q,%d)=%q want %q", c.base, c.fails, got, c.want)
		}
	}
}

func TestFilterValidToolCallsAndStepCleanReject(t *testing.T) {
	mk := func(id, name, args string) ToolCall {
		var c ToolCall
		c.ID = id
		c.Type = "function"
		c.Function.Name = name
		c.Function.Arguments = args
		return c
	}
	defs := tools.DefinitionsFor(false) // omits cmd when RCON unavailable
	got := filterValidToolCalls([]ToolCall{
		mk("1", "observ", `{}`),
		mk("2", "read_placeholder</arg_value:6124c78e>", `{}`),
		mk("3", "vector", `{}`),
		mk("4", "cmd", `{"command":"time"}`),  // no RCON
		mk("5", "use", `{"action":"interact`), // truncated JSON
		mk("6", "use", `null`),                // non-object JSON
		mk("7", "todo", `{"op":"list"}`),      // valid
	}, defs)
	if len(got) != 1 || got[0].ID != "7" || got[0].Function.Name != "todo" {
		t.Fatalf("expected only valid tool call #7, got %+v", got)
	}

	// Step with only hallucinated tool calls returns error and leaves history clean (no fake tool replies).
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSONResponse(t, w, http.StatusOK, map[string]any{
			"choices": []map[string]any{{
				"finish_reason": "tool_calls",
				"message": map[string]any{
					"role": "assistant",
					"tool_calls": []map[string]any{{
						"id":   "bad_1",
						"type": "function",
						"function": map[string]any{
							"name":      "vector",
							"arguments": `{"query":"farm"}`,
						},
					}},
				},
			}},
		})
	}))
	defer srv.Close()

	b := New(Config{BaseURL: srv.URL, Model: "m"})
	tb := newTestToolbox(t)
	if _, called, err := b.Step(context.Background(), "check", tb); err == nil || called {
		t.Fatalf("expected error and called=false when all tool calls invalid, got called=%v err=%v", called, err)
	}
	if len(b.history) != 0 {
		t.Fatalf("expected clean history on rejected hallucinated tool call, got %d msgs", len(b.history))
	}
}
