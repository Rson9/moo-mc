package tools

import (
	"context"
	"strings"
	"testing"

	"github.com/minorcell/moo-mc/agent/internal/motion"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

func TestPickNextBuildIdxNoPingPongAndOpportunisticReach(t *testing.T) {
	// Simulate standing next to the north wall (-4, 70, -4) while both north and south walls remain.
	// Must opportunistically finish nearby north-wall blocks (including y+1 when supported)
	// before ever walking to the far south wall.
	pending := [][3]int{
		{0, 70, 4},   // far south wall (dist > 8)
		{1, 70, 4},   // far south wall
		{-2, 70, -4}, // nearby north wall (in reach)
		{-1, 70, -4}, // nearby north wall (in reach)
		{-2, 71, -4}, // second course above nearby north wall (in reach)
	}
	alwaysSupported := func([3]int) bool { return true }

	idx, inReach := pickNextBuildIdx(pending, -2.5, 70.0, -3.0, false, alwaysSupported)
	if !inReach || pending[idx] != [3]int{-2, 70, -4} {
		t.Fatalf("expected nearby minY north-wall block in reach, got idx=%d (%v) inReach=%v", idx, pending[idx], inReach)
	}

	// Once minY nearby blocks are gone, pick the in-reach minY+1 block right above before walking to south wall.
	pending2 := [][3]int{
		{0, 70, 4},   // far south wall
		{-2, 71, -4}, // in reach minY+1
	}
	idx2, inReach2 := pickNextBuildIdx(pending2, -2.5, 70.0, -3.0, false, alwaysSupported)
	if !inReach2 || pending2[idx2] != [3]int{-2, 71, -4} {
		t.Fatalf("expected opportunistic in-reach y+1 block before walking across room, got idx=%d (%v) inReach=%v", idx2, pending2[idx2], inReach2)
	}

	// Blocks overlapping the player's own body must NOT be chosen as in-reach placement targets.
	pending3 := [][3]int{
		{-3, 70, -3}, // overlaps player at (-2.5, 70, -3.0)? floor(-2.5)=-3, floor(-3.0)=-3 -> yes!
		{-1, 70, -3}, // clear nearby block
	}
	idx3, inReach3 := pickNextBuildIdx(pending3, -2.5, 70.0, -2.5, false, alwaysSupported)
	if !inReach3 || pending3[idx3] != [3]int{-1, 70, -3} {
		t.Fatalf("expected non-overlapping in-reach block, got idx=%d (%v) inReach=%v", idx3, pending3[idx3], inReach3)
	}
}

func TestBuildFarmAndRepairCircuitBreakOnZeroTillProgress(t *testing.T) {
	w := newTestChunkWorld([2]int{0, 0})
	ch := w.Chunks[world.ChunkKey{X: 0, Z: 0}]
	grass := blockStateID("grass_block")
	farm := blockStateID("farmland")
	water := blockStateID("water")
	for x := 1; x <= 14; x++ {
		for z := 1; z <= 14; z++ {
			ch.SetBlockState(x, 68, z, grass)
			ch.SetBlockState(x, 69, z, grass)
		}
	}
	// Pre-seed center water at (5,69,5) and 2 existing farmland blocks, while offline Client=nil
	// makes all new hoe clicks return no_effect (0 newly_tilled).
	ch.SetBlockState(5, 69, 5, water)
	ch.SetBlockState(3, 69, 3, farm)
	ch.SetBlockState(3, 69, 4, farm)

	w.X, w.Y, w.Z = 2.5, 70.0, 2.5
	w.Health, w.Food = 20, 20
	w.OnGround = true
	w.PositionReady = true
	w.Inv[36] = world.Slot{Name: "stone_hoe", Count: 1}
	w.Inv[37] = world.Slot{Name: "wheat_seeds", Count: 20}
	w.Inv[38] = world.Slot{Name: "bucket", Count: 1}
	w.HeldSlot = 0

	ctl := motion.NewController(nil, w)
	runCtx, cancelRun := context.WithCancel(context.Background())
	defer cancelRun()
	go ctl.Run(runCtx)
	tb := &Toolbox{
		World: w,
		Ctrl:  ctl,
	}

	// 1. Missing water source + carrying only empty bucket must fail with explicit empty-bucket hint.
	resNoWater := tb.Build(context.Background(), map[string]any{
		"shape": "farm",
		"from":  []any{float64(9), float64(69), float64(9)},
		"to":    []any{float64(13), float64(69), float64(13)},
	})
	if resNoWater["ok"] != false || resNoWater["reason"] != "insufficient_materials" {
		t.Fatalf("expected insufficient_materials when lacking water_bucket, got %+v", resNoWater)
	}
	if miss, _ := resNoWater["missing"].([]string); len(miss) == 0 || !strings.Contains(miss[0], "空桶 bucket") {
		t.Fatalf("expected explicit empty-bucket hint in missing list, got %+v", resNoWater)
	}

	// 2. Plot with center water & 2 pre-existing farmland blocks where 0 new blocks can be tilled
	// must circuit-break after 4 consecutive failures and return ok=false, reason=till_stalled!
	resStalled := tb.Build(context.Background(), map[string]any{
		"shape": "farm",
		"from":  []any{float64(3), float64(69), float64(3)},
		"to":    []any{float64(7), float64(69), float64(7)},
	})
	if resStalled["ok"] != false || resStalled["reason"] != "till_stalled" {
		t.Fatalf("expected ok=false reason=till_stalled when newly_tilled==0, got %+v", resStalled)
	}

	// 3. RepairStructures on the same stalled blueprint must also return ok=false, reason=repair_stalled.
	resRepair := tb.RepairStructures(context.Background(), map[string]any{"radius": float64(32)})
	if resRepair["ok"] != false || resRepair["reason"] != "repair_stalled" {
		t.Fatalf("expected ok=false reason=repair_stalled when 0 blocks repaired, got %+v", resRepair)
	}
}
