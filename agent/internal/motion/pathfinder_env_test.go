package motion

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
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
	res, usable := ctl.planTwoStageWithTimeout(BlockPos{3, 64, 8}, newGoalNear(11, 64, 8, 1.0), nil, nil, nil, false, testThinkTimeout)
	if !usable || res.status != "success" {
		t.Fatalf("expected Stage 2 digging to solve past dead-end wall, got status=%s usable=%v len=%d", res.status, usable, len(res.path))
	}
}

func TestWalkAcrossFarmlandNeverBunnyHopsOrTramples(t *testing.T) {
	w, ctl := newTestWorldAndCtrl(t, 4.5, 63.9375, 6.5)
	fillTestBox(t, w, 2, 62, 4, 12, 62, 9, "dirt")
	// Lay farmland (0.9375 tall) with planted wheat, transitioning onto full-height dirt and oak_log border.
	setTestBlock(t, w, 4, 63, 6, "farmland")
	setTestBlock(t, w, 4, 64, 6, "wheat")
	setTestBlock(t, w, 5, 63, 6, "farmland")
	setTestBlock(t, w, 5, 64, 6, "wheat")
	setTestBlock(t, w, 6, 63, 6, "dirt")
	setTestBlock(t, w, 7, 63, 6, "oak_log")
	w.OnGround = true

	ctl.SetTarget(&Vec3{X: 7.5, Y: 64.0, Z: 6.5})

	for tick := 0; tick < 45; tick++ {
		ctl.Step()
		w.Mu.RLock()
		x, y, vy := w.X, w.Y, w.VY
		w.Mu.RUnlock()
		if y > 64.05 || vy > 0.05 {
			t.Fatalf("tick %d: bot falsely jumped while walking off farmland (x=%.3f y=%.4f vy=%.4f) -> would trample farmland!", tick, x, y, vy)
		}
	}
	w.Mu.RLock()
	finalX, finalY := w.X, w.Y
	w.Mu.RUnlock()
	if finalX < 7.2 || finalY < 63.99 {
		t.Fatalf("expected smooth step-up onto oak_log at x>=7.2 y=64.0, got x=%.3f y=%.4f", finalX, finalY)
	}
}

func TestPathfinderNeverDropsOntoFarmlandOrPlugsIrrigationWater(t *testing.T) {
	w, ch := makeFlatChunk(t, "grass_block")
	w.Dimension = "overworld"
	logSt := blockStateID(t, "oak_log")
	farmSt := blockStateID(t, "farmland")
	wheatSt := blockStateID(t, "wheat")
	waterSt := blockStateID(t, "water")

	// Village farm: x=5..11, z=4..10 at y=63, oak_log perimeter, central water channel at x=8, z=5..9.
	for x := 5; x <= 11; x++ {
		for z := 4; z <= 10; z++ {
			switch {
			case x == 5 || x == 11 || z == 4 || z == 10:
				ch.SetBlockState(x, 63, z, logSt)
			case x == 8:
				ch.SetBlockState(x, 63, z, waterSt)
			default:
				ch.SetBlockState(x, 63, z, farmSt)
				ch.SetBlockState(x, 64, z, wheatSt)
			}
		}
	}

	if !IsProtectedWaterChannel(w, 8, 63, 7) {
		t.Fatalf("expected village irrigation water at (8,63,7) to be protected")
	}

	m := newDefaultMovements(w)
	m.CanPlace = true
	m.ScaffoldCount = 64

	res := newAStar(Move{pos: BlockPos{5, 64, 7}}, m, newGoalNear(11, 64, 7, 0.5), testThinkTimeout, 2000).compute()
	if res.status != "success" || len(res.path) == 0 {
		t.Fatalf("expected border path around village farm, got status=%s", res.status)
	}
	for _, step := range res.path {
		for _, pl := range step.toPlace {
			if pl.pos.X == 8 && pl.pos.Y == 63 {
				t.Fatalf("pathfinder attempted to plug farm irrigation water at %+v with scaffold!", pl.pos)
			}
		}
		if w.GetBlockName(step.pos.X, step.pos.Y, step.pos.Z) == "water" {
			t.Fatalf("pathfinder swam through farm irrigation trench at %+v instead of walking around border", step.pos)
		}
	}

	// Raised block at (5, 64, 7) -> player at (5, 65, 7) must NOT drop 1 block onto farmland (6, 64, 7).
	ch.SetBlockState(5, 64, 7, logSt)
	for _, mv := range m.GetNeighbors(BlockPos{5, 65, 7}) {
		if w.GetBlockName(mv.pos.X, mv.pos.Y-1, mv.pos.Z) == "farmland" && mv.pos.Y < 65 {
			t.Fatalf("generated illegal 1-block drop onto farmland at %+v (100%% tramples crops)", mv.pos)
		}
	}
}

func TestGotoGoalNoWorldMuSelfDeadlockAndNoFailedOpSpin(t *testing.T) {
	w, ch := makeFlatChunk(t, "stone")
	w.Dimension = "minecraft:the_nether"
	w.PositionReady = true
	w.X, w.Y, w.Z = 4.5, 64, 4.5
	stone := blockStateID(t, "stone")
	// Wall completely sealing x=5 so A* must dig (5,64,4) or (5,65,4) to reach (8,64,4)
	for z := 0; z < 16; z++ {
		for y := 64; y <= 67; y++ {
			ch.SetBlockState(5, y, z, stone)
		}
	}

	ctl := NewController(nil, w)
	var breakAttempts atomic.Int32
	ctl.SetBlockOps(&BlockOps{
		BreakBlock: func(ctx context.Context, x, y, z int) bool {
			breakAttempts.Add(1)
			return false // simulate unsafe_underfoot_dig / unbreakable failure
		},
	})

	// Hammer w.Mu.Lock() concurrently from another goroutine: if GotoGoal ever re-entrantly calls
	// w.DimName() while holding w.Mu.RLock(), Go's sync.RWMutex deadlocks immediately!
	stopWriter := make(chan struct{})
	go func() {
		for {
			select {
			case <-stopWriter:
				return
			default:
				w.Mu.Lock()
				w.Mu.Unlock()
			}
		}
	}()
	defer close(stopWriter)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	res := ctl.Goto(ctx, 8.5, 64, 4.5, 0.8, 2*time.Second)
	if res.Reason == "cancelled" {
		t.Fatalf("GotoGoal timed out / deadlocked under concurrent World.Mu writer!")
	}
	if res.OK {
		t.Fatalf("expected GotoGoal to fail when all wall blocks fail BreakBlock, got %+v", res)
	}
	if n := breakAttempts.Load(); n > 4 {
		t.Fatalf("failedOp tight-loop regression: expected <= 4 BreakBlock attempts before aborting, got %d", n)
	}
}
