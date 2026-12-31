package motion

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/minorcell/moo-mc/agent/internal/proto"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

func findBlockStateWhere(t *testing.T, name string, pred func(st int32) bool) int32 {
	t.Helper()
	for st := int32(0); st <= proto.MaxBlockStateID; st++ {
		if proto.BlockNameByState(st) == name && pred(st) {
			return st
		}
	}
	t.Fatalf("no state found for %s matching predicate", name)
	return 0
}

func TestCrouchWalkUnderTopSlabAndAutoHoldCeiling(t *testing.T) {
	w, ctl := newTestWorldAndCtrl(t, 2.5, 64.0, 2.5)
	w.OnGround = true
	fillTestBox(t, w, 0, 63, 0, 8, 63, 4, "stone")

	// Place a dry (non-waterlogged) top oak_slab ceiling across x=4, z=0..4 at y=65 (clearance = 1.5m: blocked at 1.8m standing, passable at 1.5m crouch!).
	topSlab := findBlockStateWhere(t, "oak_slab", func(st int32) bool {
		fl := proto.BlockFlagsByState(st)
		return fl&proto.BlockFlagSlabTop != 0 && fl&proto.BlockFlagSlabDouble == 0 && !proto.IsStateWaterlogged(st)
	})
	for z := 0; z <= 4; z++ {
		setTestBlockState(w, 4, 65, z, topSlab)
	}
	// Block climbing over top at y=66
	fillTestBox(t, w, 4, 66, 0, 4, 67, 4, "stone")

	// 1. Verify A* plans a crouch move (mv.sneak == true) right under the 1.5m top-slab ceiling without digging!
	m := newDefaultMovements(w)
	res := newAStar(Move{pos: BlockPos{X: 2, Y: 64, Z: 2}}, m, newGoalNear(6, 64, 2, 0.5), defaultThinkTimeout, 2000).compute()
	if res.status != "success" || len(res.path) == 0 {
		t.Fatalf("expected A* crouch path under 1.5m top-slab ceiling, got status=%s len=%d", res.status, len(res.path))
	}
	sawSneakMove := false
	for _, mv := range res.path {
		if mv.pos.X == 4 && mv.sneak {
			sawSneakMove = true
		}
	}
	if !sawSneakMove {
		t.Fatalf("expected Move entering x=4 under top-slab to set sneak=true, path=%+v", res.path)
	}

	// 2. Verify 20Hz physics steps cleanly underneath x=4 while SetSneak(true), and auto-holds Sneaking under x=4 even after SetSneak(false)!
	ctl.SetSneak(true)
	ctl.SetTarget(&Vec3{X: 4.5, Y: 64.0, Z: 2.5})
	reachedUnderSlab := false
	for tick := 0; tick < 60; tick++ {
		ctl.Step()
		w.Mu.RLock()
		cx := w.X
		w.Mu.RUnlock()
		if math.Abs(cx-4.5) < 0.2 {
			reachedUnderSlab = true
			break
		}
	}
	if !reachedUnderSlab {
		t.Fatalf("expected 1.5m sneaking player to fit under top-slab at x=4.5, stopped at x=%.3f", w.X)
	}

	// Release explicit SetSneak while still under 1.5m ceiling: physics MUST keep w.Sneaking == true!
	ctl.SetSneak(false)
	ctl.SetTarget(&Vec3{X: 6.5, Y: 64.0, Z: 2.5})
	ctl.Step()
	if !w.Sneaking {
		t.Fatalf("expected auto low-ceiling guard (!canStandUpAt) to keep w.Sneaking=true while under 1.5m slab")
	}
	for tick := 0; tick < 60; tick++ {
		ctl.Step()
	}
	if w.X < 6.0 {
		t.Fatalf("expected player to exit 1.5m tunnel to x>=6.0, ended at x=%.3f", w.X)
	}
	if w.Sneaking {
		t.Fatalf("expected w.Sneaking to release to false once clear of low ceiling at x=%.3f", w.X)
	}
}

