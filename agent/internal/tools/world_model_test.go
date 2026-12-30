package tools

import (
	"strings"
	"testing"

	"github.com/minorcell/moo-mc/agent/internal/world"
)

func TestComputeSemanticWorldModelDetectsDestroyedFarmAndInfrastructure(t *testing.T) {
	w := world.New()
	w.X, w.Y, w.Z = 8.5, 70, 8.5
	w.Dimension = "minecraft:overworld"
	secs := make([]*world.Section, world.OverworldSections)
	for i := range secs {
		secs[i] = &world.Section{}
	}
	ch := &world.Chunk{X: 0, Z: 0, MinY: world.OverworldMinY, Sections: secs}
	w.Chunks[world.ChunkKey{X: 0, Z: 0}] = ch

	grassID := findStateID("grass_block")
	waterID := findStateID("water")
	furnaceID := findStateID("furnace")
	hopperID := findStateID("hopper")
	chestID := findStateID("chest")
	if grassID == 0 || waterID == 0 || furnaceID == 0 || hopperID == 0 || chestID == 0 {
		t.Fatal("missing required block state IDs")
	}
	// Water pond + nearby grass soil, zero farmland -> farm status must be "none" with hydrated_soil_near > 0!
	ch.SetBlockState(8, 69, 8, waterID)
	ch.SetBlockState(9, 69, 8, grassID)
	ch.SetBlockState(10, 69, 8, grassID)
	ch.SetBlockState(6, 70, 8, furnaceID)
	ch.SetBlockState(6, 71, 8, hopperID)
	ch.SetBlockState(7, 70, 8, chestID)

	w.Inv[36] = world.Slot{Name: "iron_pickaxe", Count: 1}
	w.Inv[37] = world.Slot{Name: "wheat_seeds", Count: 12}
	w.Inv[6] = world.Slot{Name: "iron_chestplate", Count: 1}

	tb := &Toolbox{World: w}
	wm := tb.ComputeSemanticWorldModel()
	if wm.Farm.Status != "none" || wm.Farm.HydratedSoilNear < 2 || wm.Farm.SeedsCarried != 12 {
		t.Fatalf("unexpected farm model: %+v", wm.Farm)
	}
	if wm.Food.Status != "critical" {
		t.Fatalf("expected critical food status with 0 edible food, got %+v", wm.Food)
	}
	if wm.Infrastructure.ChestCount != 1 || wm.Infrastructure.AutomationCount != 1 || len(wm.Infrastructure.Workstations) != 1 {
		t.Fatalf("unexpected infrastructure model: %+v", wm.Infrastructure)
	}
	if wm.Gear.ArmorPieces != 1 || wm.Gear.PickaxeTier != "iron" {
		t.Fatalf("unexpected gear model: %+v", wm.Gear)
	}
	txt := wm.RenderForPrompt()
	if !strings.Contains(txt, "农田=none") || !strings.Contains(txt, "食物经济=critical") {
		t.Fatalf("unexpected prompt rendering: %s", txt)
	}
}
