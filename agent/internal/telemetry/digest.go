package telemetry

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
)

// openTelemetryRO opens a read-only snapshot of telemetry.db for digest queries.
func openTelemetryRO() (*sql.DB, bool) {
	dbPath := DBPath()
	if dbPath == "" {
		return nil, false
	}
	db, err := sql.Open("sqlite", "file:"+dbPath+"?mode=ro&_pragma=busy_timeout(2000)")
	if err != nil {
		return nil, false
	}
	return db, true
}

// currentWorldStart returns the active world's cumulative start timestamp (independent of planner waterline resets).
func currentWorldStart(db *sql.DB) (firstTs int64, id, build string, ok bool) {
	id = WorldID()
	if id != "" {
		if err := db.QueryRow(`SELECT build, first_ts_ms FROM worlds WHERE id = ?`, id).Scan(&build, &firstTs); err == nil && firstTs > 0 {
			return firstTs, id, build, true
		}
	}
	_ = db.QueryRow(`SELECT COALESCE(MIN(ts_ms),0) FROM progress`).Scan(&firstTs)
	if firstTs <= 0 {
		_ = db.QueryRow(`SELECT COALESCE(MIN(ts_ms),0) FROM tool_calls`).Scan(&firstTs)
	}
	return firstTs, id, build, firstTs > 0
}

type progressSnap struct {
	ts            int64
	invValue      float64
	isNight       int
	pickTier      int
	structures    int
	structTotal   int
	structMissing int
	pois          int
}

func loadProgressSnaps(db *sql.DB, sinceMs int64) []progressSnap {
	q := `SELECT ts_ms, inv_value, is_night, pick_tier, structures, struct_total, struct_missing, pois FROM progress`
	args := []any{}
	if sinceMs > 0 {
		q += ` WHERE ts_ms >= ?`
		args = append(args, sinceMs)
	}
	q += ` ORDER BY ts_ms ASC`
	rows, err := db.Query(q, args...)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []progressSnap
	for rows.Next() {
		var p progressSnap
		if rows.Scan(&p.ts, &p.invValue, &p.isNight, &p.pickTier, &p.structures, &p.structTotal, &p.structMissing, &p.pois) == nil {
			out = append(out, p)
		}
	}
	return out
}

func snapAt(snaps []progressSnap, ts int64) *progressSnap {
	if len(snaps) == 0 {
		return nil
	}
	i := sort.Search(len(snaps), func(i int) bool { return snaps[i].ts > ts })
	if i == 0 {
		return &snaps[0]
	}
	return &snaps[i-1]
}

func classifyDeathCause(reason string) string {
	r := strings.ToLower(reason)
	switch {
	case strings.Contains(r, "drown"):
		return "溺水"
	case strings.Contains(r, "arrow"):
		return "骷髅箭"
	case strings.Contains(r, "explosion") || strings.Contains(r, "creeper"):
		return "苦力怕爆炸"
	case strings.Contains(r, "lava"):
		return "岩浆"
	case strings.Contains(r, "fall"):
		return "摔落"
	case strings.Contains(r, "starve"):
		return "饿死"
	case strings.Contains(r, "freeze"):
		return "冻死"
	case strings.Contains(r, "infire") || strings.Contains(r, "onfire") || strings.Contains(r, "fire"):
		return "烧死"
	case strings.Contains(r, "wither"):
		return "凋零"
	case strings.Contains(r, "magic") || strings.Contains(r, "witch"):
		return "魔法"
	case strings.Contains(r, "player"):
		return "玩家"
	}
	if i := strings.Index(r, "minecraft."); i >= 0 {
		rest := r[i+len("minecraft."):]
		for _, sep := range []string{")", "）", " ", "，", ",", "("} {
			if j := strings.Index(rest, sep); j >= 0 {
				rest = rest[:j]
			}
		}
		rest = strings.TrimSpace(rest)
		switch rest {
		case "zombie":
			return "僵尸"
		case "skeleton":
			return "骷髅"
		case "creeper":
			return "苦力怕"
		case "spider":
			return "蜘蛛"
		case "enderman":
			return "末影人"
		case "drowned":
			return "溺尸"
		case "husk":
			return "尸壳"
		case "stray":
			return "流浪者"
		case "zombie_villager":
			return "僵尸村民"
		default:
			if rest != "" {
				return rest
			}
		}
	}
	return "其他"
}

