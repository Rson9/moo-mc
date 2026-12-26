package motion

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/minorcell/moo-mc/agent/internal/proto"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

func blockStateByName(t *testing.T, name string) int32 {
	t.Helper()
	for stateID, blockIdx := range proto.BlockStateToBlock {
		if proto.BlockNames[blockIdx] == name {
			return int32(stateID)
		}
	}
	t.Fatalf("block name %q not found in proto registry", name)
	return 0
}

func setTestBlock(t *testing.T, w *world.World, x, y, z int, name string) {
	t.Helper()
	cx := int32(x >> 4)
	cz := int32(z >> 4)
	key := world.ChunkKey{X: cx, Z: cz}
	ch, ok := w.Chunks[key]
	if !ok {
		ch = &world.Chunk{
			X:        cx,
			Z:        cz,
			MinY:     world.OverworldMinY,
			Sections: make([]*world.Section, world.OverworldSections),
		}
		w.Chunks[key] = ch
	}
	ch.SetBlockState(x&15, y, z&15, blockStateByName(t, name))
}

func setTestBlockState(w *world.World, x, y, z int, stateID int32) {
	cx := int32(x >> 4)
	cz := int32(z >> 4)
	key := world.ChunkKey{X: cx, Z: cz}
	ch, ok := w.Chunks[key]
	if !ok {
		ch = &world.Chunk{
			X:        cx,
			Z:        cz,
			MinY:     world.OverworldMinY,
			Sections: make([]*world.Section, world.OverworldSections),
		}
		w.Chunks[key] = ch
	}
	ch.SetBlockState(x&15, y, z&15, stateID)
}

func fillTestBox(t *testing.T, w *world.World, x0, y0, z0, x1, y1, z1 int, name string) {
	t.Helper()
	for x := x0; x <= x1; x++ {
		for y := y0; y <= y1; y++ {
			for z := z0; z <= z1; z++ {
				setTestBlock(t, w, x, y, z, name)
			}
		}
	}
}

func newTestWorldAndCtrl(t *testing.T, x, y, z float64) (*world.World, *Controller) {
	t.Helper()
	w := world.New()
	// Ensure chunk at (x, z) exists
	setTestBlock(t, w, int(math.Floor(x)), 0, int(math.Floor(z)), "bedrock")
	w.PositionReady = true
	// Past the 120ms teleport cooldown
	w.LastTeleportAt = time.Now().Add(-1 * time.Second)
	w.X, w.Y, w.Z = x, y, z
	ctl := NewController(nil, w)
	return w, ctl
}

func TestFreeFallNextToWall(t *testing.T) {
	// Spawn at (260.0, 70.0, -468.0) with a solid wall at x=259 (y=60..75) and solid ground at y=63 (top y=64).
	w, ctl := newTestWorldAndCtrl(t, 260.0, 70.0, -468.0)
	fillTestBox(t, w, 255, 63, -472, 265, 63, -464, "stone")
	fillTestBox(t, w, 259, 60, -472, 259, 75, -464, "stone")

	landedTick := -1
	for tick := 1; tick <= 60; tick++ {
		ctl.Step()
		w.Mu.RLock()
		y := w.Y
		og := w.OnGround
		w.Mu.RUnlock()

		// Must NEVER falsely report onGround while still high in the air!
		if y > 64.5 && og {
			t.Fatalf("tick %d: falsely set onGround=true while mid-air at y=%.4f", tick, y)
		}
		if og && math.Abs(y-64.0) < 1e-4 {
			landedTick = tick
			break
		}
	}

	if landedTick < 0 {
		w.Mu.RLock()
		defer w.Mu.RUnlock()
		t.Fatalf("bot did not land on ground y=64.0 within 60 ticks; stuck at (%.4f, %.4f, %.4f) onGround=%v vy=%.4f",
			w.X, w.Y, w.Z, w.OnGround, w.VY)
	}
}

func TestJumpUpOneBlockStep(t *testing.T) {
	w, ctl := newTestWorldAndCtrl(t, 260.5, 64.0, -468.5)
	fillTestBox(t, w, 258, 63, -470, 264, 63, -466, "stone")
	// 1-block step at x=261..263, y=64 (top y=65)
	fillTestBox(t, w, 261, 64, -470, 263, 64, -466, "stone")
	w.OnGround = true

	ctl.SetTarget(&Vec3{X: 261.5, Y: 65.0, Z: -468.5})

	landed := false
	for tick := 1; tick <= 40; tick++ {
		ctl.Step()
		w.Mu.RLock()
		x, y, og := w.X, w.Y, w.OnGround
		w.Mu.RUnlock()
		if x >= 261.1 && og && math.Abs(y-65.0) < 1e-4 {
			landed = true
			break
		}
	}

	if !landed {
		w.Mu.RLock()
		defer w.Mu.RUnlock()
		t.Fatalf("failed to jump up 1-block step onto y=65.0; ended at (%.4f, %.4f, %.4f) onGround=%v vy=%.4f",
			w.X, w.Y, w.Z, w.OnGround, w.VY)
	}
}

