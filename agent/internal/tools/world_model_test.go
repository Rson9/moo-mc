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

func TestWorldModelPreservesFarmAcrossBaseAndUnlocksEndCityProgression(t *testing.T) {
	w := world.New()
	w.Dimension = "minecraft:overworld"
	w.Health = 20
	w.Food = 18
	w.ExpLevel = 22
	// Full netherite gear, 0 direct carried cooked food, standing at farm (-698, 70, 462) initially.
	w.Inv[5] = world.Slot{Name: "netherite_helmet", Count: 1}
	w.Inv[6] = world.Slot{Name: "netherite_chestplate", Count: 1}
	w.Inv[7] = world.Slot{Name: "netherite_leggings", Count: 1}
	w.Inv[8] = world.Slot{Name: "netherite_boots", Count: 1}
	w.Inv[36] = world.Slot{Name: "netherite_pickaxe", Count: 1}
	w.Inv[37] = world.Slot{Name: "netherite_sword", Count: 1}
	w.Inv[38] = world.Slot{Name: "iron_hoe", Count: 1}
	w.Inv[45] = world.Slot{Name: "shield", Count: 1}

	mem := NewWorldMemoryStore(t.TempDir() + "/wm.json")
	mem.SetFact("ender_dragon_slain", "true", "dragon egg seen")
	mem.RecordChestContents("overworld", [3]int{-724, 70, 455}, "chest", map[string]int{"blaze_rod": 33, "dirt": 128})
	mem.UpdateLocalFarmVector("overworld", -698, 69, 462, 32, 31, 0, 15)
	mem.ObservePeerChat("moo", "overworld", "我拿了2面包，补粮好了，在末地出生点等你一起去末地城找鞘翅～")

	// Move player 28 blocks away to chest area (-726, 70, 456) where local ±20 voxel scan sees zero farmland!
	w.X, w.Y, w.Z = -726.0, 70.0, 456.0
	tb := &Toolbox{World: w, WorldMem: mem}

	wm := tb.ComputeSemanticWorldModel()
	if wm.Farm.Status != "growing" || wm.Farm.Farmland != 32 || wm.Farm.GrowingCrops != 31 {
		t.Fatalf("expected remembered 32-block growing farm when standing 28m away at chests, got %+v", wm.Farm)
	}
	if wm.Food.Status != "growing" || !wm.Food.PeerFoodReady {
		t.Fatalf("expected non-blocking Food.Status=growing with ready peer, got %+v", wm.Food)
	}
	hasEndCity := false
	for _, o := range wm.GoalOptions {
		if o.Method == "rebuild_farm" {
			t.Fatalf("must NOT recommend rebuild_farm when 32-block farm is already growing: %+v", wm.GoalOptions)
		}
		if o.Method == "end_city_elytra" {
			hasEndCity = true
		}
	}
	if !hasEndCity {
		t.Fatalf("expected end_city_elytra progression option in top ROI options, got %+v", wm.GoalOptions)
	}
}