func isRebuildGearItem(name string) bool {
	switch name {
	case "crafting_table", "furnace", "chest", "shield":
		return true
	}
	for _, suf := range []string{"_pickaxe", "_sword", "_axe", "_shovel", "_hoe", "_helmet", "_chestplate", "_leggings", "_boots"} {
		if strings.HasSuffix(name, suf) {
			return true
		}
	}
	return false
}

// WorldDigest summarizes the whole current world session from telemetry.db (independent of the
// slow-brain's rolling diagnostic waterline), so the slow brain can spot cross-event patterns:
// death rate/causes/losses, repeated gear rebuilds, gathering efficiency, time allocation and progress.
func WorldDigest() string {
	db, ok := openTelemetryRO()
	if !ok {
		return ""
	}
	defer db.Close()
	firstTs, id, build, ok := currentWorldStart(db)
	if !ok {
		return ""
	}
	now := time.Now().UnixMilli()
	elapsedSec := float64(now-firstTs) / 1000
	if elapsedSec < 1 {
		elapsedSec = 1
	}
	snaps := loadProgressSnaps(db, firstTs)

	var lines []string
	head := fmt.Sprintf("世界 %s", id)
	if build != "" {
		head += fmt.Sprintf("（build %s）", build)
	}
	head += fmt.Sprintf(" 已运行 %.1fh", elapsedSec/3600)
	lines = append(lines, head)

	// 1. Deaths, causes, night share, inventory value at death.
	type deathRow struct {
		ts          int64
		dim, reason string
		x, y, z     int64
		hostile     string
		loop        int
	}
	dq := `SELECT ts_ms, dim, reason, x, y, z, COALESCE(hostile_nearby,''), death_loop FROM vitals WHERE ts_ms >= ? AND kind = 'death' ORDER BY ts_ms ASC`
	drows, err := db.Query(dq, firstTs)
	var deaths []deathRow
	if err == nil {
		for drows.Next() {
			var d deathRow
			if drows.Scan(&d.ts, &d.dim, &d.reason, &d.x, &d.y, &d.z, &d.hostile, &d.loop) == nil {
				deaths = append(deaths, d)
			}
		}
		drows.Close()
	}
	if len(deaths) == 0 {
		lines = append(lines, "死亡 0 次")
	} else {
		causes := map[string]int{}
		nightDeaths := 0
		sumInv, maxInv := 0.0, 0.0
		for _, d := range deaths {
			causes[classifyDeathCause(d.reason)]++
			if p := snapAt(snaps, d.ts); p != nil {
				if p.isNight != 0 {
					nightDeaths++
				}
				sumInv += p.invValue
				if p.invValue > maxInv {
					maxInv = p.invValue
				}
			}
		}
		type cpair struct {
			k string
			n int
		}
		var cs []cpair
		for k, n := range causes {
			cs = append(cs, cpair{k, n})
		}
		sort.Slice(cs, func(i, j int) bool {
			if cs[i].n != cs[j].n {
				return cs[i].n > cs[j].n
			}
			return cs[i].k < cs[j].k
		})
		var cstrs []string
		for i, c := range cs {
			if i >= 4 {
				break
			}
			cstrs = append(cstrs, fmt.Sprintf("%s×%d", c.k, c.n))
		}
		lines = append(lines, fmt.Sprintf("死亡 %d 次（%.2f次/h，夜间%d次，死因：%s）；死前背包均值%.0f、最高%.0f",
			len(deaths), float64(len(deaths))/(elapsedSec/3600), nightDeaths, strings.Join(cstrs, "/"),
			sumInv/float64(len(deaths)), maxInv))
	}

	// 2. Repeated tool/armor/station crafting (death tax).
	rebuild := map[string]int{}
	tq := `SELECT args FROM tool_calls WHERE ts_ms >= ? AND tool = 'use' AND ok = 1`
	trows, err := db.Query(tq, firstTs)
	if err == nil {
		for trows.Next() {
			var args string
			if trows.Scan(&args) != nil {
				continue
			}
			var a map[string]any
			if json.Unmarshal([]byte(args), &a) != nil {
				continue
			}
			if act, _ := a["action"].(string); act != "craft" {
				continue
			}
			item, _ := a["item"].(string)
			if item != "" && isRebuildGearItem(item) {
				rebuild[item]++
			}
		}
		trows.Close()
	}
	if len(rebuild) > 0 {
		type ipair struct {
			k string
			n int
		}
		var rs []ipair
		for k, n := range rebuild {
			rs = append(rs, ipair{k, n})
		}
		sort.Slice(rs, func(i, j int) bool {
			if rs[i].n != rs[j].n {
				return rs[i].n > rs[j].n
			}
			return rs[i].k < rs[j].k
		})
		var rstrs []string
		for i, r := range rs {
			if i >= 6 {
				break
			}
			rstrs = append(rstrs, fmt.Sprintf("%s×%d", r.k, r.n))
		}
		lines = append(lines, "工具/装备/工位合成次数："+strings.Join(rstrs, "、"))
	}

	// 3. Block gathering efficiency and dominant failure reasons.
	bq := `SELECT block, ok, COALESCE(reason,''), COUNT(*) FROM block_ops WHERE ts_ms >= ? AND op = 'dig' GROUP BY block, ok, reason`
	brows, err := db.Query(bq, firstTs)
	if err == nil {
		type bstat struct {
			attempts, ok int
			fails        map[string]int
		}
		stats := map[string]*bstat{}
		for brows.Next() {
			var blk, reason string
			var okv, cnt int
			if brows.Scan(&blk, &okv, &reason, &cnt) != nil || blk == "" {
				continue
			}
			st := stats[blk]
			if st == nil {
				st = &bstat{fails: map[string]int{}}
				stats[blk] = st
			}
			st.attempts += cnt
			if okv == 1 {
				st.ok += cnt
			} else if reason != "" {
				// Normalize coordinate-bearing reasons (e.g. blocked_by_los:oak_leaves@[x,y,z]) to their category.
				norm := reason
				if i := strings.Index(norm, ":"); i > 0 {
					norm = norm[:i]
				}
				st.fails[norm] += cnt
			}
		}
		brows.Close()
		type bpair struct {
			k string
			s *bstat
		}
		var bs []bpair
		for k, s := range stats {
			if s.attempts >= 8 {
				bs = append(bs, bpair{k, s})
			}
		}
		sort.Slice(bs, func(i, j int) bool {
			if bs[i].s.attempts != bs[j].s.attempts {
				return bs[i].s.attempts > bs[j].s.attempts
			}
			return bs[i].k < bs[j].k
		})
		var gstrs []string
		for i, b := range bs {
			if i >= 4 {
				break
			}
			pct := float64(b.s.ok) * 100 / float64(b.s.attempts)
			s := fmt.Sprintf("%s %d次/成功%d(%.0f%%)", b.k, b.s.attempts, b.s.ok, pct)
			topReason, topN := "", 0
			for r, n := range b.s.fails {
				if n > topN || (n == topN && r < topReason) {
					topReason, topN = r, n
				}
			}
			if topReason != "" {
				if i := strings.Index(topReason, ":"); i > 0 {
					topReason = topReason[:i]
				}
				s += fmt.Sprintf(" 失败主因%s×%d", topReason, topN)
			}
			gstrs = append(gstrs, s)
		}
		if len(gstrs) > 0 {
			lines = append(lines, "挖掘效率："+strings.Join(gstrs, "；"))
		}
	}

	// 4. Time allocation across LLM thinking / planning / tool execution.
	var bTurns, pRuns, tCalls int64
	var bMs, pMs, tMs int64
	_ = db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(llm_ms),0) FROM brain_turns WHERE ts_ms >= ?`, firstTs).Scan(&bTurns, &bMs)
	_ = db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(latency_ms),0) FROM planner_runs WHERE ts_ms >= ?`, firstTs).Scan(&pRuns, &pMs)
	_ = db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(dur_ms),0) FROM tool_calls WHERE ts_ms >= ?`, firstTs).Scan(&tCalls, &tMs)
	wallMs := elapsedSec * 1000
	if wallMs > 0 && (bTurns+pRuns+tCalls) > 0 {
		thinkPct := float64(bMs+pMs) * 100 / wallMs
		toolPct := float64(tMs) * 100 / wallMs
		lines = append(lines, fmt.Sprintf("耗时占比：LLM思考%.0f%%（快脑%d轮/%.0fs + 慢脑%d次/%.0fs）、工具执行%.0f%%（%d次）",
			thinkPct, bTurns, float64(bMs)/1000, pRuns, float64(pMs)/1000, toolPct, tCalls))
	}

	// 4b. Cerebellum (local autonomous policy) behavior facts: action volume and reward outcomes.
	if arows, err := db.Query(`SELECT chosen_goal, COUNT(*), COALESCE(AVG(reward),0) FROM auto_steps WHERE ts_ms >= ? GROUP BY chosen_goal ORDER BY COUNT(*) DESC LIMIT 8`, firstTs); err == nil {
		var total int
		var items []string
		for arows.Next() {
			var goal string
			var n int
			var avg float64
			if arows.Scan(&goal, &n, &avg) == nil {
				total += n
				items = append(items, fmt.Sprintf("%s×%d(平均奖励%+.2f)", goal, n, avg))
			}
		}
		arows.Close()
		if total > 0 {
			lines = append(lines, fmt.Sprintf("小脑自主步：%d 次；动作分布：%s", total, strings.Join(items, "、")))
		}
		recentSince := now - 30*60*1000
		if recentSince < firstTs {
			recentSince = firstTs
		}
		var rn int
		var ravg float64
		if err := db.QueryRow(`SELECT COUNT(*), COALESCE(AVG(reward),0) FROM auto_steps WHERE ts_ms >= ?`, recentSince).Scan(&rn, &ravg); err == nil && rn > 0 {
			lines = append(lines, fmt.Sprintf("小脑近30分钟：%d 步，平均奖励%+.2f", rn, ravg))
		}
	}

	// 4b2. Pathfinding health facts: success/arrival rate, failure reasons, search effort.
	var pfN, pfOK, pfArr, pfStuck, pfNoPath, pfTimeout, pfBroken, pfPlaced int64
	var pfNodes, pfPlanMs int64
	if err := db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(ok),0), COALESCE(SUM(arrived),0),
		COALESCE(SUM(CASE WHEN reason='stuck' THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN reason='no_path' THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN reason='timeout' THEN 1 ELSE 0 END),0),
		COALESCE(SUM(blocks_broken),0), COALESCE(SUM(blocks_placed),0),
		COALESCE(CAST(AVG(nodes_expanded) AS INTEGER),0), COALESCE(CAST(AVG(plan_ms) AS INTEGER),0)
		FROM pathfinds WHERE ts_ms >= ?`, firstTs).Scan(&pfN, &pfOK, &pfArr, &pfStuck, &pfNoPath, &pfTimeout, &pfBroken, &pfPlaced, &pfNodes, &pfPlanMs); err == nil && pfN > 0 {
		lines = append(lines, fmt.Sprintf("寻路：%d次，成功%.0f%%/到达%.0f%%（stuck %d, no_path %d, timeout %d；均扩节点%d，均规划%dms；破%d/放%d块）",
			pfN, float64(pfOK)*100/float64(pfN), float64(pfArr)*100/float64(pfN), pfStuck, pfNoPath, pfTimeout, pfNodes, pfPlanMs, pfBroken, pfPlaced))
	}

	// 4c. Cumulative tool/action failure reasons (facts for the slow brain to spot recurring blockers).
	if frows, err := db.Query(`SELECT COALESCE(NULLIF(reason,''),tool), COUNT(*) c FROM tool_calls WHERE ts_ms >= ? AND ok = 0 GROUP BY 1 ORDER BY c DESC LIMIT 5`, firstTs); err == nil {
		var parts []string
		for frows.Next() {
			var reason string
			var n int
			if frows.Scan(&reason, &n) == nil && reason != "" {
				parts = append(parts, fmt.Sprintf("%s×%d", reason, n))
			}
		}
		frows.Close()
		if len(parts) > 0 {
			lines = append(lines, "工具失败主因："+strings.Join(parts, "、"))
		}
	}

	// 5. Progress snapshot: inventory value curve, pick tier, structures.
	if len(snaps) > 0 {
		last := snaps[len(snaps)-1]
		sumInv, maxInv := 0.0, 0.0
		maxPick := 0
		for _, p := range snaps {
			sumInv += p.invValue
			if p.invValue > maxInv {
				maxInv = p.invValue
			}
			if p.pickTier > maxPick {
				maxPick = p.pickTier
			}
		}
		s := fmt.Sprintf("进度：背包价值当前%.0f（平均%.0f/峰值%.0f），镐等级当前%d/最高%d",
			last.invValue, sumInv/float64(len(snaps)), maxInv, last.pickTier, maxPick)
		if last.structTotal > 0 || last.structures > 0 {
			s += fmt.Sprintf("，已建结构%d/%d", last.structures, last.structTotal)
			if last.structMissing > 0 {
				s += fmt.Sprintf("（缺%d）", last.structMissing)
			}
		}
		lines = append(lines, s)
	}

	out := strings.Join(lines, "\n")
	return TruncateRunes(out, 3200)
}