func TestAutoStepHalfSlabWithoutJump(t *testing.T) {
	w, ctl := newTestWorldAndCtrl(t, 260.5, 64.0, -468.5)
	fillTestBox(t, w, 258, 63, -470, 264, 63, -466, "stone")
	// Bottom half-slab at x=261..263, y=64 (top y=64.5)
	var bottomSlabState int32 = -1
	for st := int32(0); st < int32(len(proto.BlockStateToBlock)); st++ {
		if proto.BlockNameByState(st) == "oak_slab" &&
			proto.BlockFlagsByState(st)&(proto.BlockFlagSlabTop|proto.BlockFlagSlabDouble) == 0 {
			bottomSlabState = st
			break
		}
	}
	if bottomSlabState < 0 {
		t.Fatal("could not find bottom oak_slab state")
	}
	for x := 261; x <= 263; x++ {
		for z := -470; z <= -466; z++ {
			ch := w.Chunks[world.ChunkKey{X: int32(x >> 4), Z: int32(z >> 4)}]
			ch.SetBlockState(x&15, 64, z&15, bottomSlabState)
		}
	}
	w.OnGround = true

	// Target Y is 64.0 so jump is NOT triggered; StepHeight=0.6 should smoothly step up to 64.5.
	ctl.SetTarget(&Vec3{X: 261.5, Y: 64.0, Z: -468.5})

	stepped := false
	maxY := 64.0
	for tick := 1; tick <= 30; tick++ {
		ctl.Step()
		w.Mu.RLock()
		x, y, og := w.X, w.Y, w.OnGround
		w.Mu.RUnlock()
		if y > maxY {
			maxY = y
		}
		if x >= 261.1 && og && math.Abs(y-64.5) < 1e-4 {
			stepped = true
			break
		}
	}

	if !stepped {
		w.Mu.RLock()
		defer w.Mu.RUnlock()
		t.Fatalf("failed to auto-step onto half-slab at y=64.5; ended at (%.4f, %.4f, %.4f) onGround=%v",
			w.X, w.Y, w.Z, w.OnGround)
	}
	if maxY > 64.6 {
		t.Fatalf("unexpected jump while stepping onto half-slab: maxY=%.4f", maxY)
	}
}

func TestFindPathAroundWallAndSteps(t *testing.T) {
	w := world.New()
	// Flat floor at y=63 (walkable surface y=64)
	fillTestBox(t, w, 0, 63, 0, 12, 63, 12, "stone")
	// Wall at x=5, z=1..7, y=64..66 (must go around z=0 or z=8)
	fillTestBox(t, w, 5, 64, 1, 5, 66, 7, "stone")

	// Raised platform at x=8..10, z=3..5, y=64 (top y=65)
	fillTestBox(t, w, 8, 64, 3, 10, 64, 5, "stone")
	// Drop-down pit of 2 blocks at x=11, z=4 (floor at y=61, walkable y=62)
	setTestBlock(t, w, 11, 63, 4, "air")
	setTestBlock(t, w, 11, 62, 4, "air")
	setTestBlock(t, w, 11, 61, 4, "stone")

	// 1. Path around wall and up onto raised platform (2,64,4) -> (9,65,4)
	start := BlockPos{X: 2, Y: 64, Z: 4}
	goal := BlockPos{X: 9, Y: 65, Z: 4}
	path := FindPath(w, start, goal, 1.0, 4000)
	if len(path) == 0 {
		t.Fatalf("expected valid path around wall and up step, got empty path")
	}
	last := path[len(path)-1]
	if heuristic(last, goal) > 1.0 {
		t.Fatalf("path did not reach goal %v; ended at %v", goal, last)
	}
	// Verify no waypoint passes through the wall
	for _, wp := range path {
		if wp.X == 5 && wp.Z >= 1 && wp.Z <= 7 && wp.Y >= 64 && wp.Y <= 66 {
			t.Fatalf("path illegally passed through wall at %v", wp)
		}
	}

	// 2. Path stepping down 2 blocks from (10,65,4) -> wait: 65->62 is 3 blocks (must NOT jump off 3-block cliff directly),
	//    so test 2-block drop from (10,64,6) -> (11,62,4) via (11,64,5) -> (11,62,4).
	startDrop := BlockPos{X: 11, Y: 64, Z: 5}
	goalDrop := BlockPos{X: 11, Y: 62, Z: 4}
	dropPath := FindPath(w, startDrop, goalDrop, 0.5, 1000)
	if len(dropPath) == 0 {
		t.Fatalf("expected valid 2-block drop-down path from %v to %v", startDrop, goalDrop)
	}
	if dropPath[len(dropPath)-1] != goalDrop {
		t.Fatalf("expected drop path to end at %v, got %v", goalDrop, dropPath[len(dropPath)-1])
	}
}

