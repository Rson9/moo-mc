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

func TestMacroStallReminderAndBuildSystemReminderEdges(t *testing.T) {
	// Empty history or empty/nil rules return empty.
	if rem, names := BuildSystemReminder(nil, DefaultReminderRules); rem != "" || names != nil {
		t.Fatalf("expected empty on nil history, got %q %v", rem, names)
	}
	if rem, names := BuildSystemReminder([]Message{{Role: "user", Content: "hi"}}, []ReminderRule{{Name: "nil_match"}}); rem != "" || names != nil {
		t.Fatalf("expected empty on nil Match func, got %q %v", rem, names)
	}

	// 6 non-exempt tool results with 4 failures and exempt tools interspersed -> triggers macro_stall.
	hist := []Message{
		{Role: "tool", Name: "dig", Content: `{"ok":false}`},
		{Role: "tool", Name: "chat", Content: `{"ok":false}`}, // skipped exempt
		{Role: "tool", Name: "dig", Content: `{"ok":false}`},
		{Role: "tool", Name: "observe", Content: `{"ok":true}`},
		{Role: "tool", Name: "im", Content: `{"ok":false}`}, // skipped exempt
		{Role: "tool", Name: "place", Content: `{"ok":false}`},
		{Role: "tool", Name: "go", Content: `{"ok":false,"arrived":false}`},
		{Role: "tool", Name: "observe", Content: `{"ok":true}`},
	}
	rem, names := BuildSystemReminder(hist, DefaultReminderRules)
	if len(names) != 1 || names[0] != "macro_stall" {
		t.Fatalf("expected macro_stall, got names=%v rem=%q", names, rem)
	}
	if !strings.Contains(rem, "最近 6 次工具调用") {
		t.Fatalf("unexpected macro_stall reminder: %q", rem)
	}

	// Any progress inside the last 6 non-exempt tool calls clears macro_stall.
	progressPayloads := []string{
		`{"ok":true,"invDelta":{"cobblestone":1}}`,
		`{"ok":true,"gained":{"oak_log":2}}`,
		`{"ok":true,"crafted":"stick"}`,
		`{"ok":true,"placed":1}`,
		`{"ok":true,"placed":"stone"}`,
		`{"ok":true,"placed":["stone"]}`,
		`{"ok":true,"cleared":2}`,
		`{"ok":true,"arrived":true}`,
		`{"ok":true,"dimensionChanged":true}`,
	}
	for _, p := range progressPayloads {
		withProgress := append(append([]Message(nil), hist...), Message{Role: "tool", Name: "go", Content: p})
		if r, n := BuildSystemReminder(withProgress, []ReminderRule{{Name: "macro_stall", Match: matchMacroStall}}); r != "" || len(n) != 0 {
			t.Fatalf("expected progress payload %s to clear macro_stall, got %v %q", p, n, r)
		}
	}

	// Fewer than 6 non-exempt tool calls never triggers macro_stall even if all fail.
	shortFail := []Message{
		{Role: "tool", Name: "dig", Content: `{"ok":false}`},
		{Role: "tool", Name: "dig", Content: `{"ok":false}`},
		{Role: "tool", Name: "dig", Content: `{"ok":false}`},
		{Role: "tool", Name: "dig", Content: `{"ok":false}`},
		{Role: "tool", Name: "todo", Content: `{"ok":false}`}, // exempt
	}
	if r, n := BuildSystemReminder(shortFail, []ReminderRule{{Name: "macro_stall", Match: matchMacroStall}}); r != "" || len(n) != 0 {
		t.Fatalf("expected <6 non-exempt calls not to trigger, got %v %q", n, r)
	}
}

func TestSpatialSpinReminderCatchesPlaceDigUndoAndPingPong(t *testing.T) {
	// Six ok:true steps confined within a 2x3x2 pocket mixing place + dig -> triggers spatial_spin!
	spinHist := []Message{
		{Role: "tool", Name: "place", Content: `{"ok":true,"placed":"end_stone","env":{"pos":[-252,71,-1198]}}`},
		{Role: "tool", Name: "go", Content: `{"ok":false,"reason":"stuck","env":{"pos":[-252,71,-1198]}}`},
		{Role: "tool", Name: "dig", Content: `{"ok":true,"dug":"end_stone","env":{"pos":[-252,71,-1198]}}`},
		{Role: "tool", Name: "observe", Content: `{"ok":true,"env":{"pos":[-252,71,-1198]}}`},
		{Role: "tool", Name: "place", Content: `{"ok":true,"placed":"end_stone","env":{"pos":[-252,72,-1198]}}`},
		{Role: "tool", Name: "dig", Content: `{"ok":true,"dug":"end_stone","env":{"pos":[-252,72,-1198]}}`},
	}
	rem, names := BuildSystemReminder(spinHist, DefaultReminderRules)
	foundSpin := false
	for _, n := range names {
		if n == "spatial_spin" {
			foundSpin = true
		}
	}
	if !foundSpin || !strings.Contains(rem, "刚放块又挖掉") {
		t.Fatalf("expected spatial_spin self-undo reminder, got names=%v rem=%q", names, rem)
	}

	// Stationary chest/crafting work in the same 4m room must NOT trigger spatial_spin.
	chestHist := append(append([]Message(nil), spinHist[:5]...),
		Message{Role: "tool", Name: "use", Content: `{"ok":true,"action":"chest","env":{"pos":[-252,71,-1198]}}`},
	)
	if r, _ := BuildSystemReminder(chestHist, []ReminderRule{{Name: "spatial_spin", Match: matchSpatialSpin}}); r != "" {
		t.Fatalf("expected chest operation to exempt spatial_spin, got %q", r)
	}
}
