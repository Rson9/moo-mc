package telemetry

import (
	"database/sql"
	"encoding/binary"
	"math"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func TestSQLiteWALTelemetryAndBinaryRLTrace(t *testing.T) {
	dir := t.TempDir()
	Init(dir)

	Emit("brain_turn", map[string]any{
		"wake_reason":      "startup",
		"model":            "hy4-flash",
		"tools":            []string{"go", "dig"},
		"prompt_tok":       12000,
		"cached_tok":       10000,
		"comp_tok":         234,
		"total_tok":        12234,
		"llm_ms":           1850,
		"ttft_ms":          220,
		"stream_ms":        1630,
		"turn_cooldown_ms": 250,
		"observe_masked":   true,
	})
	Emit("tool_call", map[string]any{
		"tool":       "go",
		"ok":         true,
		"dur_ms":     420,
		"dim":        "overworld",
		"pos_before": [3]int{1, 64, 2},
		"pos_after":  [3]int{10, 64, 2},
		"hp_before":  20.0,
		"hp_after":   20.0,
		"food":       18,
		"inv_used":   12,
	})
	Emit("pathfind", map[string]any{
		"dim":            "the_nether",
		"start":          [3]int{0, 70, 0},
		"goal":           [3]int{20, 70, 10},
		"dist":           22.4,
		"moved":          21.8,
		"underground":    true,
		"ok":             true,
		"arrived":        true,
		"replans":        2,
		"nodes_expanded": 345,
		"plan_ms":        18,
		"exec_ms":        4200,
		"blocks_broken":  3,
		"blocks_placed":  1,
	})
	Emit("goal_decision", map[string]any{
		"kind":            "optimal_tool",
		"dim":             "overworld",
		"target_block":    "iron_ore",
		"expected_blocks": 6,
		"chosen_tool":     "stone_pickaxe",
		"steps":           3,
		"est_sec":         12.5,
		"saved_sec":       99.0,
		"ok":              true,
		"dur_ms":          3100,
	})
	Emit("inv_eval", map[string]any{
		"kind":        "auto_equip",
		"dim":         "overworld",
		"used_slots":  24,
		"equip_count": 2,
		"detail":      "iron_chestplate,shield",
	})

	var obs, nextObs [ObsVecDim]float32
	obs[0] = 0.75
	obs[1] = 0.90
	obs[13] = 0.50
	obs[31] = 1.0
	obs[35] = 1.0
	nextObs[0] = 0.80
	nextObs[13] = 0.45
	EmitRLTraceFull(RLTraceRecord{
		Source:      "auto",
		Dim:         "overworld",
		EpisodeID:   "ep-1",
		ChosenBy:    "nn",
		PolicyVer:   "moow-v2",
		Model:       "hy4-flash",
		ValidMask:   0x015,
		Obs:         obs,
		HasNextObs:  true,
		NextObs:     nextObs,
		Action:      "craft_tool",
		Reward:      2.5,
		DeltaInvVal: 18.5,
		DeltaY:      2,
		DeltaHP:     0.5,
		Done:        false,
		OK:          true,
		DurMs:       850,
	})
	Close()

	dbPath := filepath.Join(dir, "telemetry.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open telemetry.db: %v", err)
	}
	defer db.Close()

	var wake string
	var toolCnt, llmMs, obsMasked int
	if err := db.QueryRow(`SELECT wake_reason, tool_count, llm_ms, observe_masked FROM brain_turns`).Scan(&wake, &toolCnt, &llmMs, &obsMasked); err != nil {
		t.Fatalf("query brain_turns: %v", err)
	}
	if wake != "startup" || toolCnt != 2 || llmMs != 1850 || obsMasked != 1 {
		t.Fatalf("unexpected brain_turn row: wake=%q cnt=%d llmMs=%d masked=%d", wake, toolCnt, llmMs, obsMasked)
	}

	var nodes, broken int
	if err := db.QueryRow(`SELECT nodes_expanded, blocks_broken FROM pathfinds WHERE dim='the_nether'`).Scan(&nodes, &broken); err != nil {
		t.Fatalf("query pathfinds: %v", err)
	}
	if nodes != 345 || broken != 3 {
		t.Fatalf("unexpected pathfinds row: nodes=%d broken=%d", nodes, broken)
	}

	var chosenTool string
	if err := db.QueryRow(`SELECT chosen_tool FROM goal_decisions WHERE target_block='iron_ore'`).Scan(&chosenTool); err != nil {
		t.Fatalf("query goal_decisions: %v", err)
	}
	if chosenTool != "stone_pickaxe" {
		t.Fatalf("unexpected chosen_tool: %q", chosenTool)
	}

	var source, chosenBy, action, epID string
	var blob, nextBlob []byte
	var reward, deltaInv float32
	var obsVer, actVer, validMask int
	if err := db.QueryRow(`SELECT source, chosen_by, action, episode_id, reward, delta_inv_val, obs_schema_ver, action_exec_ver, valid_mask, obs_blob, next_obs_blob FROM rl_traces`).
		Scan(&source, &chosenBy, &action, &epID, &reward, &deltaInv, &obsVer, &actVer, &validMask, &blob, &nextBlob); err != nil {
		t.Fatalf("query rl_traces: %v", err)
	}
	if source != "auto" || chosenBy != "nn" || action != "craft_tool" || epID != "ep-1" || reward != 2.5 || deltaInv != 18.5 || obsVer != ObsSchemaVer || actVer != ActionExecVer || validMask != 0x015 || len(blob) != ObsVecDim*4 || len(nextBlob) != ObsVecDim*4 {
		t.Fatalf("unexpected rl_trace: src=%q by=%q act=%q ep=%q rew=%v dInv=%v ver=%d/%d mask=%x lens=%d/%d", source, chosenBy, action, epID, reward, deltaInv, obsVer, actVer, validMask, len(blob), len(nextBlob))
	}
	got0 := math.Float32frombits(binary.LittleEndian.Uint32(blob[0:4]))
	got31 := math.Float32frombits(binary.LittleEndian.Uint32(blob[31*4 : 32*4]))
	got35 := math.Float32frombits(binary.LittleEndian.Uint32(blob[35*4 : 36*4]))
	if got0 != 0.75 || got31 != 1.0 || got35 != 1.0 {
		t.Fatalf("obs_blob float32 mismatch: got0=%v got31=%v got35=%v", got0, got31, got35)
	}

	// Verify SummarizeRecent works against a live initialized WAL database.
	Init(dir)
	defer Close()
	summary := SummarizeRecent(15 * 60 * 1e9)
	if summary == "" {
		t.Fatalf("expected non-empty SummarizeRecent output")
	}
}

