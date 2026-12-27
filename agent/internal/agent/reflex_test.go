package agent

import (
	"testing"
	"time"

	"github.com/minorcell/moo-mc/agent/internal/proto"
	"github.com/minorcell/moo-mc/agent/internal/tools"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

func testBlockID(t *testing.T, name string) int32 {
	t.Helper()
	for id := int32(0); id <= proto.MaxBlockStateID; id++ {
		if proto.BlockNameByState(id) == name {
			return id
		}
	}
	t.Fatalf("block state not found: %s", name)
	return 0
}

func TestLethalHazardReason(t *testing.T) {
	w := world.New()
	w.PositionReady = true
	w.X, w.Y, w.Z = 5.5, 64.0, 5.5
	w.Health = 20
	w.Air = 300

	if r := lethalHazardReason(w); r != "" {
		t.Fatalf("expected no hazard initially, got %q", r)
	}

	// Close creeper triggers immediate preemption.
	w.Entities[10] = &world.Entity{ID: 10, TypeName: "creeper", X: 7.0, Y: 64.0, Z: 5.5}
	if r := lethalHazardReason(w); r != "近身苦力怕" {
		t.Fatalf("expected 近身苦力怕, got %q", r)
	}
	delete(w.Entities, 10)

	// Low HP under recent damage triggers preemption.
	w.Health = 7
	w.LastDamageAt = time.Now()
	if r := lethalHazardReason(w); r != "残血受击" {
		t.Fatalf("expected 残血受击, got %q", r)
	}
}

func TestFindRetreatTargetMovesAwayFromHostiles(t *testing.T) {
	w := world.New()
	stone := testBlockID(t, "stone")
	for cx := -1; cx <= 1; cx++ {
		for cz := -1; cz <= 1; cz++ {
			secs := make([]*world.Section, world.OverworldSections)
			for i := range secs {
				secs[i] = &world.Section{}
			}
			ch := &world.Chunk{X: int32(cx), Z: int32(cz), MinY: world.OverworldMinY, Sections: secs}
			for x := 0; x < 16; x++ {
				for z := 0; z < 16; z++ {
					ch.SetBlockState(x, 63, z, stone)
				}
			}
			w.Chunks[world.ChunkKey{X: int32(cx), Z: int32(cz)}] = ch
		}
	}

	// Hostile is east (+X) at x=12; player at x=8 -> retreat target must move west (x < 8).
	hostiles := []world.Entity{{ID: 1, TypeName: "wither_skeleton", X: 12.5, Y: 64.0, Z: 8.5}}
	rx, ry, rz, ok := findRetreatTarget(w, 8.5, 64.0, 8.5, hostiles)
	if !ok {
		t.Fatal("expected valid retreat target")
	}
	if rx >= 8.5 || ry != 64.0 {
		t.Fatalf("expected retreat west (rx < 8.5, ry == 64), got (%.1f, %.1f, %.1f)", rx, ry, rz)
	}
}

func TestHasCombatWeapon(t *testing.T) {
	w := world.New()
	tb := &tools.Toolbox{World: w}
	if hasCombatWeapon(tb) {
		t.Fatal("empty inv should not have combat weapon")
	}
	w.Inv[36] = world.Slot{Name: "diamond_pickaxe", Count: 1}
	if hasCombatWeapon(tb) {
		t.Fatal("pickaxe alone should not count as combat weapon")
	}
	w.Inv[37] = world.Slot{Name: "diamond_sword", Count: 1}
	if !hasCombatWeapon(tb) {
		t.Fatal("diamond_sword should count as combat weapon")
	}
}
