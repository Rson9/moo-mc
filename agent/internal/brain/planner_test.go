package brain

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestStrategicPlannerAndAntiPollingReminder(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["model"] != "deepseek-reasoner" {
			t.Errorf("expected planner model deepseek-reasoner, got %v", body["model"])
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"finish_reason": "stop",
				"message": map[string]any{
					"content": "```json\n{\"stage\":\"铁装成型与整理\",\"strategy\":\"先存箱释放背包，再合成铁镐与盾牌，随后下矿挖铁与钻石。\",\"done_criteria\":\"背包空余>=12格且拥有铁镐与盾牌\",\"next_steps\":[\"调用 task(stash) 清理多余杂物\",\"合成铁镐与盾牌\",\"下矿收集铁矿与煤炭\"],\"lesson\":\"背包满前先整理存箱可避免矿石丢失\"}\n```",
				},
			}},
			"usage": map[string]any{"prompt_tokens": 200, "completion_tokens": 80, "total_tokens": 280},
		})
	}))
	defer srv.Close()

	stratPath := filepath.Join(t.TempDir(), "strategy.json")
	b := New(Config{
		BaseURL:      srv.URL,
		Model:        "deepseek-flash",
		APIKey:       "test",
		StrategyPath: stratPath,
	})

	plan, err := b.RunStrategicPlan(context.Background(), "背包 35/36，有9个铁锭", "deepseek-reasoner", "medium")
	if err != nil {
		t.Fatalf("RunStrategicPlan failed: %v", err)
	}
	if plan.Stage != "铁装成型与整理" || len(plan.NextSteps) != 3 || plan.DoneCriteria == "" || plan.Lesson == "" {
		t.Fatalf("unexpected plan: %+v", plan)
	}

	// Reload from disk and verify system prompt contains strategy and done_criteria
	b2 := New(Config{StrategyPath: stratPath})
	b2.mu.Lock()
	sp := b2.buildSystemPromptLocked()
	b2.mu.Unlock()
	if !strings.Contains(sp, "铁装成型与整理") || !strings.Contains(sp, "合成铁镐与盾牌") || !strings.Contains(sp, "完成验收标准") {
		t.Fatalf("system prompt missing persisted strategy:\n%s", sp)
	}

	// Verify anti-polling reminder fires when last 3 turns only polled timer/observe/inspect
	makeTurn := func(name, args string) Message {
		var tc ToolCall
		tc.ID = "c1"
		tc.Type = "function"
		tc.Function.Name = name
		tc.Function.Arguments = args
		return Message{Role: "assistant", ToolCalls: []ToolCall{tc}}
	}
	hist := []Message{
		makeTurn("timer", `{"action":"list"}`),
		makeTurn("use", `{"action":"smelt","op":"inspect"}`),
		makeTurn("observe", `{"mode":"scan"}`),
	}
	rem, names := BuildSystemReminder(hist, DefaultReminderRules)
	if !strings.Contains(strings.Join(names, ","), "redundant_status_polling") || !strings.Contains(rem, "定时器到点会自动唤醒") {
		t.Fatalf("expected redundant_status_polling reminder, got names=%v rem=%q", names, rem)
	}
}
