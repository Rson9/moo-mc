package brain

import (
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

	cp := buildCompactedMessage(msgs, "1. 当前目标：收集烈焰棒与末影珍珠击败末影龙。")
	if cp.Role != "user" {
		t.Fatalf("expected checkpoint role=user, got %q", cp.Role)
	}
	body, _ := cp.Content.(string)
	if !strings.HasPrefix(body, summaryPrefix) || !strings.Contains(body, "击败末影龙") || !strings.Contains(body, "收集烈焰棒") {
		t.Fatalf("unexpected checkpoint content: %q", body)
	}
}
