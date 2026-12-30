package telemetry

import (
	"database/sql"
	"encoding/binary"
	"math"
	"path/filepath"
	"testing"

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

	var obs, nextObs [32]float32
	obs[0] = 0.75
	obs[1] = 0.90
	obs[13] = 0.50
	obs[31] = 1.0
	nextObs[0] = 0.80
	nextObs[13] = 0.45
	EmitRLTraceFull(RLTraceRecord{
		Source:      "auto",
		Dim:         "overworld",
		EpisodeID:   "ep-1",
		ChosenBy:    "nn",
		PolicyVer:   "moow-v1",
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
	if source != "auto" || chosenBy != "nn" || action != "craft_tool" || epID != "ep-1" || reward != 2.5 || deltaInv != 18.5 || obsVer != ObsSchemaVer || actVer != ActionExecVer || validMask != 0x015 || len(blob) != 128 || len(nextBlob) != 128 {
		t.Fatalf("unexpected rl_trace: src=%q by=%q act=%q ep=%q rew=%v dInv=%v ver=%d/%d mask=%x lens=%d/%d", source, chosenBy, action, epID, reward, deltaInv, obsVer, actVer, validMask, len(blob), len(nextBlob))
	}
	got0 := math.Float32frombits(binary.LittleEndian.Uint32(blob[0:4]))
	got31 := math.Float32frombits(binary.LittleEndian.Uint32(blob[31*4 : 32*4]))
	if got0 != 0.75 || got31 != 1.0 {
		t.Fatalf("obs_blob float32 mismatch: got0=%v got31=%v", got0, got31)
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
	var obs [32]float32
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