func TestMigrateLegacyRLTracesSchema(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "telemetry.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open legacy db: %v", err)
	}
	_, err = db.Exec(`
		CREATE TABLE rl_traces (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			ts_ms INTEGER NOT NULL,
			source TEXT NOT NULL DEFAULT 'auto',
			dim TEXT NOT NULL DEFAULT '',
			obs_blob BLOB NOT NULL,
			action TEXT NOT NULL,
			reward REAL NOT NULL DEFAULT 0,
			ok INTEGER NOT NULL DEFAULT 1,
			dur_ms INTEGER NOT NULL DEFAULT 0
		);
	`)
	if err != nil {
		t.Fatalf("create legacy table: %v", err)
	}
	_ = db.Close()

	Init(dir)
	var obs [ObsVecDim]float32
	obs[0] = 0.5
	EmitRLTraceFull(RLTraceRecord{
		Source: "auto", Dim: "overworld", ChosenBy: "nn", Obs: obs, Action: "explore", Reward: 1.0, OK: true,
	})
	Close()

	db2, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("reopen migrated db: %v", err)
	}
	defer db2.Close()
	var cnt, obsVer int
	if err := db2.QueryRow(`SELECT COUNT(*), MAX(obs_schema_ver) FROM rl_traces`).Scan(&cnt, &obsVer); err != nil {
		t.Fatalf("query migrated rl_traces: %v", err)
	}
	if cnt != 1 || obsVer != ObsSchemaVer {
		t.Fatalf("expected 1 migrated row with obs_schema_ver=%d, got cnt=%d ver=%d", ObsSchemaVer, cnt, obsVer)
	}
}

