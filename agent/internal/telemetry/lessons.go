package telemetry

import (
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Lesson represents a durable, generalizable game-mechanic insight, engineering procedure,
// or survival lesson learned by the agent across sessions (stored in telemetry.db).
type Lesson struct {
	ID         int64  `json:"id"`
	TSMs       int64  `json:"ts_ms"`
	UpdatedMs  int64  `json:"updated_ms,omitempty"`
	Topic      string `json:"topic"`
	Lesson     string `json:"lesson"`
	Tags       string `json:"tags,omitempty"`
	Source     string `json:"source,omitempty"`
	Hits       int    `json:"hits,omitempty"`
	UsedCount  int    `json:"used_count,omitempty"`
	LastUsedMs int64  `json:"last_used_ms,omitempty"`
	Evidence   string `json:"evidence,omitempty"`
}

// LessonUpdate lets the slow brain revise or retire an existing lesson based on fresh evidence
// (e.g. a corrected recipe, or a survival rule contradicted by the world/death digest).
type LessonUpdate struct {
	ID       int64  `json:"id"`
	Action   string `json:"action"` // replace/update/merge/rewrite or delete/remove
	Topic    string `json:"topic,omitempty"`
	Lesson   string `json:"lesson,omitempty"`
	Tags     string `json:"tags,omitempty"`
	Evidence string `json:"evidence,omitempty"`
}

// SaveLesson persists a reusable lesson into telemetry.db, deduplicating near-identical entries
// on the same topic/text so the knowledge base stays high-signal and bounded.
func SaveLesson(topic, lessonText, tags, source string) bool {
	dbPath := DBPath()
	topic = TruncateRunes(strings.TrimSpace(topic), 40)
	lessonText = TruncateRunes(strings.TrimSpace(lessonText), 240)
	tags = TruncateRunes(strings.TrimSpace(tags), 80)
	source = strings.TrimSpace(source)
	if source == "" {
		source = "agent"
	}
	if dbPath == "" || lessonText == "" {
		return false
	}
	db, err := sql.Open("sqlite", "file:"+dbPath+"?_pragma=busy_timeout=3000")
	if err != nil {
		return false
	}
	defer db.Close()

	nowMs := time.Now().UnixMilli()
	// Deduplicate strictly by exact lesson text so distinct lessons sharing a stage/topic are preserved.
	var existingID int64
	if err := db.QueryRow(`SELECT id FROM lessons WHERE lesson = ? LIMIT 1`, lessonText).Scan(&existingID); err == nil && existingID > 0 {
		_, _ = db.Exec(`UPDATE lessons SET ts_ms = ?, updated_ms = ?, hits = hits + 1 WHERE id = ?`, nowMs, nowMs, existingID)
		return true
	}
	_, err = db.Exec(`INSERT INTO lessons (ts_ms, updated_ms, topic, lesson, tags, source, hits) VALUES (?, ?, ?, ?, ?, ?, 0)`,
		nowMs, nowMs, topic, lessonText, tags, source)
	if err != nil {
		return false
	}
	// Cap total stored lessons at 120 (keep most revised / most used / most recent).
	_, _ = db.Exec(`DELETE FROM lessons WHERE id NOT IN (SELECT id FROM lessons ORDER BY used_count DESC, hits DESC, MAX(ts_ms, updated_ms) DESC LIMIT 120)`)
	return true
}

// ApplyLessonUpdates revises or removes existing lessons by id (slow-brain memory maintenance).
// It returns how many rows were changed.
func ApplyLessonUpdates(updates []LessonUpdate) int {
	dbPath := DBPath()
	if dbPath == "" || len(updates) == 0 {
		return 0
	}
	db, err := sql.Open("sqlite", "file:"+dbPath+"?_pragma=busy_timeout=3000")
	if err != nil {
		return 0
	}
	defer db.Close()
	nowMs := time.Now().UnixMilli()
	applied := 0
	for _, u := range updates {
		if u.ID <= 0 {
			continue
		}
		act := strings.ToLower(strings.TrimSpace(u.Action))
		switch act {
		case "delete", "remove", "drop", "archive":
			res, err := db.Exec(`DELETE FROM lessons WHERE id = ?`, u.ID)
			if err == nil {
				if n, _ := res.RowsAffected(); n > 0 {
					applied++
				}
			}
		case "", "replace", "update", "merge", "rewrite":
			text := TruncateRunes(strings.TrimSpace(u.Lesson), 240)
			topic := TruncateRunes(strings.TrimSpace(u.Topic), 40)
			tags := TruncateRunes(strings.TrimSpace(u.Tags), 80)
			evidence := TruncateRunes(strings.TrimSpace(u.Evidence), 200)
			if text == "" {
				continue
			}
			res, err := db.Exec(`
				UPDATE lessons SET
					lesson = ?,
					topic = CASE WHEN ? <> '' THEN ? ELSE topic END,
					tags = CASE WHEN ? <> '' THEN ? ELSE tags END,
					evidence = CASE WHEN ? <> '' THEN ? ELSE evidence END,
					updated_ms = ?,
					source = 'planner_revised'
				WHERE id = ?`,
				text, topic, topic, tags, tags, evidence, evidence, nowMs, u.ID)
			if err == nil {
				if n, _ := res.RowsAffected(); n > 0 {
					applied++
				}
			}
		}
	}
	return applied
}

// RecordLessonUse records that the given lessons were actually injected into a brain prompt.
// Combined with later death/progress evidence in the world digest, this lets the slow brain judge
// whether a lesson is still useful.
func RecordLessonUse(ids []int64) {
	dbPath := DBPath()
	if dbPath == "" || len(ids) == 0 {
		return
	}
	seen := make(map[int64]bool, len(ids))
	var uniq []int64
	for _, id := range ids {
		if id > 0 && !seen[id] {
			seen[id] = true
			uniq = append(uniq, id)
		}
	}
	if len(uniq) == 0 {
		return
	}
	db, err := sql.Open("sqlite", "file:"+dbPath+"?_pragma=busy_timeout=3000")
	if err != nil {
		return
	}
	defer db.Close()
	ph := make([]string, len(uniq))
	args := make([]any, 0, len(uniq)+1)
	args = append(args, time.Now().UnixMilli())
	for i, id := range uniq {
		ph[i] = "?"
		args = append(args, id)
	}
	_, _ = db.Exec(`UPDATE lessons SET used_count = used_count + 1, last_used_ms = ? WHERE id IN (`+strings.Join(ph, ",")+`)`, args...)
}

// RecallLessons retrieves up to `limit` relevant lessons matching `query` tokens (or most recent/hit when query is empty).
func RecallLessons(query string, limit int) []Lesson {
	dbPath := DBPath()
	if dbPath == "" {
		return nil
	}
	if limit <= 0 {
		limit = 5
	}
	db, err := sql.Open("sqlite", "file:"+dbPath+"?mode=ro&_pragma=busy_timeout(2000)")
	if err != nil {
		return nil
	}
	defer db.Close()

	rows, err := db.Query(`SELECT id, ts_ms, updated_ms, topic, lesson, tags, source, hits, used_count, last_used_ms, evidence
		FROM lessons ORDER BY CASE WHEN updated_ms > ts_ms THEN updated_ms ELSE ts_ms END DESC LIMIT 120`)
	if err != nil {
		return nil
	}
	defer rows.Close()

	var all []Lesson
	for rows.Next() {
		var l Lesson
		if rows.Scan(&l.ID, &l.TSMs, &l.UpdatedMs, &l.Topic, &l.Lesson, &l.Tags, &l.Source, &l.Hits, &l.UsedCount, &l.LastUsedMs, &l.Evidence) == nil {
			all = append(all, l)
		}
	}
	if len(all) == 0 {
		return nil
	}

	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		if len(all) > limit {
			return all[:limit]
		}
		return all
	}
	tokens := extractLessonTokens(q)
	// Lightweight bilingual/category alias expansion so English queries match Chinese lessons and vice versa.
	var expanded []string
	seenTok := make(map[string]bool)
	for _, tok := range tokens {
		if !seenTok[tok] {
			seenTok[tok] = true
			expanded = append(expanded, tok)
		}
		for _, alias := range lessonQueryAliases[tok] {
			if !seenTok[alias] {
				seenTok[alias] = true
				expanded = append(expanded, alias)
			}
		}
	}
	tokens = expanded
	type scored struct {
		l     Lesson
		score float64
	}
	var sc []scored
	for i, l := range all {
		hay := strings.ToLower(l.Topic + " " + l.Lesson + " " + l.Tags)
		matchScore := 0.0
		for _, tok := range tokens {
			if strings.Contains(hay, tok) {
				matchScore += 3.0
			}
		}
		// Require at least 1 lexical token match when a non-empty query was provided!
		if matchScore <= 0 {
			continue
		}
		s := matchScore + float64(len(all)-i)*0.01 + float64(l.Hits)*0.25 + float64(l.UsedCount)*0.05
		sc = append(sc, scored{l: l, score: s})
	}
	sort.Slice(sc, func(i, j int) bool { return sc[i].score > sc[j].score })
	if len(sc) > limit {
		sc = sc[:limit]
	}
	out := make([]Lesson, len(sc))
	for i := range sc {
		out[i] = sc[i].l
	}
	return out
}

