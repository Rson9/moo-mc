package brain

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCollectRealUserMessagesAndCheckpoint(t *testing.T) {
	history := []Message{
		{Role: "user", Content: `状态：{"pos":[340,66,-450]}`},
		{Role: "assistant", ToolCalls: []ToolCall{{ID: "1", Type: "function"}}},
		{Role: "tool", ToolCallID: "1", Name: "observe", Content: `{"ok":true}`},
		{Role: "user", Content: "状态：{\"pos\":[340,66,-450]}\n收到消息：\n[Discord频道 | minorcell] 可以 你的今天的小目标就是击败末影龙"},
		{Role: "assistant", ToolCalls: []ToolCall{{ID: "2", Type: "function"}}},
		{Role: "tool", ToolCallID: "2", Name: "im", Content: `{"ok":true}`},
		{Role: "assistant", ToolCalls: []ToolCall{{ID: "3", Type: "function"}}},
		{Role: "tool", ToolCallID: "3", Name: "use", Content: `{"defeated":true,"target":"blaze"}`},
	}

	msgs := collectRealUserMessages(history, 2000)
	if len(msgs) != 1 || !strings.Contains(msgs[0], "击败末影龙") {
		t.Fatalf("expected 1 real user message containing 击败末影龙, got: %v", msgs)
	}

	cp := buildCompactedMessage(msgs, "1. [in_progress] 收集烈焰棒\n2. [pending] 合成末影之眼", "- home: [10, 64, 20] (基地)", "维度=overworld，已探区块=42", "1. 当前目标：收集烈焰棒与末影珍珠击败末影龙。")
	if cp.Role != "user" {
		t.Fatalf("expected checkpoint role=user, got %q", cp.Role)
	}
	body, _ := cp.Content.(string)
	if !strings.HasPrefix(body, summaryPrefix) || !strings.Contains(body, "击败末影龙") || !strings.Contains(body, "【当前待办清单】") || !strings.Contains(body, "合成末影之眼") || !strings.Contains(body, "收集烈焰棒") {
		t.Fatalf("unexpected checkpoint content: %q", body)
	}
}

func TestCompactOmitsMaxTokensAndPreservesHistoryOnEmptySummary(t *testing.T) {
	var sawMaxTokens bool
	replyContent := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if _, ok := body["max_tokens"]; ok {
			sawMaxTokens = true
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"finish_reason": "stop",
				"message":       map[string]any{"role": "assistant", "content": replyContent},
			}},
			"usage": map[string]any{"total_tokens": 123},
		})
	}))
	defer srv.Close()

	b := New(Config{
		BaseURL:          srv.URL,
		Model:            "test-model",
		ReasoningEffort:  "low",
		MaxContextTokens: 1000,
	})
	b.history = []Message{
		{Role: "user", Content: "msg1"},
		{Role: "assistant", Content: "a1"},
		{Role: "user", Content: "msg2"},
		{Role: "assistant", Content: "a2"},
		{Role: "user", Content: "msg3"},
		{Role: "assistant", Content: "a3"},
	}
	b.lastPromptTokens = 900

	// 1. Empty summary content must NOT wipe existing history
	b.compactIfNeeded(context.Background(), 12)
	if sawMaxTokens {
		t.Fatal("expected compactIfNeeded request to omit max_tokens")
	}
	if len(b.history) != 6 {
		t.Fatalf("expected history preserved on empty summary, got len=%d", len(b.history))
	}

	// 2. Non-empty summary replaces history with structured checkpoint
	replyContent = "1. 当前目标：修房子并挖矿。"
	b.compactIfNeeded(context.Background(), 12)
	if len(b.history) != 1 {
		t.Fatalf("expected compacted history len=1, got %d", len(b.history))
	}
	got, _ := b.history[0].Content.(string)
	if !strings.Contains(got, "【任务交接摘要】") || !strings.Contains(got, "修房子并挖矿") {
		t.Fatalf("unexpected compacted checkpoint: %q", got)
	}
}