func TestFindPathSafeDiagonals(t *testing.T) {
	w := world.New()
	fillTestBox(t, w, 0, 63, 0, 5, 63, 5, "stone")
	// Diagonal corner blocks at (2,64,1) and (1,64,2) form a diagonal barrier between (1,64,1) and (2,64,2)
	setTestBlock(t, w, 2, 64, 1, "stone")
	setTestBlock(t, w, 2, 65, 1, "stone")
	setTestBlock(t, w, 1, 64, 2, "stone")
	setTestBlock(t, w, 1, 65, 2, "stone")

	nbs := getNeighbors(w, BlockPos{X: 1, Y: 64, Z: 1})
	for _, nb := range nbs {
		if nb.pos == (BlockPos{X: 2, Y: 64, Z: 2}) {
			t.Fatalf("unsafe diagonal move allowed through blocked corners: %v", nb.pos)
		}
	}

	// Remove only one corner -> diagonal must still be blocked
	setTestBlock(t, w, 2, 64, 1, "air")
	setTestBlock(t, w, 2, 65, 1, "air")
	nbs = getNeighbors(w, BlockPos{X: 1, Y: 64, Z: 1})
	for _, nb := range nbs {
		if nb.pos == (BlockPos{X: 2, Y: 64, Z: 2}) {
			t.Fatalf("unsafe diagonal move allowed with one corner still blocked: %v", nb.pos)
		}
	}

	// Remove second corner (both feet and head) -> diagonal (2,64,2) must now be allowed!
	setTestBlock(t, w, 1, 64, 2, "air")
	setTestBlock(t, w, 1, 65, 2, "air")
	nbs = getNeighbors(w, BlockPos{X: 1, Y: 64, Z: 1})
	foundDiag := false
	for _, nb := range nbs {
		if nb.pos == (BlockPos{X: 2, Y: 64, Z: 2}) {
			foundDiag = true
			break
		}
	}
	if !foundDiag {
		t.Fatalf("expected safe diagonal move to (2,64,2) when both corners are clear")
	}
}

