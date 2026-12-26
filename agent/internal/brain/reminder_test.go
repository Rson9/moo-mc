package brain

import (
	"strings"
	"testing"
)

func makeToolTurn(tools ...string) Message {
	tcs := make([]ToolCall, len(tools))
	for i, name := range tools {
		tcs[i].ID = "tc"
		tcs[i].Type = "function"
		tcs[i].Function.Name = name
	}
	return Message{Role: "assistant", ToolCalls: tcs}
}

func TestConsecutiveSingleToolReminder(t *testing.T) {
	// 2 consecutive single dig turns -> should trigger
	hist := []Message{
		makeToolTurn("dig"),
		{Role: "tool", Name: "dig", Content: `{"ok":true}`},
		makeToolTurn("dig"),
		{Role: "tool", Name: "dig", Content: `{"ok":true}`},
	}
	rem, names := BuildSystemReminder(hist, DefaultReminderRules)
	if len(names) != 1 || names[0] != "consecutive_single_tool" {
		t.Fatalf("expected consecutive_single_tool, got names=%v rem=%q", names, rem)
	}
	if !strings.Contains(rem, "<system-reminder>") || !strings.Contains(rem, "`dig`") {
		t.Fatalf("unexpected reminder content: %q", rem)
	}

	// Next turn batches 2 dig calls -> condition naturally clears with no cooldown
	hist = append(hist, makeToolTurn("dig", "dig"))
	rem2, names2 := BuildSystemReminder(hist, DefaultReminderRules)
	if rem2 != "" || len(names2) != 0 {
		t.Fatalf("expected reminder to clear after batch turn, got names=%v rem=%q", names2, rem2)
	}

	// Chat/IM single calls should not trigger batch reminder
	chatHist := []Message{makeToolTurn("im"), makeToolTurn("im")}
	if r, _ := BuildSystemReminder(chatHist, DefaultReminderRules); r != "" {
		t.Fatalf("expected no reminder for consecutive im calls, got %q", r)
	}
}

func TestConsecutiveObserveOnlyReminder(t *testing.T) {
	hist := []Message{
		makeToolTurn("observe"),
		makeToolTurn("observe", "observe"),
		makeToolTurn("observe"),
		makeToolTurn("observe"),
	}
	rem, names := BuildSystemReminder(hist, DefaultReminderRules)
	if len(names) != 2 {
		t.Fatalf("expected both consecutive_single_tool and consecutive_observe_only, got %v", names)
	}
	if !strings.Contains(rem, "连续 4 轮只调用了 `observe`") {
		t.Fatalf("expected observe-only reminder, got %q", rem)
	}

	// Once an action tool runs, observe-only clears immediately
	hist = append(hist, makeToolTurn("place"))
	rem2, names2 := BuildSystemReminder(hist, DefaultReminderRules)
	if rem2 != "" || len(names2) != 0 {
		t.Fatalf("expected clear after action tool, got names=%v rem=%q", names2, rem2)
	}
}