func TestNarrowVoidBridgeAutoSneakPreventsFalloff(t *testing.T) {
	// 1-wide East-West bridge at y=63 (walkable y=64), z=0, x=0..6, with sheer abyss on both z=-1 and z=+1!
	w, ctl := newTestWorldAndCtrl(t, 1.5, 64.0, 0.5)
	w.Dimension = "minecraft:the_end"
	w.OnGround = true
	for x := 0; x <= 6; x++ {
		setTestBlock(t, w, x, 63, 0, "end_stone")
	}

	// Aim slightly diagonally off the side of the 1-wide bridge (toward z=+1.8 void!) while advancing East.
	// Auto narrow-bridge sneak + maybeBackOffFromEdge MUST clamp Z so the bot advances East without falling off y=64!
	ctl.SetTarget(&Vec3{X: 5.5, Y: 64.0, Z: 1.6})
	sawSneak := false
	for tick := 0; tick < 80; tick++ {
		ctl.Step()
		if w.Sneaking {
			sawSneak = true
		}
		if w.Y < 63.9 {
			t.Fatalf("fell off 1-wide End void bridge at tick=%d pos=(%.3f, %.3f, %.3f)", tick, w.X, w.Y, w.Z)
		}
	}
	if !sawSneak {
		t.Fatalf("expected shouldAutoEdgeSneak to engage w.Sneaking=true on 1-wide void bridge")
	}
	if w.X < 3.5 {
		t.Fatalf("expected longitudinal progress along 1-wide bridge while lateral drift was clamped, got x=%.3f", w.X)
	}
}

func TestDiagonalSkyStaircaseAndLadderWallHug(t *testing.T) {
	w := world.New()
	// Start platform at (0, 63, 0) (standing at (0, 64, 0)); floating target platform at (3, 66, 0) (standing at (3, 67, 0)) over open air!
	setTestBlock(t, w, 0, 63, 0, "end_stone")
	setTestBlock(t, w, 3, 66, 0, "end_stone")

	tm := newDefaultMovements(w)
	tm.CanPlace = true
	tm.ScaffoldCount = 16
	res := newAStar(Move{pos: BlockPos{X: 0, Y: 64, Z: 0}}, tm, newGoalNear(3, 67, 0, 0.5), defaultThinkTimeout*2, 4000).compute()
	if res.status != "success" || len(res.path) == 0 {
		t.Fatalf("expected A* to plan diagonal sky-staircase to elevated platform (3,67,0), got status=%s", res.status)
	}
	totalPlaced := 0
	for _, mv := range res.path {
		totalPlaced += len(mv.toPlace)
	}
	if totalPlaced < 3 {
		t.Fatalf("expected diagonal sky-staircase to place support+step scaffold blocks, placed=%d", totalPlaced)
	}

	// Verify ladderWallHugOffset shifts waypoint 0.20m toward attached wall (opposite facing).
	northLadder := findBlockStateWhere(t, "ladder", func(st int32) bool {
		return proto.StateFacing(st) == "north"
	})
	dx, dz := ladderWallHugOffset(northLadder)
	if dx != 0 || math.Abs(dz-0.20) > 1e-6 {
		t.Fatalf("expected north-facing ladder to hug +0.20Z south wall, got dx=%v dz=%v", dx, dz)
	}
}

func TestStepOffOneWidePillarOntoAdjacentLadder(t *testing.T) {
	// Reproduce live End City shaft incident #12433:
	// Bot stands on a 1x1 pillar at (5, 69, 5) -> pos=(5.5, 70.0, 5.5) surrounded by >=6-block drops
	// (so shouldAutoEdgeSneak activates on the 1x1 pillar), with an east-facing ladder on west wall x=3
	// occupying cell (4, 65..74, 5) leading up to platform (2..3, 73, 5 -> walkable y=74).
	w, ctl := newTestWorldAndCtrl(t, 5.5, 70.0, 5.5)
	w.OnGround = true
	fillTestBox(t, w, 0, 62, 0, 10, 62, 10, "end_stone")
	setTestBlock(t, w, 5, 69, 5, "purpur_block") // isolated 1x1 pillar 7 blocks above floor
	fillTestBox(t, w, 2, 63, 5, 3, 73, 5, "purpur_block")

	eastLadder := findBlockStateWhere(t, "ladder", func(st int32) bool {
		return proto.StateFacing(st) == "east" && !proto.IsStateWaterlogged(st)
	})
	for y := 64; y <= 73; y++ {
		setTestBlockState(w, 4, y, 5, eastLadder)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(5 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				ctl.Step()
			}
		}
	}()

	res := ctl.Goto(ctx, 2.5, 74.0, 5.5, 0.8, 3*time.Second)
	cancel()
	<-done

	px, py, pz := w.Pos()
	if !res.OK || py < 73.5 {
		t.Fatalf("expected bot to step off 1x1 pillar onto adjacent east-facing ladder and climb to y=74, got res=%+v pos=(%.2f,%.2f,%.2f)", res, px, py, pz)
	}
}