func TestDoorAndFenceGateTraversal(t *testing.T) {
	w, ctl := newTestWorldAndCtrl(t, 1.5, 64.0, 3.5)
	w.OnGround = true
	// Floor across x=0..10, z=0..6 at y=63 (walkable y=64)
	fillTestBox(t, w, 0, 63, 0, 10, 63, 6, "stone")

	// Wall 1 at x=4, z=0..6, y=64..66 with wooden door at (4, 64..65, 3)
	fillTestBox(t, w, 4, 64, 0, 4, 66, 6, "stone")
	// Place explicitly CLOSED oak_door and oak_fence_gate states so useOne must be emitted.
	findClosedState := func(name string) int32 {
		for id := int32(0); id <= proto.MaxBlockStateID; id++ {
			if proto.BlockNameByState(id) == name && !proto.IsStateOpen(id) {
				return id
			}
		}
		t.Fatalf("closed state not found for %s", name)
		return 0
	}
	closedDoorSt := findClosedState("oak_door")
	closedGateSt := findClosedState("oak_fence_gate")
	ch0 := w.Chunks[world.ChunkKey{X: 0, Z: 0}]
	ch0.SetBlockState(4, 64, 3, closedDoorSt)
	ch0.SetBlockState(4, 65, 3, closedDoorSt)

	// Wall 2 at x=7, z=0..6, y=64..66 with closed wooden fence gate at (7, 64, 3) and air at (7, 65, 3)
	fillTestBox(t, w, 7, 64, 0, 7, 66, 6, "stone")
	ch0.SetBlockState(7, 64, 3, closedGateSt)
	setTestBlock(t, w, 7, 65, 3, "air")

	// 1. Verify Movements marks door & fence gate with useOne: true
	m := newDefaultMovements(w)
	foundDoorUse := false
	for _, mv := range m.GetNeighbors(BlockPos{X: 3, Y: 64, Z: 3}) {
		if mv.pos == (BlockPos{X: 4, Y: 64, Z: 3}) {
			for _, act := range mv.toPlace {
				if act.useOne && act.pos == (BlockPos{X: 4, Y: 64, Z: 3}) {
					foundDoorUse = true
				}
			}
		}
	}
	if !foundDoorUse {
		t.Fatalf("expected Movements.GetNeighbors to emit useOne action for oak_door at (4,64,3)")
	}

	foundGateUse := false
	for _, mv := range m.GetNeighbors(BlockPos{X: 6, Y: 64, Z: 3}) {
		if mv.pos == (BlockPos{X: 7, Y: 64, Z: 3}) {
			for _, act := range mv.toPlace {
				if act.useOne && act.pos == (BlockPos{X: 7, Y: 64, Z: 3}) {
					foundGateUse = true
				}
			}
		}
	}
	if !foundGateUse {
		t.Fatalf("expected Movements.GetNeighbors to emit useOne action for oak_fence_gate at (7,64,3)")
	}

	// 2. Verify FindPath routes through both the door and fence gate
	path := FindPath(w, BlockPos{X: 1, Y: 64, Z: 3}, BlockPos{X: 9, Y: 64, Z: 3}, 0.5, 2000)
	if len(path) == 0 {
		t.Fatalf("expected path through oak_door and oak_fence_gate, got empty path")
	}
	if path[len(path)-1] != (BlockPos{X: 9, Y: 64, Z: 3}) {
		t.Fatalf("expected path to end at (9,64,3), got %v", path[len(path)-1])
	}

	// 3. Simulate server opening the door (facing=east across X corridor) & gate, then verify Goto traverses and arrives
	findOpenState := func(name, facing string) int32 {
		for id := int32(0); id <= proto.MaxBlockStateID; id++ {
			if proto.BlockNameByState(id) == name && proto.IsStateOpen(id) && (facing == "" || proto.StateFacing(id) == facing) {
				return id
			}
		}
		t.Fatalf("open state not found for %s (facing=%s)", name, facing)
		return 0
	}
	openDoorSt := findOpenState("oak_door", "east")
	openGateSt := findOpenState("oak_fence_gate", "east")
	ch0.SetBlockState(4, 64, 3, openDoorSt)
	ch0.SetBlockState(4, 65, 3, openDoorSt)
	ch0.SetBlockState(7, 64, 3, openGateSt)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go ctl.Run(ctx)

	res := ctl.Goto(ctx, 9.5, 64.0, 3.5, 1.0, 10*time.Second)
	if !res.OK || !res.Arrived {
		t.Fatalf("expected Goto to traverse door & fence gate and arrive, got %+v", res)
	}

	// 4. Verify closed iron_door blocks traversal while open iron_door is walkable, and oak_fence blocks
	closedIronDoor := findClosedState("iron_door")
	ch0.SetBlockState(4, 64, 3, closedIronDoor)
	ch0.SetBlockState(4, 65, 3, closedIronDoor)
	// Seal sides so only x=4, z=3 could connect x<4 to x>4
	fillTestBox(t, w, 4, 64, 0, 4, 66, 2, "stone")
	fillTestBox(t, w, 4, 64, 4, 4, 66, 6, "stone")
	if p := FindPath(w, BlockPos{X: 3, Y: 64, Z: 3}, BlockPos{X: 5, Y: 64, Z: 3}, 0.5, 1000); len(p) != 0 {
		t.Fatalf("expected closed iron_door to block pathfinding, got path %v", p)
	}
	openIronDoor := findOpenState("iron_door", "east")
	ch0.SetBlockState(4, 64, 3, openIronDoor)
	ch0.SetBlockState(4, 65, 3, openIronDoor)
	if p := FindPath(w, BlockPos{X: 3, Y: 64, Z: 3}, BlockPos{X: 5, Y: 64, Z: 3}, 0.5, 1000); len(p) == 0 {
		t.Fatalf("expected open iron_door to be walkable")
	}

	setTestBlock(t, w, 4, 64, 3, "oak_fence")
	setTestBlock(t, w, 4, 65, 3, "air")
	if p := FindPath(w, BlockPos{X: 3, Y: 64, Z: 3}, BlockPos{X: 5, Y: 64, Z: 3}, 0.5, 1000); len(p) != 0 {
		t.Fatalf("expected oak_fence to block pathfinding (not jumpable/walkable), got path %v", p)
	}
}

