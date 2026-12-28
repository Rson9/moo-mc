package tools

import (
	"context"
	"testing"

	"github.com/minorcell/moo-mc/agent/internal/proto"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

func TestCalcBowAngles(t *testing.T) {
	// Target 30 blocks ahead at same elevation: pitch must be negative (aim slightly up to counter gravity)
	yaw, pitch := calcBowAngles(0, 66, 0, 0, 66, 30)
	if yaw < -1 || yaw > 1 {
		t.Fatalf("expected yaw ~0 for +Z target, got %.2f", yaw)
	}
	if pitch >= 0 || pitch < -25 {
		t.Fatalf("expected slight upward pitch (-1..-25 deg) for 30m flat shot, got %.2f", pitch)
	}

	// Flying ghast 20 blocks ahead and 20 blocks higher: must aim strongly upward (pitch < -45 deg)
	_, highPitch := calcBowAngles(0, 66, 0, 20, 86, 0)
	if highPitch > -45 || highPitch < -80 {
		t.Fatalf("expected steep upward pitch for flying ghast, got %.2f", highPitch)
	}
}

func TestShouldUseBowAttack(t *testing.T) {
	// Close-range targets must prefer melee even when player can shoot (no sticky bow hijack).
	if shouldUseBowAttack("skeleton", 2.5, 0, true, false, false) {
		t.Fatal("close skeleton should use melee, not bow")
	}
	if shouldUseBowAttack("chicken", 3.0, 0, true, false, false) {
		t.Fatal("close chicken should use melee, not bow")
	}
	if shouldUseBowAttack("blaze", 3.0, 1.0, true, false, false) {
		t.Fatal("close low blaze should use melee, not bow")
	}

	// High or distant blaze uses bow.
	if !shouldUseBowAttack("blaze", 12.0, 0.5, true, false, false) {
		t.Fatal("distant blaze should use bow")
	}
	if !shouldUseBowAttack("blaze", 3.5, 4.0, true, false, false) {
		t.Fatal("high hovering blaze should use bow")
	}

	// Strictly flying mobs always use bow when available.
	if !shouldUseBowAttack("ghast", 4.0, 0, true, false, false) {
		t.Fatal("ghast should use bow")
	}

	// Enderman is immune to arrows -> never bow even if distant or explicitly requested.
	if shouldUseBowAttack("enderman", 15.0, 0, true, false, false) {
		t.Fatal("enderman must never use bow")
	}
	if shouldUseBowAttack("enderman", 15.0, 0, true, true, false) {
		t.Fatal("enderman must never use bow even with wantBow")
	}

	// Explicit overrides for normal mobs.
	if !shouldUseBowAttack("skeleton", 3.0, 0, true, true, false) {
		t.Fatal("explicit wantBow should use bow for skeleton")
	}
	if shouldUseBowAttack("skeleton", 12.0, 0, true, false, true) {
		t.Fatal("explicit wantMelee should force melee")
	}
}

func TestTargetCenterHeightSmallMobs(t *testing.T) {
	if h := targetCenterHeight("chicken"); h >= 0.7 {
		t.Fatalf("chicken aim height %.2f is above chicken head (0.7)", h)
	}
	if h := targetCenterHeight("pig"); h >= 0.9 {
		t.Fatalf("pig aim height %.2f is above pig head (0.9)", h)
	}
	if h := targetCenterHeight("ghast"); h < 1.8 {
		t.Fatalf("ghast aim height %.2f too low", h)
	}
}

func TestUseBowAttackRejectsBlockedLOS(t *testing.T) {
	w := world.New()
	secs := make([]*world.Section, world.OverworldSections)
	for i := range secs {
		secs[i] = &world.Section{}
	}
	ch := &world.Chunk{X: 0, Z: 0, MinY: world.OverworldMinY, Sections: secs}
	w.Chunks[world.ChunkKey{X: 0, Z: 0}] = ch

	w.X, w.Y, w.Z = 0.5, 64.0, 0.5
	w.Health = 20
	w.Inv[36] = world.Slot{Name: "bow", Count: 1}
	w.Inv[37] = world.Slot{Name: "arrow", Count: 16}

	// Find cobblestone state ID and build a solid wall at z=2, y=64..66.
	var cobbleID int32
	for id := int32(1); id <= proto.MaxBlockStateID; id++ {
		if proto.BlockNameByState(id) == "cobblestone" {
			cobbleID = id
			break
		}
	}
	if cobbleID == 0 {
		t.Fatal("cobblestone state ID not found")
	}
	ch.SetBlockState(0, 64, 2, cobbleID)
	ch.SetBlockState(0, 65, 2, cobbleID)
	ch.SetBlockState(0, 66, 2, cobbleID)

	target := &world.Entity{ID: 42, TypeName: "blaze", X: 0.5, Y: 64.0, Z: 6.5}
	w.Entities[42] = target

	tb := &Toolbox{World: w}
	res := tb.useBowAttack(context.Background(), target, 0, 3)
	if ok, _ := res["ok"].(bool); ok {
		t.Fatalf("expected ok=false when LOS is blocked by wall, got %+v", res)
	}
	if res["reason"] != "arc_blocked" && res["reason"] != "los_blocked" {
		t.Fatalf("expected reason=arc_blocked, got %+v", res)
	}
}

func TestParseInt3AndObserveAutoMode(t *testing.T) {
	cases := []any{
		[]any{float64(-235), float64(72), float64(-150)},
		"[-235, 72, -150]",
		"-235,72,-150",
		"(-235 72 -150)",
		map[string]any{"x": float64(-235), "y": float64(72), "z": float64(-150)},
	}
	for _, tc := range cases {
		p, ok := parseInt3(tc)
		if !ok || p != [3]int{-235, 72, -150} {
			t.Fatalf("parseInt3(%#v) = (%v, %v), want ([-235 72 -150], true)", tc, p, ok)
		}
	}

	w := world.New()
	w.X, w.Y, w.Z = 0.5, 64.0, 0.5
	tb := &Toolbox{World: w}

	// Passing `to` without `mode` must auto-infer mode="relate".
	res := tb.ObserveDispatch(map[string]any{"to": "[-3, 64, 0]"})
	if ok, _ := res["ok"].(bool); !ok || res["mode"] != "relate" {
		t.Fatalf("expected auto-inferred mode=relate, got %+v", res)
	}
}

func TestBowArcBlockedByLowCeilingAndVelocityLead(t *testing.T) {
	w := world.New()
	secs := make([]*world.Section, world.OverworldSections)
	for i := range secs {
		secs[i] = &world.Section{}
	}
	ch0 := &world.Chunk{X: 0, Z: 0, MinY: world.OverworldMinY, Sections: secs}
	w.Chunks[world.ChunkKey{X: 0, Z: 0}] = ch0

	secs1 := make([]*world.Section, world.OverworldSections)
	for i := range secs1 {
		secs1[i] = &world.Section{}
	}
	ch1 := &world.Chunk{X: 0, Z: 1, MinY: world.OverworldMinY, Sections: secs1}
	w.Chunks[world.ChunkKey{X: 0, Z: 1}] = ch1

	var brickID int32
	for id := int32(1); id <= proto.MaxBlockStateID; id++ {
		if proto.BlockNameByState(id) == "nether_bricks" {
			brickID = id
			break
		}
	}
	// Build a low 2-block ceiling at y=66 from z=0..38: straight LOS at y=65.62 is clear,
	// while a 36-block vanilla bow parabola peaks above y=66.0 and clips the ceiling!
	secs2 := make([]*world.Section, world.OverworldSections)
	for i := range secs2 {
		secs2[i] = &world.Section{}
	}
	ch2 := &world.Chunk{X: 0, Z: 2, MinY: world.OverworldMinY, Sections: secs2}
	w.Chunks[world.ChunkKey{X: 0, Z: 2}] = ch2
	for z := 0; z < 16; z++ {
		ch0.SetBlockState(0, 66, z, brickID)
		ch1.SetBlockState(0, 66, z, brickID)
	}
	for z := 0; z < 8; z++ {
		ch2.SetBlockState(0, 66, z, brickID)
	}

	yaw, pitch := calcBowAngles(0.5, 65.62, 0.5, 0.5, 65.0, 36.5)
	clear, blocker := checkBowArcClear(w, 0.5, 65.62, 0.5, 0.5, 65.0, 36.5, yaw, pitch)
	if clear || blocker == nil || blocker.Block != "nether_bricks" {
		t.Fatalf("expected bow arc blocked by low nether_bricks ceiling, got clear=%v blocker=%+v", clear, blocker)
	}

	// Velocity lead shifts aim ahead of moving target.
	lx, ly, lz := leadBowTarget(10, 65, 20, 0.2, 0, 0, true, 27.0)
	if lx <= 11.5 || ly != 65 || lz != 20 {
		t.Fatalf("expected positive X lead for moving target, got (%.2f, %.2f, %.2f)", lx, ly, lz)
	}
}