func shortToolCall(tool, args string, ok bool, reason string) string {
	label := tool
	var a map[string]any
	if json.Unmarshal([]byte(args), &a) == nil {
		if act, _ := a["action"].(string); act != "" {
			label += ":" + act
		}
		for _, k := range []string{"item", "target", "target_entity"} {
			if v, ok := a[k]; ok && v != nil {
				s := fmt.Sprint(v)
				if s != "" && s != "<nil>" {
					label += " " + s
					break
				}
			}
		}
		if label == tool {
			if v, ok := a["description"].(string); ok && v != "" {
				label += " " + v
			}
		}
	}
	if ok {
		label += "✓"
	} else {
		label += "✘" + reason
	}
	return TruncateRunes(label, 46)
}

// RecentDeathsDigest renders per-death post-mortem facts for the latest deaths:
// cause, day/night, position, inventory value before death, armor/lost items (when recorded),
// and the last 3 actions taken before dying.
func RecentDeathsDigest(limit int) string {
	db, ok := openTelemetryRO()
	if !ok {
		return ""
	}
	defer db.Close()
	firstTs, _, _, ok := currentWorldStart(db)
	if !ok {
		return ""
	}
	if limit <= 0 {
		limit = 5
	}
	snaps := loadProgressSnaps(db, firstTs)
	q := `SELECT ts_ms, dim, reason, x, y, z, COALESCE(hostile_nearby,''), death_loop FROM vitals WHERE ts_ms >= ? AND kind = 'death' ORDER BY ts_ms DESC LIMIT ?`
	rows, err := db.Query(q, firstTs, limit)
	if err != nil {
		return ""
	}
	type deathRow struct {
		ts          int64
		dim, reason string
		x, y, z     int64
		hostile     string
		loop        int
	}
	var ds []deathRow
	for rows.Next() {
		var d deathRow
		if rows.Scan(&d.ts, &d.dim, &d.reason, &d.x, &d.y, &d.z, &d.hostile, &d.loop) == nil {
			ds = append(ds, d)
		}
	}
	rows.Close()
	if len(ds) == 0 {
		return ""
	}
	var lines []string
	for i := len(ds) - 1; i >= 0; i-- {
		d := ds[i]
		var parts []string
		parts = append(parts, time.UnixMilli(d.ts).Format("01-02 15:04"))
		dayNight := "昼"
		invVal := 0.0
		hasInv := false
		if p := snapAt(snaps, d.ts); p != nil {
			if p.isNight != 0 {
				dayNight = "夜"
			}
			invVal = p.invValue
			hasInv = true
		}
		parts = append(parts, dayNight, classifyDeathCause(d.reason), fmt.Sprintf("@[%d,%d,%d]", d.x, d.y, d.z))
		if hasInv {
			parts = append(parts, fmt.Sprintf("死前背包值%.0f", invVal))
		}
		if d.hostile == "true" || d.hostile == "1" {
			parts = append(parts, "近敌")
		}
		if d.loop != 0 {
			parts = append(parts, "连死")
		}
		// Rich post-mortem payload (armor + lost items) emitted at death time.
		var payload []byte
		if err := db.QueryRow(`SELECT payload FROM misc_events WHERE event = 'death_postmortem' AND ts_ms BETWEEN ? AND ? ORDER BY ABS(ts_ms - ?) LIMIT 1`,
			d.ts-3000, d.ts+3000, d.ts).Scan(&payload); err == nil && len(payload) > 0 {
			var pm struct {
				Armor     []string       `json:"armor"`
				LossItems map[string]int `json:"loss_items"`
			}
			if json.Unmarshal(payload, &pm) == nil {
				if len(pm.Armor) > 0 {
					parts = append(parts, "装备:"+strings.Join(pm.Armor, "/"))
				}
				if len(pm.LossItems) > 0 {
					type kv struct {
						k string
						n int
					}
					var kvs []kv
					for k, n := range pm.LossItems {
						kvs = append(kvs, kv{k, n})
					}
					sort.Slice(kvs, func(a, b int) bool {
						if kvs[a].n != kvs[b].n {
							return kvs[a].n > kvs[b].n
						}
						return kvs[a].k < kvs[b].k
					})
					var its []string
					for j, e := range kvs {
						if j >= 4 {
							its = append(its, fmt.Sprintf("+%d项", len(kvs)-j))
							break
						}
						its = append(its, fmt.Sprintf("%s×%d", e.k, e.n))
					}
					parts = append(parts, "丢失:"+strings.Join(its, ","))
				}
			}
		}
		// Recent cerebellum (auto_steps) decisions before death, if the bot was in autonomous mode.
		cq := `SELECT chosen_goal, COALESCE(action,''), COALESCE(reward,0), COALESCE(focus,'') FROM auto_steps WHERE ts_ms BETWEEN ? AND ? ORDER BY ts_ms DESC LIMIT 2`
		if crows, err := db.Query(cq, d.ts-180000, d.ts); err == nil {
			var carr []string
			for crows.Next() {
				var goal, action, focus string
				var rew float64
				if crows.Scan(&goal, &action, &rew, &focus) == nil && goal != "" {
					carr = append(carr, fmt.Sprintf("%s→%s(奖励%+.1f)", goal, action, rew))
				}
			}
			crows.Close()
			if len(carr) > 0 {
				parts = append(parts, "小脑:"+strings.Join(carr, " / "))
			}
		}
		// Last 3 actions before death.
		aq := `SELECT tool, COALESCE(args,''), ok, COALESCE(reason,'') FROM tool_calls WHERE ts_ms <= ? ORDER BY ts_ms DESC LIMIT 3`
		arows, err := db.Query(aq, d.ts)
		if err == nil {
			var acts []string
			for arows.Next() {
				var tool, args, reason string
				var okv int
				if arows.Scan(&tool, &args, &okv, &reason) == nil {
					acts = append(acts, shortToolCall(tool, args, okv == 1, reason))
				}
			}
			arows.Close()
			if len(acts) > 0 {
				parts = append(parts, "前3步:"+strings.Join(acts, " / "))
			}
		}
		lines = append(lines, "- "+TruncateRunes(strings.Join(parts, " "), 260))
	}
	return strings.Join(lines, "\n")
}
