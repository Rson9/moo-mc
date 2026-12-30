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
		{Role: "user", Content: "状态：{\"pos\":[340,66,-450]}\n收到消息：\n[同伴Bot] moo：我这边一直稳着，血16，等你铺桥～"},
		{Role: "user", Content: "状态：{\"pos\":[340,66,-450]}\n收到消息：\n[Discord频道 | minorcell] 可以 你的今天的小目标就是击败末影龙"},
		{Role: "assistant", ToolCalls: []ToolCall{{ID: "2", Type: "function"}}},
		{Role: "tool", ToolCallID: "2", Name: "im", Content: `{"ok":true}`},
		{Role: "assistant", ToolCalls: []ToolCall{{ID: "3", Type: "function"}}},
		{Role: "tool", ToolCallID: "3", Name: "use", Content: `{"defeated":true,"target":"blaze"}`},
	}

	msgs := collectRealUserMessages(history, 2000)
	if len(msgs) != 1 || !strings.Contains(msgs[0], "击败末影龙") {
		t.Fatalf("expected 1 real user message (excluding peer bot moo), got: %v", msgs)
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

func TestCompactCapsMaxTokensAndPreservesHistoryOnEmptySummary(t *testing.T) {
	var sawMaxTokens float64
	replyContent := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if mt, ok := body["max_tokens"].(float64); ok {
			sawMaxTokens = mt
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

	// 1. Empty summary content must NOT wipe existing history, and max_tokens is bounded to prevent timeouts
	b.compactIfNeeded(context.Background(), 12)
	if sawMaxTokens != 1200 {
		t.Fatalf("expected compactIfNeeded max_tokens=1200, got %v", sawMaxTokens)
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

func TestFoldOldObserveAndHardObserveStreak(t *testing.T) {
	mkTC := func(id, name string) ToolCall {
		var tc ToolCall
		tc.ID = id
		tc.Type = "function"
		tc.Function.Name = name
		tc.Function.Arguments = "{}"
		return tc
	}
	bigObs := `{"ok":true,"mode":"slice","env":{"pos":[10,64,20],"dim":"overworld"},"layers":"` + strings.Repeat("A", 400) + `"}`
	b := New(Config{Model: "test-model"})
	b.history = []Message{
		{Role: "assistant", ToolCalls: []ToolCall{mkTC("1", "observe")}},
		{Role: "tool", ToolCallID: "1", Name: "observe", Content: bigObs},
		{Role: "assistant", ToolCalls: []ToolCall{mkTC("2", "observe")}},
		{Role: "tool", ToolCallID: "2", Name: "observe", Content: bigObs},
		{Role: "assistant", ToolCalls: []ToolCall{mkTC("3", "observe")}},
		{Role: "tool", ToolCallID: "3", Name: "observe", Content: bigObs},
	}
	if streak := countTrailingObserveOnlyTurns(b.history); streak != 3 {
		t.Fatalf("expected trailing observe streak=3, got %d", streak)
	}
	b.foldOldObserveOutputsLocked()
	s0, _ := b.history[1].Content.(string)
	s1, _ := b.history[3].Content.(string)
	s2, _ := b.history[5].Content.(string)
	if !strings.Contains(s0, `"folded_observe":true`) {
		t.Fatalf("expected oldest observe to be folded, got %q", s0)
	}
	if strings.Contains(s1, `"folded_observe":true`) || strings.Contains(s2, `"folded_observe":true`) {
		t.Fatalf("expected 2 most recent observes to stay verbatim")
	}
}

func TestCollectRealUserMessagesStrictAllowlist(t *testing.T) {
	hist := []Message{
		{Role: "user", Content: "状态\n收到消息：\n[同伴Bot] moo：贴身不散开"},
		{Role: "user", Content: "状态\n收到消息：\n[紧急警报] 你刚才已死亡并重生于 overworld (0,64,0)"},
		{Role: "user", Content: "状态\n收到消息：\n[定时提醒到点] 入夜找末影人"},
		{Role: "user", Content: "状态\n收到消息：\n[游戏公屏] Bob：帮我盖个桥"},
		{Role: "user", Content: "状态\n收到消息：\n[Discord频道 | Justin (user_id=1, chat_id=2)]：去探险吧"},
		{Role: "user", Content: "状态\n收到消息：\n[抖音直播弹幕 | 观众 小明] 盖个灯塔"},
	}
	got := collectRealUserMessages(hist, 2000)
	if len(got) != 3 {
		t.Fatalf("expected strictly 3 human messages (excluding peer bot/alert/timer), got %d: %+v", len(got), got)
	}

	// Structured Perception Frame: ambient_speech_heard MUST NOT pollute real_user_cnt; ONLY operator_directives survive.
	frameHist := []Message{
		{Role: "user", Content: `[感知帧] {"self":{"hp":20},"ambient_speech_heard":["Bob：快给我送食物","Alice：贴身跟我"]}`},
		{Role: "user", Content: `[感知帧] {"self":{"hp":20},"operator_directives":["[Discord频道 | Justin] 建一座自动化农庄"]}`},
	}
	gotFrames := collectRealUserMessages(frameHist, 2000)
	if len(gotFrames) != 1 || !strings.Contains(gotFrames[0], "建一座自动化农庄") {
		t.Fatalf("expected only operator_directives from perception frames, got: %+v", gotFrames)
	}

	// General causal critic fires on 3 consecutive non-observe tool failures.
	failHist := []Message{
		{Role: "tool", Name: "use", Content: `{"ok":false,"reason":"not_smeltable"}`},
		{Role: "tool", Name: "use", Content: `{"ok":false,"reason":"not_smeltable"}`},
		{Role: "tool", Name: "use", Content: `{"ok":false,"reason":"not_smeltable"}`},
	}
	rem, names := BuildSystemReminder(failHist, DefaultReminderRules)
	if !strings.Contains(strings.Join(names, ","), "causal_no_progress") || !strings.Contains(rem, "wiki") {
		t.Fatalf("expected causal_no_progress critic reminder, got names=%v rem=%q", names, rem)
	}
}
