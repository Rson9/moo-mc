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
	ID     int64  `json:"id"`
	TSMs   int64  `json:"ts_ms"`
	Topic  string `json:"topic"`
	Lesson string `json:"lesson"`
	Tags   string `json:"tags,omitempty"`
	Source string `json:"source,omitempty"`
	Hits   int    `json:"hits,omitempty"`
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
	db, err := sql.Open("sqlite", dbPath+"?_pragma=busy_timeout(3000)")
	if err != nil {
		return false
	}
	defer db.Close()

	nowMs := time.Now().UnixMilli()
	// Deduplicate exact lesson text or update same non-empty topic if nearly identical.
	var existingID int64
	if err := db.QueryRow(`SELECT id FROM lessons WHERE lesson = ? LIMIT 1`, lessonText).Scan(&existingID); err == nil && existingID > 0 {
		_, _ = db.Exec(`UPDATE lessons SET ts_ms = ?, hits = hits + 1 WHERE id = ?`, nowMs, existingID)
		return true
	}
	if topic != "" {
		if err := db.QueryRow(`SELECT id FROM lessons WHERE topic = ? AND source = ? LIMIT 1`, topic, source).Scan(&existingID); err == nil && existingID > 0 {
			_, _ = db.Exec(`UPDATE lessons SET ts_ms = ?, lesson = ?, tags = ?, hits = hits + 1 WHERE id = ?`, nowMs, lessonText, tags, existingID)
			return true
		}
	}
	_, err = db.Exec(`INSERT INTO lessons (ts_ms, topic, lesson, tags, source, hits) VALUES (?, ?, ?, ?, ?, 0)`,
		nowMs, topic, lessonText, tags, source)
	if err != nil {
		return false
	}
	// Cap total stored lessons at 120 (keep most recent / most hit).
	_, _ = db.Exec(`DELETE FROM lessons WHERE id NOT IN (SELECT id FROM lessons ORDER BY hits DESC, ts_ms DESC LIMIT 120)`)
	return true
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

	rows, err := db.Query(`SELECT id, ts_ms, topic, lesson, tags, source, hits FROM lessons ORDER BY ts_ms DESC LIMIT 120`)
	if err != nil {
		return nil
	}
	defer rows.Close()

	var all []Lesson
	for rows.Next() {
		var l Lesson
		if rows.Scan(&l.ID, &l.TSMs, &l.Topic, &l.Lesson, &l.Tags, &l.Source, &l.Hits) == nil {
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
		s := matchScore + float64(len(all)-i)*0.01 + float64(l.Hits)*0.25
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
		if l.Topic != "" {
			fmt.Fprintf(&sb, "- [%s] %s\n", l.Topic, l.Lesson)
		} else {
			fmt.Fprintf(&sb, "- %s\n", l.Lesson)
		}
	}
	return strings.TrimSpace(sb.String())
}