func TestMapAwareTelemetryTables(t *testing.T) {
	dir := t.TempDir()
	Init(dir)
	Emit("block_op", map[string]any{"op": "dig", "dim": "overworld", "pos": [3]int{10, 64, -5}, "block": "dirt", "ok": false, "reason": "protected_home_terrain", "home": true, "structural": false, "ctx": "dig"})
	Emit("progress", map[string]any{"build": BuildVersion(), "dim": "overworld", "pos": [3]int{1, 70, 2}, "hp": 20.0, "food": 18, "inv_value": 123.5, "farmland": 12, "crops_mature": 3, "structures": 1, "struct_total": 100, "struct_missing": 7, "chunks": 90, "pois": 40, "on_water": true})
	Emit("struct_event", map[string]any{"kind": "repair", "sid": "house:0,64,0", "total": 1, "missing": 7, "done": 6, "remaining": 1})
	Emit("auto_step", map[string]any{"cycle": 1, "dim": "overworld", "pos": [3]int{0, 64, 0}, "action": "farm", "focus": "farm"})
	Emit("brain_turn", map[string]any{"wake_reason": "x", "effort": "medium"})
	Close()

	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, "telemetry.db")+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var reason string
	var home int
	if err := db.QueryRow(`SELECT reason, home FROM block_ops WHERE op='dig'`).Scan(&reason, &home); err != nil || reason != "protected_home_terrain" || home != 1 {
		t.Fatalf("block_ops row wrong: %v %q %d", err, reason, home)
	}
	var missing, onWater int
	var invValue float64
	if err := db.QueryRow(`SELECT struct_missing, inv_value, on_water FROM progress`).Scan(&missing, &invValue, &onWater); err != nil || missing != 7 || invValue != 123.5 || onWater != 1 {
		t.Fatalf("progress row wrong: %v %d %v %d", err, missing, invValue, onWater)
	}
	var done int
	if err := db.QueryRow(`SELECT done FROM struct_events WHERE kind='repair'`).Scan(&done); err != nil || done != 6 {
		t.Fatalf("struct_events row wrong: %v %d", err, done)
	}
	var focus, effort string
	if err := db.QueryRow(`SELECT focus FROM auto_steps`).Scan(&focus); err != nil || focus != "farm" {
		t.Fatalf("auto_steps.focus: %v %q", err, focus)
	}
	if err := db.QueryRow(`SELECT effort FROM brain_turns WHERE wake_reason='x'`).Scan(&effort); err != nil || effort != "medium" {
		t.Fatalf("brain_turns.effort: %v %q", err, effort)
	}
}

func TestVectorTelemetryTables(t *testing.T) {
	dir := t.TempDir()
	Init(dir)
	Emit("chunk_vector", map[string]any{
		"dim": "overworld", "cx": -44, "cz": 28, "digest": 123456, "prev_digest": 0,
		"trigger": "load", "leaves": 4, "max_err": 1, "class_mask": 6,
		"feat_vec": []byte{200, 30, 0, 10, 0, 0, 86, 8}, "vec_blob": []byte{2, 1, 2, 3},
	})
	Emit("motion_vector", map[string]any{
		"dim": "overworld", "x0": 0.0, "y0": 64.0, "z0": 0.0, "x1": 4.5, "y1": 64.0, "z1": 0.0,
		"dx": 4.5, "dy": 0.0, "dz": 0.0, "speed_mps": 0.9, "on_water": false, "underground": false,
		"is_night": true, "hostile_dist": 14.5, "task_kind": "auto",
	})
	Emit("progress", map[string]any{
		"build": BuildVersion(), "dim": "overworld", "pos": [3]int{4, 64, 0},
		"vec_chunks": 120, "vec_bytes": 14800, "scan_done": 9, "scan_skip": 270,
		"supply_hits": 42, "supply_misses": 3, "hostile_dist": 14.5, "underground": false, "is_night": true,
	})
	Close()

	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, "telemetry.db")+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	var leaves int
	var feat []byte
	if err := db.QueryRow(`SELECT leaves, feat_vec FROM chunk_vectors WHERE cx=-44`).Scan(&leaves, &feat); err != nil || leaves != 4 || len(feat) != 8 {
		t.Fatalf("chunk_vectors mismatch: err=%v leaves=%d feat=%v", err, leaves, feat)
	}
	var spd float64
	var night int
	if err := db.QueryRow(`SELECT speed_mps, is_night FROM motion_vectors`).Scan(&spd, &night); err != nil || spd != 0.9 || night != 1 {
		t.Fatalf("motion_vectors mismatch: err=%v spd=%v night=%d", err, spd, night)
	}
	var vc, sd, ss, sh int
	if err := db.QueryRow(`SELECT vec_chunks, scan_done, scan_skip, supply_hits FROM progress`).Scan(&vc, &sd, &ss, &sh); err != nil || vc != 120 || sd != 9 || ss != 270 || sh != 42 {
		t.Fatalf("progress vector stats mismatch: err=%v vc=%d sd=%d ss=%d sh=%d", err, vc, sd, ss, sh)
	}
}

