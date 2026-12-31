package tools

import (
	"fmt"
	"strings"
	"sync"
)

const TodoLimit = 10

type TodoItem struct {
	Text   string `json:"text"`
	Status string `json:"status"` // pending | in_progress | completed | blocked
}

func isValidTodoStatus(s string) bool {
	switch s {
	case "pending", "in_progress", "completed", "blocked":
		return true
	default:
		return false
	}
}

type TodoStore struct {
	mu    sync.RWMutex
	sdb   *StateDB
	items []TodoItem
}

func NewTodoStore(pathOrDir string) *TodoStore {
	sdb := OpenStateDB(pathOrDir)
	ts := &TodoStore{sdb: sdb}
	if sdb != nil && sdb.db != nil {
		rows, err := sdb.db.Query(`SELECT text, status FROM todos ORDER BY idx ASC`)
		if err == nil {
			defer rows.Close()
			for rows.Next() {
				var it TodoItem
				if rows.Scan(&it.Text, &it.Status) == nil {
					ts.items = append(ts.items, it)
					if len(ts.items) >= TodoLimit {
						break
					}
				}
			}
		}
	}
	return ts
}

func (ts *TodoStore) persistLocked() {
	if ts.sdb == nil || ts.sdb.db == nil {
		return
	}
	tx, err := ts.sdb.db.Begin()
	if err != nil {
		return
	}
	defer func() { _ = tx.Rollback() }()
	_, _ = tx.Exec(`DELETE FROM todos`)
	for i, it := range ts.items {
		_, _ = tx.Exec(`INSERT INTO todos (idx, text, status) VALUES (?, ?, ?)`, i, it.Text, it.Status)
	}
	_ = tx.Commit()
}

func (ts *TodoStore) List() []TodoItem {
	ts.mu.RLock()
	defer ts.mu.RUnlock()
	out := make([]TodoItem, len(ts.items))
	copy(out, ts.items)
	return out
}

func formatTodoSummary(items []TodoItem) string {
	if len(items) == 0 {
		return "待办列表为空"
	}
	var sb strings.Builder
	for i, it := range items {
		if i > 0 {
			sb.WriteByte('\n')
		}
		fmt.Fprintf(&sb, "%d. [%s] %s", i+1, it.Status, it.Text)
	}
	return sb.String()
}

// RenderForPrompt returns the current checklist formatted for compaction handoff,
// or "" if the list is empty or every item is already completed.
func (ts *TodoStore) RenderForPrompt() string {
	if ts == nil {
		return ""
	}
	ts.mu.RLock()
	defer ts.mu.RUnlock()
	if len(ts.items) == 0 {
		return ""
	}
	hasActive := false
	for _, it := range ts.items {
		if it.Status != "completed" {
			hasActive = true
			break
		}
	}
	if !hasActive {
		return ""
	}
	return formatTodoSummary(ts.items)
}

func (ts *TodoStore) Replace(items []TodoItem) map[string]any {
	if len(items) > TodoLimit {
		return map[string]any{
			"ok":     false,
			"reason": "limit_reached",
			"hint":   fmt.Sprintf("最多只能维护 %d 条待办事项，请精简合并后再更新。", TodoLimit),
		}
	}

	normalized := make([]TodoItem, 0, len(items))
	inProgressCount := 0
	for i, raw := range items {
		text := strings.TrimSpace(raw.Text)
		if text == "" {
			return map[string]any{
				"ok":     false,
				"reason": "empty_text",
				"hint":   fmt.Sprintf("第 %d 条待办事项的 text 不能为空。", i+1),
			}
		}
		status := strings.ToLower(strings.TrimSpace(raw.Status))
		if !isValidTodoStatus(status) {
			return map[string]any{
				"ok":     false,
				"reason": "invalid_status",
				"hint":   fmt.Sprintf("第 %d 条待办事项状态 %q 无效，必须是 pending / in_progress / completed / blocked 之一。", i+1, raw.Status),
			}
		}
		if status == "in_progress" {
			inProgressCount++
		}
		normalized = append(normalized, TodoItem{
			Text:   truncateRunes(text, 120),
			Status: status,
		})
	}

	if inProgressCount > 1 {
		return map[string]any{
			"ok":     false,
			"reason": "multiple_in_progress",
			"hint":   "同时最多只能有 1 项处于 in_progress 状态，请聚焦当前正在执行的那一项。",
		}
	}

	ts.mu.Lock()
	ts.items = normalized
	ts.persistLocked()
	ts.mu.Unlock()

	if len(normalized) == 0 {
		return map[string]any{
			"ok":      true,
			"cleared": true,
			"count":   0,
			"summary": "待办列表已清空",
		}
	}
	return map[string]any{
		"ok":      true,
		"count":   len(normalized),
		"summary": formatTodoSummary(normalized),
		"items":   normalized,
	}
}

func (tb *Toolbox) Todo(args map[string]any) map[string]any {
	if tb.Todos == nil {
		return map[string]any{"ok": false, "reason": "todo_unavailable"}
	}
	rawItems, hasItems := args["items"]
	if !hasItems || rawItems == nil {
		list := tb.Todos.List()
		return map[string]any{
			"ok":      true,
			"count":   len(list),
			"summary": formatTodoSummary(list),
			"items":   list,
		}
	}
	arr, ok := rawItems.([]any)
	if !ok {
		return map[string]any{
			"ok":     false,
			"reason": "bad_items",
			"hint":   "items 必须是数组，每项包含 text 和 status。",
		}
	}
	parsed := make([]TodoItem, 0, len(arr))
	for i, elem := range arr {
		m, ok := elem.(map[string]any)
		if !ok {
			return map[string]any{
				"ok":     false,
				"reason": "bad_item",
				"hint":   fmt.Sprintf("第 %d 项必须是包含 text 和 status 的对象。", i+1),
			}
		}
		text, _ := m["text"].(string)
		status, _ := m["status"].(string)
		parsed = append(parsed, TodoItem{Text: text, Status: status})
	}
	return tb.Todos.Replace(parsed)
}
