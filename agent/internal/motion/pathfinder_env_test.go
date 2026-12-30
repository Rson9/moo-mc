package motion

import (
	"context"
	"testing"
)

func TestIsUndergroundAndCanopyExclusion(t *testing.T) {
	w, ch := makeFlatChunk(t, "stone")
	w.Dimension = "overworld"
	stone := blockStateID(t, "stone")
	leaves := blockStateID(t, "oak_leaves")

	// Open sky -> not underground
	if under, _ := IsUnderground(w, BlockPos{8, 64, 8}); under {
		t.Fatalf("expected open sky not to be underground")
	}

	// Oak leaves canopy overhead -> not underground
	for dx := -1; dx <= 1; dx++ {
		for dz := -1; dz <= 1; dz++ {
			ch.SetBlockState(8+dx, 68, 8+dz, leaves)
		}
	}
	if under, _ := IsUnderground(w, BlockPos{8, 64, 8}); under {
		t.Fatalf("expected tree leaf canopy not to trigger underground detection")
	}

	// Natural stone cave roof overhead -> underground!
	for dx := -1; dx <= 1; dx++ {
		for dz := -1; dz <= 1; dz++ {
			ch.SetBlockState(8+dx, 70, 8+dz, stone)
		}
	}
	under, roofY := IsUnderground(w, BlockPos{8, 64, 8})
	if !under || roofY != 70 {
		t.Fatalf("expected underground with roofY=70, got under=%v roofY=%d", under, roofY)
	}

	// Nether bedrock ceiling should never classify as Overworld underground
	w.Dimension = "the_nether"
	if underN, _ := IsUnderground(w, BlockPos{8, 64, 8}); underN {
		t.Fatalf("expected Nether not to report Overworld underground")
	}
}

func TestEnvPenaltyLavaAndRevisit(t *testing.T) {
	w, ch := makeFlatChunk(t, "stone")
	w.Dimension = "overworld"
	lava := blockStateID(t, "lava")
	ch.SetBlockState(8, 63, 9, lava)

	m := newDefaultMovements(w)
	safeCost := m.envPenalty(BlockPos{4, 64, 4})
	nearLavaCost := m.envPenalty(BlockPos{8, 64, 8})
	if nearLavaCost <= safeCost+2.0 {
		t.Fatalf("expected strong lava proximity penalty, got safe=%.2f nearLava=%.2f", safeCost, nearLavaCost)
	}

	m.VisitedPenalty = map[BlockPos]int{{4, 64, 4}: 2}
	revisitCost := m.envPenalty(BlockPos{4, 64, 4})
	if revisitCost < 6.0 {
		t.Fatalf("expected anti-oscillation revisit penalty >= 6.0, got %.2f", revisitCost)
	}
}

func TestGoalSurfaceEscapesCave(t *testing.T) {
	w, ch := makeFlatChunk(t, "stone")
	w.Dimension = "overworld"
	stone := blockStateID(t, "stone")
	// Build a stone cave roof over x in [2, 8], z in [4, 12], open sky at x >= 9
	for x := 2; x <= 8; x++ {
		for z := 4; z <= 12; z++ {
			ch.SetBlockState(x, 68, z, stone)
		}
	}
	goal := NewGoalSurface(w, 60)
	goal.MinY = 64
	m := newDefaultMovements(w)
	m.PreferSurface = true
	res := newAStar(Move{pos: BlockPos{5, 64, 8}}, m, goal, testThinkTimeout, 2000).compute()
	if res.status != "success" || len(res.path) == 0 {
		t.Fatalf("expected GoalSurface to find exit out of cave, got status=%s len=%d", res.status, len(res.path))
	}
	end := res.path[len(res.path)-1].pos
	if under, _ := IsUnderground(w, end); under {
		t.Fatalf("expected GoalSurface endpoint %+v to be under open sky", end)
	}
}

func TestAStarStronglyAvoidsMagmaBlocks(t *testing.T) {
	w, ch := makeFlatChunk(t, "blackstone")
	w.Dimension = "the_nether"
	magma := blockStateID(t, "magma_block")
	// Put a direct magma line at z=8 from x=5..10; safe blackstone exists on z=7 and z=9.
	for x := 5; x <= 10; x++ {
		ch.SetBlockState(x, 63, 8, magma)
	}
	m := newDefaultMovements(w)
	res := newAStar(Move{pos: BlockPos{3, 64, 8}}, m, newGoalNear(12, 64, 8, 1.0), testThinkTimeout, 2000).compute()
	if res.status != "success" || len(res.path) == 0 {
		t.Fatalf("expected magma-avoiding path, got status=%s", res.status)
	}
	for _, step := range res.path {
		if w.GetBlockName(step.pos.X, step.pos.Y-1, step.pos.Z) == "magma_block" {
			t.Fatalf("path stepped onto magma_block at %+v despite safe blackstone detour", step.pos)
		}
	}
}

func TestPlanTwoStageActivatesDiggingPastPartialDeadEndWall(t *testing.T) {
	w, ch := makeFlatChunk(t, "blackstone")
	w.Dimension = "the_nether"
	basalt := blockStateID(t, "basalt")
	// Build a solid wall across x=7 from z=0..15, y=64..67 (so walk-only from x=3 can walk 3 blocks to x=6
	// reducing heuristic by 3.0 > 1.5, yet NEVER reaches x=11 without digging through x=7!).
	for z := 0; z <= 15; z++ {
		for y := 64; y <= 67; y++ {
			ch.SetBlockState(7, y, z, basalt)
		}
	}
	ctl := NewController(nil, w)
	ctl.SetBlockOps(&BlockOps{
		BreakBlock: func(_ context.Context, _, _, _ int) bool { return true },
	})
	res, usable := ctl.planTwoStageWithTimeout(BlockPos{3, 64, 8}, newGoalNear(11, 64, 8, 1.0), nil, nil, false, testThinkTimeout)
	if !usable || res.status != "success" {
		t.Fatalf("expected Stage 2 digging to solve past dead-end wall, got status=%s usable=%v len=%d", res.status, usable, len(res.path))
	}
}
