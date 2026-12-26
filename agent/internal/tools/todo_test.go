package tools

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func TestTodoStoreReplacePersistAndRender(t *testing.T) {
	path := filepath.Join(t.TempDir(), "todos.json")
	store := NewTodoStore(path)

	if got := store.RenderForPrompt(); got != "" {
		t.Fatalf("expected empty RenderForPrompt initially, got %q", got)
	}

	res := store.Replace([]TodoItem{
		{Text: "收集 20 个黑曜石", Status: "completed"},
		{Text: "搭建下界传送门", Status: "in_progress"},
		{Text: "进入下界寻找堡垒", Status: "pending"},
	})
	if ok, _ := res["ok"].(bool); !ok {
		t.Fatalf("expected ok=true, got %+v", res)
	}
	if count, _ := res["count"].(int); count != 3 {
		t.Fatalf("expected count=3, got %v", res["count"])
	}

	// Reload from disk and verify persistence.
	reloaded := NewTodoStore(path)
	items := reloaded.List()
	if len(items) != 3 || items[1].Status != "in_progress" || items[1].Text != "搭建下界传送门" {
		t.Fatalf("unexpected reloaded items: %+v", items)
	}

	rendered := reloaded.RenderForPrompt()
	if !strings.Contains(rendered, "1. [completed] 收集 20 个黑曜石") ||
		!strings.Contains(rendered, "2. [in_progress] 搭建下界传送门") ||
		!strings.Contains(rendered, "3. [pending] 进入下界寻找堡垒") {
		t.Fatalf("unexpected RenderForPrompt output:\n%s", rendered)
	}

	// All completed -> RenderForPrompt returns empty string.
	res = reloaded.Replace([]TodoItem{
		{Text: "收集 20 个黑曜石", Status: "completed"},
		{Text: "搭建下界传送门", Status: "completed"},
	})
	if ok, _ := res["ok"].(bool); !ok {
		t.Fatalf("expected ok=true for all completed, got %+v", res)
	}
	if got := reloaded.RenderForPrompt(); got != "" {
		t.Fatalf("expected empty RenderForPrompt when all completed, got %q", got)
	}

	// Empty slice clears the list.
	res = reloaded.Replace([]TodoItem{})
	if ok, _ := res["ok"].(bool); !ok {
		t.Fatalf("expected ok=true on clear, got %+v", res)
	}
	if cleared, _ := res["cleared"].(bool); !cleared {
		t.Fatalf("expected cleared=true, got %+v", res)
	}
	if len(reloaded.List()) != 0 {
		t.Fatalf("expected empty list after clear, got %+v", reloaded.List())
	}
}

func TestTodoStoreValidation(t *testing.T) {
	store := NewTodoStore(filepath.Join(t.TempDir(), "todos.json"))

	// Reject >1 in_progress.
	res := store.Replace([]TodoItem{
		{Text: "任务 A", Status: "in_progress"},
		{Text: "任务 B", Status: "in_progress"},
	})
	if ok, _ := res["ok"].(bool); ok || res["reason"] != "multiple_in_progress" {
		t.Fatalf("expected multiple_in_progress error, got %+v", res)
	}

	// Reject invalid status.
	res = store.Replace([]TodoItem{
		{Text: "任务 A", Status: "doing"},
	})
	if ok, _ := res["ok"].(bool); ok || res["reason"] != "invalid_status" {
		t.Fatalf("expected invalid_status error, got %+v", res)
	}

	// Reject empty text.
	res = store.Replace([]TodoItem{
		{Text: "   ", Status: "pending"},
	})
	if ok, _ := res["ok"].(bool); ok || res["reason"] != "empty_text" {
		t.Fatalf("expected empty_text error, got %+v", res)
	}

	// Reject > TodoLimit items.
	tooMany := make([]TodoItem, TodoLimit+1)
	for i := range tooMany {
		tooMany[i] = TodoItem{Text: "step", Status: "pending"}
	}
	res = store.Replace(tooMany)
	if ok, _ := res["ok"].(bool); ok || res["reason"] != "limit_reached" {
		t.Fatalf("expected limit_reached error, got %+v", res)
	}
}

func TestToolboxTodoExecute(t *testing.T) {
	tb := &Toolbox{
		Todos: NewTodoStore(filepath.Join(t.TempDir(), "todos.json")),
	}

	// Write via Execute.
	out := tb.Execute(context.Background(), "todo", `{"description":"规划下界远征","items":[{"text":"凑齐黑曜石","status":"in_progress"},{"text":"点亮传送门","status":"pending"}]}`)
	var m map[string]any
	if err := json.Unmarshal([]byte(out), &m); err != nil {
		t.Fatalf("invalid json: %v (%s)", err, out)
	}
	if ok, _ := m["ok"].(bool); !ok {
		t.Fatalf("expected ok=true, got %+v", m)
	}

	// Read without items via Execute.
	out = tb.Execute(context.Background(), "todo", `{"description":"查看当前计划"}`)
	m = nil
	if err := json.Unmarshal([]byte(out), &m); err != nil {
		t.Fatalf("invalid json: %v (%s)", err, out)
	}
	if ok, _ := m["ok"].(bool); !ok {
		t.Fatalf("expected ok=true, got %+v", m)
	}
	if cnt, _ := m["count"].(float64); cnt != 2 {
		t.Fatalf("expected count=2, got %v", m["count"])
	}
}
