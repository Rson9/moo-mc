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

	var obs [32]float32
	obs[0] = 0.75
	obs[1] = 0.90
	obs[13] = 0.50
	obs[31] = 1.0
	EmitRLTrace("brain_expert", "overworld", obs, "craft_tool", 1.5, true, 850)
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

	var source, action string
	var blob []byte
	var reward float32
	if err := db.QueryRow(`SELECT source, action, reward, obs_blob FROM rl_traces`).Scan(&source, &action, &reward, &blob); err != nil {
		t.Fatalf("query rl_traces: %v", err)
	}
	if source != "brain_expert" || action != "craft_tool" || reward != 1.5 || len(blob) != 128 {
		t.Fatalf("unexpected rl_trace: src=%q act=%q rew=%v blobLen=%d", source, action, reward, len(blob))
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