func TestGotoStuckEarlyAbort(t *testing.T) {
	w, ctl := newTestWorldAndCtrl(t, 2.5, 64.0, 2.5)
	w.OnGround = true
	fillTestBox(t, w, 0, 63, 0, 10, 63, 6, "stone")

	// Freeze controller so the bot cannot make any physical progress (simulating being stuck)
	ctl.SetFrozen(true)

	start := time.Now()
	res := ctl.Goto(context.Background(), 8.5, 64.0, 2.5, 1.0, 15*time.Second)
	elapsed := time.Since(start)

	if res.OK || res.Arrived {
		t.Fatalf("expected stuck Goto to fail, got %+v", res)
	}
	if res.Reason != "stuck" {
		t.Fatalf("expected reason=\"stuck\", got %q (result=%+v)", res.Reason, res)
	}
	if elapsed < 3400*time.Millisecond || elapsed > 6500*time.Millisecond {
		t.Fatalf("expected early stuck abort around 4.5s (well before 15s timeout), took %v", elapsed)
	}
}

func TestFindPathOneBlockJumpTwoBlockDropAndClimb(t *testing.T) {
	w := world.New()
	// Flat corridor at x=1..8, z=2, floor y=63 (walkable y=64), surrounded by walls at z=1 and z=3
	fillTestBox(t, w, 0, 63, 0, 10, 63, 4, "stone")
	fillTestBox(t, w, 0, 64, 1, 10, 67, 1, "stone")
	fillTestBox(t, w, 0, 64, 3, 10, 67, 3, "stone")

	// 1-block step up at x=4..5, y=64 (walkable y=65)
	setTestBlock(t, w, 4, 64, 2, "stone")
	setTestBlock(t, w, 5, 64, 2, "stone")

	// 2-block drop at x=6 (from y=65 down to y=63: floor at y=62)
	setTestBlock(t, w, 6, 64, 2, "air")
	setTestBlock(t, w, 6, 63, 2, "air")
	setTestBlock(t, w, 6, 62, 2, "stone")

	// Path from (2,64,2) -> jump up to (4,65,2) -> (5,65,2) -> 2-block drop to (6,63,2)
	path := FindPath(w, BlockPos{X: 2, Y: 64, Z: 2}, BlockPos{X: 6, Y: 63, Z: 2}, 0.5, 2000)
	if len(path) == 0 {
		t.Fatalf("expected valid path with 1-block jump and 2-block drop, got empty path")
	}
	if path[len(path)-1] != (BlockPos{X: 6, Y: 63, Z: 2}) {
		t.Fatalf("expected path to end at (6,63,2), got %v", path[len(path)-1])
	}

	// Deepen pit at x=6 to a 3-block drop (from y=65 to y=62: floor at y=61) -> allowed (0 fall damage, maxDropDown=3)
	setTestBlock(t, w, 6, 62, 2, "air")
	setTestBlock(t, w, 6, 61, 2, "stone")
	if p := FindPath(w, BlockPos{X: 5, Y: 65, Z: 2}, BlockPos{X: 6, Y: 62, Z: 2}, 0.5, 1000); len(p) == 0 {
		t.Fatalf("expected 3-block drop to succeed (maxDropDown=3, 0 fall damage), got empty path")
	}

	// Deepen pit at x=6 to a 4-block drop (from y=65 to y=61: floor at y=60) -> must be rejected (fall damage starts at 4)
	setTestBlock(t, w, 6, 61, 2, "air")
	setTestBlock(t, w, 6, 60, 2, "stone")
	if p := FindPath(w, BlockPos{X: 5, Y: 65, Z: 2}, BlockPos{X: 6, Y: 61, Z: 2}, 0.5, 1000); len(p) != 0 {
		t.Fatalf("expected 4-block drop to be rejected (maxDropDown=3), got path %v", p)
	}

	// Verify 2-block-high wall cannot be jumped over
	setTestBlock(t, w, 4, 65, 2, "stone")
	if p := FindPath(w, BlockPos{X: 2, Y: 64, Z: 2}, BlockPos{X: 5, Y: 65, Z: 2}, 0.5, 1000); len(p) != 0 {
		t.Fatalf("expected 2-block wall to block jump, got path %v", p)
	}

	// Verify ladder climb-up and water swim-up
	w2 := world.New()
	fillTestBox(t, w2, 0, 63, 0, 4, 63, 4, "stone")
	setTestBlock(t, w2, 2, 64, 2, "ladder")
	setTestBlock(t, w2, 2, 65, 2, "ladder")
	setTestBlock(t, w2, 2, 66, 2, "ladder")
	ladderPath := FindPath(w2, BlockPos{X: 2, Y: 64, Z: 2}, BlockPos{X: 2, Y: 66, Z: 2}, 0.5, 500)
	if len(ladderPath) == 0 || ladderPath[len(ladderPath)-1] != (BlockPos{X: 2, Y: 66, Z: 2}) {
		t.Fatalf("expected ladder climb path to (2,66,2), got %v", ladderPath)
	}

	w3 := world.New()
	fillTestBox(t, w3, 0, 60, 0, 4, 60, 4, "stone")
	setTestBlock(t, w3, 2, 61, 2, "water")
	setTestBlock(t, w3, 2, 62, 2, "water")
	setTestBlock(t, w3, 2, 63, 2, "water")
	waterPath := FindPath(w3, BlockPos{X: 2, Y: 61, Z: 2}, BlockPos{X: 2, Y: 63, Z: 2}, 0.5, 500)
	if len(waterPath) == 0 || waterPath[len(waterPath)-1] != (BlockPos{X: 2, Y: 63, Z: 2}) {
		t.Fatalf("expected water swim-up path to (2,63,2), got %v", waterPath)
	}
}

