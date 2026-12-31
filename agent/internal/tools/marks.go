package tools

import (
	"fmt"
	"strings"
	"sync"
)

const MarkLimit = 12

type Mark struct {
	Name string `json:"name"`
	Pos  [3]int `json:"pos"`
	Note string `json:"note,omitempty"`
}

type MarkStore struct {
	mu    sync.RWMutex
	sdb   *StateDB
	items []Mark
}

func NewMarkStore(pathOrDir string) *MarkStore {
	sdb := OpenStateDB(pathOrDir)
	ms := &MarkStore{sdb: sdb}
	if sdb != nil && sdb.db != nil {
		rows, err := sdb.db.Query(`SELECT name, x, y, z, note FROM marks ORDER BY ord ASC, name ASC`)
		if err == nil {
			defer rows.Close()
			for rows.Next() {
				var m Mark
				if rows.Scan(&m.Name, &m.Pos[0], &m.Pos[1], &m.Pos[2], &m.Note) == nil {
					ms.items = append(ms.items, m)
					if len(ms.items) >= MarkLimit {
						break
					}
				}
			}
		}
	}
	return ms
}

func (ms *MarkStore) upsertDBLocked(m Mark, ord int) {
	if ms.sdb == nil || ms.sdb.db == nil {
		return
	}
	_, _ = ms.sdb.db.Exec(`INSERT OR REPLACE INTO marks (name, x, y, z, note, ord) VALUES (?, ?, ?, ?, ?, ?)`,
		m.Name, m.Pos[0], m.Pos[1], m.Pos[2], m.Note, ord)
}

func (ms *MarkStore) deleteDBLocked(name string) {
	if ms.sdb == nil || ms.sdb.db == nil {
		return
	}
	_, _ = ms.sdb.db.Exec(`DELETE FROM marks WHERE name = ?`, name)
}

func (ms *MarkStore) List() []Mark {
	ms.mu.RLock()
	defer ms.mu.RUnlock()
	out := make([]Mark, len(ms.items))
	copy(out, ms.items)
	return out
}

func (ms *MarkStore) Find(name string) (Mark, bool) {
	ms.mu.RLock()
	defer ms.mu.RUnlock()
	for _, m := range ms.items {
		if m.Name == name {
			return m, true
		}
	}
	return Mark{}, false
}

func (ms *MarkStore) Save(name string, pos [3]int, note string) map[string]any {
	ms.mu.Lock()
	defer ms.mu.Unlock()
	entry := Mark{Name: name, Pos: pos, Note: note}
	for i := range ms.items {
		if ms.items[i].Name == name {
			ms.items[i] = entry
			ms.upsertDBLocked(entry, i)
			return map[string]any{"ok": true, "saved": entry, "count": len(ms.items)}
		}
	}
	if len(ms.items) >= MarkLimit {
		return map[string]any{
			"ok":     false,
			"reason": "limit_reached",
			"hint":   fmt.Sprintf("最多只能记住 %d 个地点，请先 delete 删掉一个再保存。", MarkLimit),
		}
	}
	ms.items = append(ms.items, entry)
	ms.upsertDBLocked(entry, len(ms.items)-1)
	return map[string]any{"ok": true, "saved": entry, "count": len(ms.items)}
}

func (ms *MarkStore) Remove(name string) map[string]any {
	ms.mu.Lock()
	defer ms.mu.Unlock()
	for i := range ms.items {
		if ms.items[i].Name == name {
			ms.items = append(ms.items[:i], ms.items[i+1:]...)
			ms.deleteDBLocked(name)
			return map[string]any{"ok": true, "deleted": name, "count": len(ms.items)}
		}
	}
	return map[string]any{"ok": false, "reason": "not_found", "hint": "没有找到这个名称的地点书签"}
}

// RenderForPrompt returns a compact multi-line summary of saved bookmarks for compaction handoffs.
func (ms *MarkStore) RenderForPrompt() string {
	ms.mu.RLock()
	defer ms.mu.RUnlock()
	if len(ms.items) == 0 {
		return ""
	}
	const maxMarksPrompt = 16
	start := 0
	if len(ms.items) > maxMarksPrompt {
		start = len(ms.items) - maxMarksPrompt
	}
	var sb strings.Builder
	for _, m := range ms.items[start:] {
		fmt.Fprintf(&sb, "- %s: [%d, %d, %d]", m.Name, m.Pos[0], m.Pos[1], m.Pos[2])
		if m.Note != "" {
			sb.WriteString(" (")
			sb.WriteString(m.Note)
			sb.WriteByte(')')
		}
		sb.WriteByte('\n')
	}
	if start > 0 {
		fmt.Fprintf(&sb, "...（共 %d 个书签，仅展示最新 %d 个，其余可用 mark list 查询）\n", len(ms.items), maxMarksPrompt)
	}
	return sb.String()
}
