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

// normalizeLessonText strips whitespace/punctuation and lowercases for fuzzy dedupe/similarity.
func normalizeLessonText(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || (r >= 0x4e00 && r <= 0x9fff) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func lessonBigrams(norm string) map[string]struct{} {
	rs := []rune(norm)
	out := make(map[string]struct{}, len(rs))
	if len(rs) < 2 {
		if norm != "" {
			out[norm] = struct{}{}
		}
		return out
	}
	for i := 0; i+1 < len(rs); i++ {
		out[string(rs[i:i+2])] = struct{}{}
	}
	return out
}

// lessonSimilarity returns a 0..1 similarity based on containment + character-bigram Jaccard.
func lessonSimilarity(aNorm, bNorm string) float64 {
	if aNorm == "" || bNorm == "" {
		return 0
	}
	if aNorm == bNorm {
		return 1
	}
	ra, rb := []rune(aNorm), []rune(bNorm)
	if strings.Contains(aNorm, bNorm) || strings.Contains(bNorm, aNorm) {
		short, long := len(ra), len(rb)
		if short > long {
			short, long = long, short
		}
		if long > 0 && float64(short)/float64(long) >= 0.55 {
			return 0.90
		}
	}
	ba, bb := lessonBigrams(aNorm), lessonBigrams(bNorm)
	inter := 0
	for k := range ba {
		if _, ok := bb[k]; ok {
			inter++
		}
	}
	union := len(ba) + len(bb) - inter
	if union == 0 {
		return 0
	}
	return float64(inter) / float64(union)
}

// SaveLesson persists a reusable lesson into telemetry.db, merging near-identical text or
// same-topic entries instead of appending duplicates. The library is capped at 80 entries;
// curated rules are protected from eviction, while dynamic entries evict oldest-first (never
// by used_count, which used to lock stale high-use entries in place forever).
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
	newNorm := normalizeLessonText(lessonText)
	newTopicNorm := normalizeLessonText(topic)

	rows, err := db.Query(`SELECT id, topic, lesson FROM lessons ORDER BY id`)
	if err == nil {
		type cmatch struct {
			id    int64
			topic string
			score float64
		}
		var best cmatch
		for rows.Next() {
			var id int64
			var et, el string
			if rows.Scan(&id, &et, &el) != nil {
				continue
			}
			oldNorm := normalizeLessonText(el)
			if oldNorm == "" {
				continue
			}
			if oldNorm == newNorm {
				best = cmatch{id: id, topic: et, score: 2}
				break
			}
			sim := lessonSimilarity(oldNorm, newNorm)
			if newTopicNorm != "" && normalizeLessonText(et) == newTopicNorm {
				if sim < 0.60 {
					sim = 0.60
				}
			}
			if sim > best.score {
				best = cmatch{id: id, topic: et, score: sim}
			}
		}
		rows.Close()
		if best.id > 0 && best.score >= 0.55 {
			// Merge: revise the existing entry in place instead of growing the library.
			_, _ = db.Exec(`UPDATE lessons SET ts_ms = ?, updated_ms = ?, lesson = ?, topic = CASE WHEN ? <> '' THEN ? ELSE topic END,
				tags = CASE WHEN ? <> '' THEN ? ELSE tags END, source = ?, hits = hits + 1 WHERE id = ?`,
				nowMs, nowMs, lessonText, topic, topic, tags, tags, source, best.id)
			return true
		}
	} else if rows != nil {
		rows.Close()
	}

	_, err = db.Exec(`INSERT INTO lessons (ts_ms, updated_ms, topic, lesson, tags, source, hits) VALUES (?, ?, ?, ?, ?, ?, 0)`,
		nowMs, nowMs, topic, lessonText, tags, source)
	if err != nil {
		return false
	}
	// Cap total stored lessons at 80: keep curated rules, then newest dynamic entries.
	_, _ = db.Exec(`DELETE FROM lessons WHERE id NOT IN (
		SELECT id FROM lessons
		ORDER BY CASE WHEN source = 'curated' THEN 1 ELSE 0 END DESC, MAX(ts_ms, updated_ms) DESC, id DESC
		LIMIT 80)`)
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
		// Ranking depends on current text relevance + recency only. used_count/hits are analytics,
		// NOT ranking signals: rewarding historic injection frequency created a stale-lesson feedback loop.
		s := matchScore + float64(len(all)-i)*0.01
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

// FormatLessonsMaintenance renders the full (bounded) lesson library for Slow-Brain maintenance:
// id + topic + lesson only, without usage counters/evidence, so every entry is visible/editable.
func FormatLessonsMaintenance(lessons []Lesson) string {
	if len(lessons) == 0 {
		return ""
	}
	var sb strings.Builder
	for _, l := range lessons {
		text := TruncateRunes(strings.TrimSpace(l.Lesson), 180)
		if l.Topic != "" {
			fmt.Fprintf(&sb, "- #%d [%s] %s\n", l.ID, l.Topic, text)
		} else {
			fmt.Fprintf(&sb, "- #%d %s\n", l.ID, text)
		}
	}
	return strings.TrimSpace(sb.String())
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
