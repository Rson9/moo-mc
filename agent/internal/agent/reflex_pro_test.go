package agent

import (
	"math"
	"testing"

	"github.com/minorcell/moo-mc/agent/internal/proto"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

func blockStateForTest(t *testing.T, name string) int32 {
	t.Helper()
	for id := int32(1); id <= proto.MaxBlockStateID; id++ {
		if proto.BlockNameByState(id) == name {
			return id
		}
	}
	t.Fatalf("block state not found: %s", name)
	return 0
}

func makeChunkWorld(t *testing.T) (*world.World, *world.Chunk) {
	t.Helper()
	w := world.New()
	secs := make([]*world.Section, world.OverworldSections)
	for i := range secs {
		secs[i] = &world.Section{}
	}
	ch := &world.Chunk{X: 0, Z: 0, MinY: world.OverworldMinY, Sections: secs}
	w.Chunks[world.ChunkKey{X: 0, Z: 0}] = ch
	return w, ch
}

func TestMLGClutchHelpers(t *testing.T) {
	w, ch := makeChunkWorld(t)
	stone := blockStateForTest(t, "stone")
	water := blockStateForTest(t, "water")

	ch.SetBlockState(5, 60, 5, stone)
	if y, ok := findFallLandingBlock(w, 5, 63, 5, 4); !ok || y != 60 {
		t.Fatalf("expected landing block at y=60, got y=%d ok=%v", y, ok)
	}
	// Water above stone cushions fall -> no clutch needed
	ch.SetBlockState(5, 61, 5, water)
	if _, ok := findFallLandingBlock(w, 5, 63, 5, 4); ok {
		t.Fatal("expected water cushion to suppress MLG landing trigger")
	}

	// Clutch priority: Overworld prefers water_bucket, Nether skips water_bucket for powder_snow_bucket/hay_block
	w.Inv[36] = world.Slot{Name: "hay_block", Count: 4}
	w.Inv[37] = world.Slot{Name: "water_bucket", Count: 1}
	if slot, item := findClutchHotbarSlot(w, false); slot != 1 || item != "water_bucket" {
		t.Fatalf("overworld should pick water_bucket (slot 1), got slot=%d item=%s", slot, item)
	}
	if slot, item := findClutchHotbarSlot(w, true); slot != 0 || item != "hay_block" {
		t.Fatalf("nether should skip water_bucket and pick hay_block (slot 0), got slot=%d item=%s", slot, item)
	}
}

func TestSuffocationDetectionAndPreempt(t *testing.T) {
	w, ch := makeChunkWorld(t)
	gravel := blockStateForTest(t, "gravel")
	fence := blockStateForTest(t, "oak_fence")
	ch.SetBlockState(4, 65, 4, gravel)

	if !isSuffocatingBlock("gravel") || !isSuffocatingBlock("sand") {
		t.Fatal("gravel/sand must be detected as suffocating full cubes")
	}
	if isSuffocatingBlock("air") || isSuffocatingBlock("water") || isSuffocatingBlock("oak_fence") {
		t.Fatal("air/water/fence must not trigger suffocation")
	}

	w.X, w.Y, w.Z = 4.5, 64.0, 4.5
	w.Health = 20
	w.PositionReady = true
	if reason := lethalHazardReason(w, ""); reason != "窒息" {
		t.Fatalf("expected lethalHazardReason=窒息 when head buried in gravel, got %q", reason)
	}

	// Non-full-cube fence at head must NOT trigger suffocation
	ch.SetBlockState(4, 65, 4, fence)
	if reason := lethalHazardReason(w, ""); reason == "窒息" {
		t.Fatalf("fence should not trigger suffocation, got %q", reason)
	}

	// Best dig tool for gravel selects shovel over pickaxe
	w.Inv[36] = world.Slot{Name: "diamond_pickaxe", Count: 1}
	w.Inv[37] = world.Slot{Name: "iron_shovel", Count: 1}
	if slot := findBestDigToolForBlock(w, "gravel"); slot != 1 {
		t.Fatalf("expected iron_shovel (slot 1) for gravel, got slot %d", slot)
	}
}

func TestPearlRescueTargetAndAngles(t *testing.T) {
	w, ch := makeChunkWorld(t)
	endStone := blockStateForTest(t, "end_stone")
	// Solid ledge at (10, 50, 5), player falling over void at (4, 48, 5)
	ch.SetBlockState(10, 49, 5, endStone)

	tx, ty, tz, ok := findPearlRescueTarget(w, 4.5, 48.0, 5.5)
	if !ok {
		t.Fatal("expected pearl rescue target on nearby solid ledge")
	}
	if math.Abs(tx-10.5) > 0.1 || math.Abs(ty-50.5) > 0.1 || math.Abs(tz-5.5) > 0.1 {
		t.Fatalf("unexpected pearl target: (%.1f, %.1f, %.1f)", tx, ty, tz)
	}
	yaw, pitch := calcPearlAngles(4.5, 49.62, 5.5, tx, ty, tz)
	if pitch > 0 || pitch < -85 {
		t.Fatalf("expected upward pearl launch pitch in [-85, 0], got yaw=%.1f pitch=%.1f", yaw, pitch)
	}
}

func TestAvoidEndermanGaze(t *testing.T) {
	// Enderman straight ahead along +Z (yaw=0, pitch=0) at dist=10
	em := []world.Entity{{ID: 99, TypeName: "enderman", X: 0.5, Y: 64.0, Z: 10.5}}
	if !shouldAvoidEndermanGaze(0.5, 65.62, 0.5, 0, -5, em) {
		t.Fatal("expected gaze avoidance when looking straight at enderman eyes")
	}
	// Looking down already (pitch=24) -> safe
	if shouldAvoidEndermanGaze(0.5, 65.62, 0.5, 0, 24, em) {
		t.Fatal("should not trigger when already looking down")
	}
	// Looking away (+X, yaw=-90) -> safe
	if shouldAvoidEndermanGaze(0.5, 65.62, 0.5, -90, 0, em) {
		t.Fatal("should not trigger when looking perpendicular away from enderman")
	}
}

func TestUnderwaterCeilingEscape(t *testing.T) {
	w, ch := makeChunkWorld(t)
	water := blockStateForTest(t, "water")
	planks := blockStateForTest(t, "oak_planks")

	// Wooden dock covering x=4..6, z=4..6 at y=65 over water at y=63..64.
	for x := 3; x <= 7; x++ {
		for z := 3; z <= 7; z++ {
			ch.SetBlockState(x, 63, z, water)
			ch.SetBlockState(x, 64, z, water)
		}
	}
	for x := 4; x <= 6; x++ {
		for z := 4; z <= 6; z++ {
			ch.SetBlockState(x, 65, z, planks)
		}
	}
	// Player at (5, 63, 5) under the dock ceiling -> must escape horizontally out from under planks!
	depth := waterDepthAbove(w, 5, 63, 5)
	tgt, capped := findUnderwaterOpenAirEscape(w, 5, 63, 5, depth)
	if !capped {
		t.Fatal("expected underwater dock ceiling to trigger horizontal open-air escape")
	}
	tx, tz := int(math.Floor(tgt.X)), int(math.Floor(tgt.Z))
	if tx >= 4 && tx <= 6 && tz >= 4 && tz <= 6 {
		t.Fatalf("escape target (%d,%d) is still under the planks dock!", tx, tz)
	}
	// At (3, 63, 5), sky above water is open -> should NOT trigger horizontal escape.
	depthOpen := waterDepthAbove(w, 3, 63, 5)
	if _, cappedOpen := findUnderwaterOpenAirEscape(w, 3, 63, 5, depthOpen); cappedOpen {
		t.Fatal("open-sky water column should not report capped")
	}
}

func TestAfterburnLowFoodPreempt(t *testing.T) {
	w, _ := makeChunkWorld(t)
	w.X, w.Y, w.Z = 5.5, 64.0, 5.5
	w.PositionReady = true
	w.Health = 9
	w.Food = 12
	w.OnFire = true

	if reason := lethalHazardReason(w, "go"); reason != "余火低饱食" {
		t.Fatalf("expected 余火低饱食 preempt when onFire & hp<=10 & food<18, got %q", reason)
	}
	w.Effects = map[int32]int32{world.EffectFireResistance: 1}
	if reason := lethalHazardReason(w, "go"); reason != "" {
		t.Fatalf("with Fire Resistance, onFire should not preempt, got %q", reason)
	}
}