func TestClimbStairsToUpperFloor(t *testing.T) {
	w, ctl := newTestWorldAndCtrl(t, 0.5, 64.0, 0.5)
	fillTestBox(t, w, -2, 63, -2, 8, 63, 2, "stone")
	setTestBlock(t, w, 2, 64, 0, "oak_stairs")
	fillTestBox(t, w, 3, 64, -2, 6, 64, 2, "oak_planks")
	w.OnGround = true

	target := Vec3{X: 4.5, Y: 65.0, Z: 0.5}
	ctl.SetTarget(&target)
	for i := 0; i < 60; i++ {
		ctl.Step()
	}

	x, y, _ := w.Pos()
	if x < 3.5 || math.Abs(y-65.0) > 0.05 {
		t.Fatalf("expected bot to climb oak_stairs onto y=65 floor, got pos=(%.2f, %.2f)", x, y)
	}
}

func TestOpenableExactCollisionAndNoDiagonalCut(t *testing.T) {
	findState := func(name string, pred func(int32) bool) int32 {
		for st, bi := range proto.BlockStateToBlock {
			if proto.BlockNames[bi] == name && pred(int32(st)) {
				return int32(st)
			}
		}
		t.Fatalf("no state found for %s", name)
		return 0
	}

	// 1. Open door (facing=east, hinge=left) -> 0.1875 leaf on north edge [0, 0.1875], clear center shifts +Z (+0.09375)
	openDoorLeft := findState("oak_door", func(st int32) bool {
		return proto.IsStateOpen(st) && proto.StateFacing(st) == "east" && proto.StateHinge(st) == "left"
	})
	bb := doorCollisionBox(10, 64, 10, openDoorLeft)
	if math.Abs((bb.MaxZ-bb.MinZ)-0.1875) > 1e-6 || bb.MinZ != 10 {
		t.Fatalf("unexpected open door (east,left) AABB: %+v", bb)
	}
	dx, dz := doorClearCenterOffset(openDoorLeft)
	if dx != 0 || math.Abs(dz-0.09375) > 1e-6 {
		t.Fatalf("unexpected clear center offset for open door (east,left): dx=%v dz=%v", dx, dz)
	}

	// 2. Open door (facing=east, hinge=right) -> 0.1875 leaf on south edge [0.8125, 1.0], clear center shifts -Z (-0.09375)
	openDoorRight := findState("oak_door", func(st int32) bool {
		return proto.IsStateOpen(st) && proto.StateFacing(st) == "east" && proto.StateHinge(st) == "right"
	})
	bbR := doorCollisionBox(10, 64, 10, openDoorRight)
	if math.Abs((bbR.MaxZ-bbR.MinZ)-0.1875) > 1e-6 || math.Abs(bbR.MinZ-10.8125) > 1e-6 {
		t.Fatalf("unexpected open door (east,right) AABB: %+v", bbR)
	}
	_, dzR := doorClearCenterOffset(openDoorRight)
	if math.Abs(dzR+0.09375) > 1e-6 {
		t.Fatalf("unexpected clear center offset for open door (east,right): dz=%v", dzR)
	}

	// 3. Open trapdoor has 0.1875 vertical leaf; closed bottom trapdoor has 0.1875 horizontal slab
	openTrap := findState("oak_trapdoor", func(st int32) bool {
		return proto.IsStateOpen(st) && proto.StateFacing(st) == "north"
	})
	tbb := trapdoorCollisionBox(0, 64, 0, openTrap)
	if math.Abs((tbb.MaxZ-tbb.MinZ)-0.1875) > 1e-6 || math.Abs(tbb.MinZ-0.8125) > 1e-6 {
		t.Fatalf("unexpected open trapdoor AABB: %+v", tbb)
	}

	// 4. Fence gate: empty when open, 0.25 centered barrier (1.5 tall) when closed
	openGate := findState("oak_fence_gate", func(st int32) bool { return proto.IsStateOpen(st) })
	if _, has := fenceGateCollisionBox(0, 64, 0, openGate); has {
		t.Fatal("expected open fence gate to have empty collision box")
	}
	closedGate := findState("oak_fence_gate", func(st int32) bool {
		return !proto.IsStateOpen(st) && proto.StateFacing(st) == "north"
	})
	gbb, has := fenceGateCollisionBox(0, 64, 0, closedGate)
	if !has || math.Abs((gbb.MaxZ-gbb.MinZ)-0.25) > 1e-6 || math.Abs((gbb.MaxY-gbb.MinY)-1.5) > 1e-6 {
		t.Fatalf("unexpected closed fence gate AABB: has=%v bb=%+v", has, gbb)
	}

	// 5. Pathfinder must never emit a diagonal step into an open door cell
	w := world.New()
	fillTestBox(t, w, 0, 63, 0, 6, 63, 6, "stone")
	ch0 := w.Chunks[world.ChunkKey{X: 0, Z: 0}]
	ch0.SetBlockState(3, 64, 3, openDoorLeft)
	ch0.SetBlockState(3, 65, 3, openDoorLeft)
	neighbors := getNeighbors(w, BlockPos{X: 2, Y: 64, Z: 2})
	for _, n := range neighbors {
		if n.pos.X == 3 && n.pos.Z == 3 {
			t.Fatalf("expected diagonal move into open door cell (3,64,3) to be forbidden")
		}
	}
}

