package tools

import (
	"testing"

	"github.com/minorcell/moo-mc/agent/internal/world"
)

func TestGoalEvaluatorFoodROIRankingAndRiskSensitivity(t *testing.T) {
	w := world.New()
	w.X, w.Y, w.Z = 8.5, 70, 8.5
	w.Dimension = "minecraft:overworld"
	w.Health = 5 // low HP amplifies travel/combat risk!
	w.Food = 10

	secs := make([]*world.Section, world.OverworldSections)
	for i := range secs {
		secs[i] = &world.Section{}
	}
	ch := &world.Chunk{X: 0, Z: 0, MinY: world.OverworldMinY, Sections: secs}
	w.Chunks[world.ChunkKey{X: 0, Z: 0}] = ch

	grassID := findStateID("grass_block")
	waterID := findStateID("water")
	ch.SetBlockState(8, 69, 8, waterID)
	ch.SetBlockState(9, 69, 8, grassID)
	ch.SetBlockState(10, 69, 8, grassID)

	// Carried: wheat×6 (instant bread!) + fishing_rod (safe nearby water fishing). Zero animals nearby!
	w.Inv[36] = world.Slot{Name: "wheat", Count: 6}
	w.Inv[37] = world.Slot{Name: "fishing_rod", Count: 1}

	wmStore := NewWorldMemoryStore(t.TempDir() + "/wm.json")
	// Add a distant village 800 blocks away in memory!
	wmStore.pois["overworld:808,70,8"] = POI{
		Key: "overworld:808,70,8", Dim: "overworld", Kind: "village", Block: "bell", Pos: [3]int{808, 70, 8},
	}

	tb := &Toolbox{World: w, WorldMem: wmStore}
	wm := tb.ComputeSemanticWorldModel()
	opts := tb.evalFoodOptions(wm, "overworld", 8.5, 70, 8.5, 5, 0, w.InvSummary())

	scores := make(map[string]float64)
	for _, o := range opts {
		scores[o.Method] = o.Score
	}
	if !(scores["craft_bread"] > scores["fish_nearby"] &&
		scores["fish_nearby"] > scores["hunt_explore"] &&
		scores["hunt_explore"] > scores["travel_village"]) {
		t.Fatalf("expected ROI order craft_bread > fish_nearby > hunt_explore > travel_village, got %+v", scores)
	}
	// Verify distant village at low HP is strongly penalized (< 15) while instant bread is high (> 75).
	if scores["craft_bread"] < 75 || scores["travel_village"] > 15 {
		t.Fatalf("unexpected score spread: bread=%.1f village=%.1f", scores["craft_bread"], scores["travel_village"])
	}
}

func TestShouldUseBowAttackCombatSpacing(t *testing.T) {
	// Ground melee mobs within 9m on level terrain should use sword/axe melee, NEVER slow 1.1s bow draw!
	if shouldUseBowAttack("zombie", 6.5, 0.0, true, false, false) {
		t.Fatal("zombie at 6.5m on level ground should use melee, not bow")
	}
	if shouldUseBowAttack("creeper", 5.6, 0.0, true, false, false) {
		t.Fatal("creeper at 5.6m on level ground should use W-Tap melee, not bow")
	}
	// Distant melee mob (>9m) or elevated mob (dy=4) or ranged skeleton at 8m -> bow is appropriate.
	if !shouldUseBowAttack("zombie", 14.0, 0.0, true, false, false) {
		t.Fatal("zombie at 14m should allow bow")
	}
	if !shouldUseBowAttack("zombie", 6.0, 4.0, true, false, false) {
		t.Fatal("elevated zombie (dy=4) should allow bow")
	}
	if !shouldUseBowAttack("skeleton", 8.0, 0.0, true, false, false) {
		t.Fatal("skeleton at 8m should allow bow")
	}
}
