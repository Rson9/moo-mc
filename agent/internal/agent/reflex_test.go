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

	if r := lethalHazardReason(w, "dig"); r != "" {
		t.Fatalf("expected no hazard initially, got %q", r)
	}

	// Close creeper triggers immediate preemption even during go.
	w.Entities[10] = &world.Entity{ID: 10, TypeName: "creeper", X: 7.0, Y: 64.0, Z: 5.5}
	if r := lethalHazardReason(w, "go"); r != "近身苦力怕" {
		t.Fatalf("expected 近身苦力怕, got %q", r)
	}
	delete(w.Entities, 10)

	// Low HP under recent damage preempts stationary tools (dig) but NEVER cancels an active go() retreat.
	w.Health = 7
	w.LastDamageAt = time.Now()
	if r := lethalHazardReason(w, "dig"); r != "残血受击" {
		t.Fatalf("expected 残血受击 for dig, got %q", r)
	}
	if r := lethalHazardReason(w, "go"); r != "" {
		t.Fatalf("expected go NOT to be preempted on low-HP damage, got %q", r)
	}

	// Dynamic 60s aggro: any neutral mob (e.g. piglin) that damaged us within 60s is treated as hostile.
	piglin := &world.Entity{ID: 99, TypeName: "piglin", X: 6.5, Y: 64.0, Z: 5.5}
	now := time.Now()
	if w.IsHostileEntityLocked(piglin, now) {
		t.Fatal("unprovoked piglin should not be hostile before aggro")
	}
	w.AggroUntil = map[int32]time.Time{99: now.Add(60 * time.Second)}
	if !w.IsHostileEntityLocked(piglin, now) {
		t.Fatal("piglin that damaged us within 60s must be treated as hostile")
	}
	if w.IsHostileEntityLocked(piglin, now.Add(61*time.Second)) {
		t.Fatal("aggro should expire after 60s")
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