func TestGotoInterruptsOnDamageWithNoTimeout(t *testing.T) {
	w, ctl := newTestWorldAndCtrl(t, 1.5, 64.0, 2.5)
	w.OnGround = true
	fillTestBox(t, w, 0, 63, 0, 12, 63, 5, "stone")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go ctl.Run(ctx)

	go func() {
		time.Sleep(150 * time.Millisecond)
		w.Mu.Lock()
		w.DamageSeq++
		w.Mu.Unlock()
	}()

	start := time.Now()
	res := ctl.Goto(ctx, 11.5, 64.0, 2.5, 0.5, 0)
	if res.OK || res.Reason != "interrupted_by_damage" {
		t.Fatalf("expected Goto(timeout=0) to interrupt on damage, got %+v", res)
	}
	if time.Since(start) > 1*time.Second {
		t.Fatalf("expected prompt damage interrupt, took %v", time.Since(start))
	}
}

func TestGotoInterruptsOnPlayerMessage(t *testing.T) {
	w, ctl := newTestWorldAndCtrl(t, 1.5, 64.0, 2.5)
	w.OnGround = true
	fillTestBox(t, w, 0, 63, 0, 12, 63, 5, "stone")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go ctl.Run(ctx)

	go func() {
		time.Sleep(150 * time.Millisecond)
		w.Mu.Lock()
		w.ChatSeq++
		w.Mu.Unlock()
	}()

	res := ctl.Goto(ctx, 11.5, 64.0, 2.5, 0.5, 0)
	if res.OK || res.Reason != "interrupted_by_message" {
		t.Fatalf("expected Goto to interrupt on player message, got %+v", res)
	}
}