// RecallLessonsWithRecent prefers lexical matches for the query, then fills remaining slots with
// the most recently revised lessons so the slow brain always sees the current knowledge base it can revise.
func RecallLessonsWithRecent(query string, limit int) []Lesson {
	if limit <= 0 {
		limit = 5
	}
	out := RecallLessons(query, limit)
	if len(out) >= limit {
		return out
	}
	seen := make(map[int64]bool, len(out))
	for _, l := range out {
		seen[l.ID] = true
	}
	for _, l := range RecallLessons("", 120) {
		if len(out) >= limit {
			break
		}
		if !seen[l.ID] {
			seen[l.ID] = true
			out = append(out, l)
		}
	}
	return out
}

var lessonQueryAliases = map[string][]string{
	"床": {"bed", "sleep", "睡觉"}, "bed": {"床", "睡觉"}, "睡觉": {"床", "bed", "sleep"}, "sleep": {"床", "睡觉"},
	"护甲": {"armor", "helmet", "chestplate", "leggings", "boots"}, "armor": {"护甲", "甲"},
	"甲":  {"护甲", "armor", "helmet", "chestplate", "leggings", "boots"},
	"头盔": {"helmet"}, "胸甲": {"chestplate"}, "护腿": {"leggings"}, "靴": {"boots"}, "靴子": {"boots"},
	"盾": {"shield"}, "盾牌": {"shield"}, "shield": {"盾", "盾牌"},
	"剑": {"sword"}, "sword": {"剑"}, "镐": {"pickaxe"}, "pickaxe": {"镐"},
	"羊毛": {"wool"}, "wool": {"羊毛"}, "木板": {"planks", "plank"}, "planks": {"木板"},
	"原木": {"log", "logs"}, "木": {"wood", "log", "planks"}, "log": {"原木"},
	"铁": {"iron"}, "iron": {"铁"}, "铜": {"copper"}, "copper": {"铜"}, "钻": {"diamond"}, "diamond": {"钻石"},
	"煤": {"coal"}, "coal": {"煤"}, "石": {"stone", "cobblestone"},
	"夜": {"night"}, "夜间": {"night"}, "night": {"夜", "夜间"},
	"死亡": {"death", "died", "死"}, "death": {"死亡"}, "死": {"死亡", "death"},
	"房": {"house", "shelter"}, "房屋": {"house"}, "house": {"房", "房屋"},
	"箱": {"chest", "barrel"}, "chest": {"箱"}, "熔炉": {"furnace"}, "furnace": {"熔炉"},
	"食物": {"food", "熟食", "吃"}, "food": {"食物", "熟食"}, "吃": {"food", "食物"},
	"骷髅": {"skeleton"}, "skeleton": {"骷髅"}, "僵尸": {"zombie"}, "zombie": {"僵尸"},
	"苦力怕": {"creeper"}, "creeper": {"苦力怕"}, "溺水": {"drown"}, "岩浆": {"lava"},
	"种子": {"seed", "seeds"}, "seed": {"种子"}, "小麦": {"wheat"},
	"剑盾": {"sword", "shield"},
}

