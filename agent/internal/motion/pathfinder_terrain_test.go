package motion

import (
	"testing"
	"time"

	"github.com/minorcell/moo-mc/agent/internal/proto"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

const testThinkTimeout = 5 * time.Second

func blockStateID(t *testing.T, name string) int32 {
	t.Helper()
	for id := int32(0); id <= proto.MaxBlockStateID; id++ {
		if proto.BlockNameByState(id) == name {
			return id
		}
	}
	t.Fatalf("block state not found: %s", name)
	return 0
}

func makeFlatChunk(t *testing.T, floorBlock string) (*world.World, *world.Chunk) {
	t.Helper()
	w := world.New()
	secs := make([]*world.Section, world.OverworldSections)
	for i := range secs {
		secs[i] = &world.Section{}
	}
	ch := &world.Chunk{X: 0, Z: 0, MinY: world.OverworldMinY, Sections: secs}
	w.Chunks[world.ChunkKey{X: 0, Z: 0}] = ch

	floor := blockStateID(t, floorBlock)
	for x := 0; x <= 15; x++ {
		for z := 0; z <= 15; z++ {
			ch.SetBlockState(x, 63, z, floor)
		}
	}
	return w, ch
}

func TestPathfinderDigThroughTerrainAndLavaSafety(t *testing.T) {
	w, ch := makeFlatChunk(t, "netherrack")
	rack := blockStateID(t, "netherrack")
	lava := blockStateID(t, "lava")
	planks := blockStateID(t, "oak_planks")

	// Build a solid 1-thick netherrack wall across x=5 (z=0..15, y=64..66)
	for z := 0; z <= 15; z++ {
		for y := 64; y <= 66; y++ {
			ch.SetBlockState(5, y, z, rack)
		}
	}

	start := BlockPos{X: 3, Y: 64, Z: 8}
	goal := newGoalNear(7.5, 64, 8.5, 0.5)

	// 1. Walk-only fails to cross wall.
	mWalk := newDefaultMovements(w)
	resWalk := newAStar(Move{pos: start}, mWalk, goal, testThinkTimeout, 2000).compute()
	if resWalk.status == "success" {
		t.Fatal("walk-only movements should not pass through solid netherrack wall")
	}

	// 2. CanDig succeeds and records blocks to break.
	mDig := newDefaultMovements(w)
	mDig.CanDig = true
	resDig := newAStar(Move{pos: start}, mDig, goal, testThinkTimeout, 2000).compute()
	if resDig.status != "success" {
		t.Fatalf("CanDig movements should dig through netherrack wall, got status=%s", resDig.status)
	}
	broken := 0
	for _, mv := range resDig.path {
		broken += len(mv.toBreak)
	}
	if broken < 2 {
		t.Fatalf("expected at least 2 wall blocks in toBreak, got %d", broken)
	}

	// 3. Lava adjacent to a block makes it unsafe to break; planks (house walls) are never broken.
	ch.SetBlockState(5, 64, 8, rack)
	ch.SetBlockState(5, 65, 8, rack)
	ch.SetBlockState(6, 65, 8, lava)
	if mDig.safeToBreak(mDig.getBlock(BlockPos{X: 5, Y: 65, Z: 8}, 0, 0, 0)) {
		t.Fatal("block adjacent to lava must NOT be safeToBreak")
	}
	ch.SetBlockState(5, 64, 3, planks)
	if mDig.safeToBreak(mDig.getBlock(BlockPos{X: 5, Y: 64, Z: 3}, 0, 0, 0)) {
		t.Fatal("oak_planks must NOT be safeToBreak")
	}
}

func TestPathfinderBridgeOverLavaGap(t *testing.T) {
	w, ch := makeFlatChunk(t, "netherrack")
	air := blockStateID(t, "air")
	lava := blockStateID(t, "lava")

	// Carve a 2-block wide lava trench at x=5..6 across z=0..15.
	for x := 5; x <= 6; x++ {
		for z := 0; z <= 15; z++ {
			ch.SetBlockState(x, 63, z, lava)
			ch.SetBlockState(x, 62, z, air)
		}
	}

	start := BlockPos{X: 3, Y: 64, Z: 8}
	goal := newGoalNear(8.5, 64, 8.5, 0.5)

	mPlace := newDefaultMovements(w)
	mPlace.CanPlace = true
	res := newAStar(Move{pos: start}, mPlace, goal, testThinkTimeout, 3000).compute()
	if res.status != "success" {
		t.Fatalf("CanPlace should bridge over 2-block lava gap, got status=%s", res.status)
	}
	placed := 0
	for _, mv := range res.path {
		for _, act := range mv.toPlace {
			if !act.useOne {
				placed++
			}
		}
	}
	if placed < 2 {
		t.Fatalf("expected at least 2 bridge blocks placed, got %d", placed)
	}
}

func TestPathfinderPillarUpToHighLedge(t *testing.T) {
	w, ch := makeFlatChunk(t, "stone")
	stone := blockStateID(t, "stone")

	// Build a high ledge at x=6, y=67 (4 blocks above floor y=63, so standing Y=68 vs start Y=64).
	for z := 6; z <= 10; z++ {
		ch.SetBlockState(6, 67, z, stone)
		ch.SetBlockState(7, 67, z, stone)
	}

	start := BlockPos{X: 5, Y: 64, Z: 8}
	goal := newGoalNear(6.5, 68, 8.5, 0.5)

	mTower := newDefaultMovements(w)
	mTower.CanPlace = true
	mTower.Allow1By1Towers = true
	res := newAStar(Move{pos: start}, mTower, goal, testThinkTimeout, 3000).compute()
	if res.status != "success" {
		t.Fatalf("Allow1By1Towers should pillar up to y=68 ledge, got status=%s", res.status)
	}
	placed := 0
	for _, mv := range res.path {
		for _, act := range mv.toPlace {
			if !act.useOne {
				placed++
			}
		}
	}
	if placed < 3 {
		t.Fatalf("expected at least 3 pillar blocks placed, got %d", placed)
	}
}

func TestPostProcessPathDigWaypointYNotInflated(t *testing.T) {
	w, ch := makeFlatChunk(t, "stone")
	stone := blockStateID(t, "stone")
	// Solid block at (5, 64, 8) scheduled to be broken before stepping into it.
	ch.SetBlockState(5, 64, 8, stone)
	ch.SetBlockState(5, 65, 8, stone)

	moves := []Move{{
		pos:     BlockPos{X: 5, Y: 64, Z: 8},
		cost:    21,
		toBreak: []BlockPos{{X: 5, Y: 64, Z: 8}, {X: 5, Y: 65, Z: 8}},
	}}
	wps := postProcessPath(w, moves)
	if len(wps) != 1 {
		t.Fatalf("expected 1 waypoint, got %d", len(wps))
	}
	if wps[0].pos.Y != 64.0 {
		t.Fatalf("expected dug waypoint Y=64.0 (floor top), got %.2f (would cause ceiling jump bug)", wps[0].pos.Y)
	}
}

func TestPathfinderBridgeOverWaterAndMagmaSafety(t *testing.T) {
	w, ch := makeFlatChunk(t, "stone")
	water := blockStateID(t, "water")
	magma := blockStateID(t, "magma_block")

	// Carve a 2-block water channel at x=5..6, y=63.
	for x := 5; x <= 6; x++ {
		for z := 0; z <= 15; z++ {
			ch.SetBlockState(x, 63, z, water)
		}
	}

	mPlace := newDefaultMovements(w)
	mPlace.CanPlace = true
	mPlace.CanDig = true
	res := newAStar(Move{pos: BlockPos{X: 3, Y: 64, Z: 8}}, mPlace, newGoalNear(8.5, 64, 8.5, 0.5), testThinkTimeout, 3000).compute()
	if res.status != "success" {
		t.Fatalf("CanPlace should bridge over water channel, got status=%s", res.status)
	}

	// magma_block must NOT be safeToBreak (consistent with isBlockToAvoid).
	ch.SetBlockState(2, 64, 2, magma)
	if mPlace.safeToBreak(mPlace.getBlock(BlockPos{X: 2, Y: 64, Z: 2}, 0, 0, 0)) {
		t.Fatal("magma_block must NOT be safeToBreak")
	}
}

func TestSneakMaybeBackOffFromEdge(t *testing.T) {
	w := world.New()
	secs := make([]*world.Section, world.OverworldSections)
	for i := range secs {
		secs[i] = &world.Section{}
	}
	ch := &world.Chunk{X: 0, Z: 0, MinY: world.OverworldMinY, Sections: secs}
	w.Chunks[world.ChunkKey{X: 0, Z: 0}] = ch

	// Single isolated stone block at (5, 63, 5) surrounded by air.
	stone := blockStateID(t, "stone")
	ch.SetBlockState(5, 63, 5, stone)

	ctl := NewController(nil, w)
	pos := Vec3{X: 5.5, Y: 64.0, Z: 5.5}
	vel := Vec3{}
	onGround := true

	// Try to walk +2.0 blocks in X while sneaking: must be clamped so player stays supported on (5,63,5).
	ctl.moveEntity(&pos, &vel, 2.0, 0, 0, &onGround, true)
	if pos.X > 6.31 {
		t.Fatalf("sneak cliff-edge clamp failed: pos.X=%.3f slid off (5,63,5) edge", pos.X)
	}
	if !ctl.hasSupportBelow(getPlayerBB(pos)) {
		t.Fatalf("expected player AABB at pos.X=%.3f to remain supported", pos.X)
	}
}