func TestClimbLadderAndExitToTopFloor(t *testing.T) {
	// 1. Climb 4-block vertical ladder (Y=64..67) and exit sideways at top ladder level (Y=67 -> floor at Y=66)
	w, ctl := newTestWorldAndCtrl(t, 2.5, 64.0, 2.5)
	w.OnGround = true
	fillTestBox(t, w, 0, 63, 0, 6, 63, 6, "stone")
	// Shaft wall at X=1, ladder at X=2 Y=64..67, top platform at X=3..5 Y=66 (walkable Y=67)
	fillTestBox(t, w, 1, 64, 1, 1, 68, 4, "stone")
	for y := 64; y <= 67; y++ {
		setTestBlock(t, w, 2, y, 2, "ladder")
	}
	fillTestBox(t, w, 3, 66, 1, 5, 66, 4, "stone")

	pathSameY := FindPath(w, BlockPos{X: 2, Y: 64, Z: 2}, BlockPos{X: 4, Y: 67, Z: 2}, 0.5, 500)
	if len(pathSameY) == 0 {
		t.Fatal("expected ladder path to same-Y exit (4,67,2)")
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go ctl.Run(ctx)

	res := ctl.Goto(ctx, 4.5, 67.0, 2.5, 0.8, 6*time.Second)
	if !res.OK {
		px, py, pz := w.Pos()
		t.Fatalf("expected bot to climb ladder and exit at (4,67,2), got %+v pos=(%.2f,%.2f,%.2f)", res, px, py, pz)
	}

	// 2. Climb ladder (Y=64..67) and step UP +1 onto top ledge (floor at Y=67, walkable Y=68)
	w2, ctl2 := newTestWorldAndCtrl(t, 2.5, 64.0, 2.5)
	w2.OnGround = true
	fillTestBox(t, w2, 0, 63, 0, 6, 63, 6, "stone")
	fillTestBox(t, w2, 1, 64, 1, 1, 68, 4, "stone")
	for y := 64; y <= 67; y++ {
		setTestBlock(t, w2, 2, y, 2, "ladder")
	}
	fillTestBox(t, w2, 3, 67, 1, 5, 67, 4, "stone")

	pathUpLedge := FindPath(w2, BlockPos{X: 2, Y: 64, Z: 2}, BlockPos{X: 4, Y: 68, Z: 2}, 0.5, 500)
	if len(pathUpLedge) == 0 {
		t.Fatal("expected ladder path to +1 top-ledge exit (4,68,2)")
	}

	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	go ctl2.Run(ctx2)

	res2 := ctl2.Goto(ctx2, 4.5, 68.0, 2.5, 0.8, 6*time.Second)
	if !res2.OK {
		px, py, pz := w2.Pos()
		t.Fatalf("expected bot to climb ladder and step up onto (4,68,2), got %+v pos=(%.2f,%.2f,%.2f)", res2, px, py, pz)
	}
}

func TestStaircaseLTurnNoDiagonalJumpUp(t *testing.T) {
	// Reproduces the basement L-turn staircase:
	// Stairs ascend East along Z=5: (3,69,5) -> (4,70,5) -> (5,71,5),
	// enclosed by walls at X=6 and Z=6, with 1F floor at Y=72 along Z=4 (X=2..5)
	// and stairwell opening at Z=5 (X=3..5, Y=72).
	w, ctl := newTestWorldAndCtrl(t, 4.5, 71.0, 5.5)
	w.OnGround = true

	var eastStair int32 = -1
	for id := int32(0); id < int32(len(proto.BlockStateToBlock)); id++ {
		if proto.BlockNameByState(id) == "polished_deepslate_stairs" &&
			proto.StateFacing(id) == "east" &&
			proto.StateHalf(id) == "bottom" {
			eastStair = id
			break
		}
	}
	if eastStair < 0 {
		t.Fatal("could not find east bottom polished_deepslate_stairs state")
	}

	setTestBlockState(w, 3, 69, 5, eastStair)
	setTestBlockState(w, 4, 70, 5, eastStair)
	setTestBlockState(w, 5, 71, 5, eastStair)
	// 1F floor at Y=72 along Z=4 (walkable Y=73) and west of stairwell
	fillTestBox(t, w, 1, 72, 2, 5, 72, 4, "stone")
	setTestBlock(t, w, 2, 72, 5, "stone")
	// East and South walls around stairwell
	fillTestBox(t, w, 6, 69, 2, 6, 75, 6, "stone")
	fillTestBox(t, w, 1, 69, 6, 6, 75, 6, "stone")

	// 1. From top stair (5,72,5), pathfinder must NOT emit diagonal jump-up to (4,73,4)
	for _, nb := range getNeighbors(w, BlockPos{X: 5, Y: 72, Z: 5}) {
		if nb.pos.X == 4 && nb.pos.Y == 73 && nb.pos.Z == 4 {
			t.Fatalf("diagonal jump-up (5,72,5)->(4,73,4) must be forbidden (upstream mineflayer-pathfinder rule)")
		}
	}

	// 2. Full Goto from (4.5, 71.0, 5.5) up the L-turn staircase to (2.5, 73.0, 4.5) must succeed cleanly
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go ctl.Run(ctx)

	res := ctl.Goto(ctx, 2.5, 73.0, 4.5, 0.8, 6*time.Second)
	if !res.OK || !res.Arrived {
		px, py, pz := w.Pos()
		t.Fatalf("expected bot to climb L-turn staircase to (2.5,73,4.5), got %+v pos=(%.2f,%.2f,%.2f)", res, px, py, pz)
	}
}