func extractLessonTokens(q string) []string {
	f := strings.FieldsFunc(q, func(r rune) bool {
		return r == ' ' || r == ',' || r == '，' || r == '。' || r == '/' || r == ';' || r == '；' || r == ':' || r == '：' || r == '\n' || r == '\t'
	})
	var out []string
	seen := make(map[string]bool)
	for _, tok := range f {
		if len([]rune(tok)) < 2 || seen[tok] {
			continue
		}
		seen[tok] = true
		out = append(out, tok)
	}
	return out
}

// FormatLessons renders recalled lessons as compact bullet lines for prompts/snapshots.
func FormatLessons(lessons []Lesson) string {
	if len(lessons) == 0 {
		return ""
	}
	var sb strings.Builder
	for _, l := range lessons {
		used := ""
		if l.UsedCount > 0 {
			used = fmt.Sprintf("（已引用%d次）", l.UsedCount)
		}
		ev := ""
		if strings.TrimSpace(l.Evidence) != "" {
			ev = fmt.Sprintf("〔依据：%s〕", TruncateRunes(strings.TrimSpace(l.Evidence), 80))
		}
		if l.Topic != "" {
			fmt.Fprintf(&sb, "- #%d [%s] %s%s%s\n", l.ID, l.Topic, l.Lesson, used, ev)
		} else {
			fmt.Fprintf(&sb, "- #%d %s%s%s\n", l.ID, l.Lesson, used, ev)
		}
	}
	return strings.TrimSpace(sb.String())
}
