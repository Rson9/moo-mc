package motion

import (
	"math"
	"testing"
	"time"

	"github.com/minorcell/moo-mc/agent-go/internal/proto"
	"github.com/minorcell/moo-mc/agent-go/internal/world"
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
	// Half-slab at x=261..263, y=64 (top y=64.5)
	fillTestBox(t, w, 261, 64, -470, 263, 64, -466, "oak_slab")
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