func TestQueryRecentStatsSpatialCorrelationAndSelfUndo(t *testing.T) {
	dir := t.TempDir()
	Init(dir)
	since := time.Now().Add(-10 * time.Second).UnixMilli()

	// 1. Six back-and-forth 3.5m ping-pong segments confined inside a 3.5m box (pathDist = 21m, diag = 3.5m).
	for i := 0; i < 6; i++ {
		x0, x1 := -252.0, -248.5
		if i%2 == 1 {
			x0, x1 = -248.5, -252.0
		}
		Emit("motion_vector", map[string]any{
			"dim": "the_end", "x0": x0, "y0": 73.0, "z0": -1198.0,
			"x1": x1, "y1": 73.0, "z1": -1198.0,
			"dx": x1 - x0, "dy": 0.0, "dz": 0.0,
			"speed_mps": 0.7, "on_water": false, "underground": false,
		})
	}

	// 2. Overhead self-cap + immediate dig undo at (-252, 72, -1198) while standing at (-252, 70, -1198).
	Emit("block_op", map[string]any{
		"op": "place", "dim": "the_end", "pos": [3]int{-252, 72, -1198}, "player_pos": [3]int{-252, 70, -1198},
		"block": "end_stone", "ok": true, "ctx": "place:burst",
	})
	Emit("block_op", map[string]any{
		"op": "dig", "dim": "the_end", "pos": [3]int{-252, 72, -1198}, "player_pos": [3]int{-252, 70, -1198},
		"block": "end_stone", "ok": true, "ctx": "dig",
	})
	// Crop plant -> harvest on same coordinate MUST NOT count as SelfUndoOps!
	Emit("block_op", map[string]any{
		"op": "place", "dim": "the_end", "pos": [3]int{-700, 70, 460}, "player_pos": [3]int{-700, 70, 461},
		"block": "wheat_seeds", "ok": true, "ctx": "place",
	})
	Emit("block_op", map[string]any{
		"op": "dig", "dim": "the_end", "pos": [3]int{-700, 70, 460}, "player_pos": [3]int{-700, 70, 461},
		"block": "wheat", "ok": true, "ctx": "dig",
	})

	// Flush pending writer channel before read-only query.
	time.Sleep(350 * time.Millisecond)
	st := QueryRecentStats(since, "the_end")
	Close()

	if !st.SpatialTrapped || st.PingPongReversals < 4 {
		t.Fatalf("expected SpatialTrapped=true and PingPongReversals>=4, got %+v", st)
	}
	if st.SelfUndoOps != 1 || st.OverheadSelfCaps != 1 {
		t.Fatalf("expected SelfUndoOps=1 (crops excluded) and OverheadSelfCaps=1, got undo=%d cap=%d", st.SelfUndoOps, st.OverheadSelfCaps)
	}
	if severe, why := st.SevereAnomaly(); !severe || !strings.Contains(why, "spatial_spin") {
		t.Fatalf("expected SevereAnomaly spatial_spin, got severe=%v why=%q", severe, why)
	}
	if !strings.Contains(st.Summary, "空间坐标相关性异常") {
		t.Fatalf("expected spatial anomaly line in Summary, got:\n%s", st.Summary)
	}
}
