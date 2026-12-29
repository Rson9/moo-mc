package tools

import (
	"testing"

	"github.com/minorcell/moo-mc/agent/internal/motion"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

func TestMarginalStoneInventoryWeights(t *testing.T) {
	var inv [46]world.Slot
	inv[9] = world.Slot{Name: "diamond", Count: 4}
	inv[10] = world.Slot{Name: "iron_pickaxe", Count: 1}
	inv[11] = world.Slot{Name: "wooden_pickaxe", Count: 1} // obsolete duplicate
	inv[12] = world.Slot{Name: "cobblestone", Count: 64}   // 1st scaffold stack
	inv[13] = world.Slot{Name: "cobblestone", Count: 64}   // 2nd stack
	inv[14] = world.Slot{Name: "cobblestone", Count: 64}   // 3rd stack (clutter)
	inv[15] = world.Slot{Name: "netherrack", Count: 64}    // 4th bulk stack (clutter)
	inv[16] = world.Slot{Name: "cooked_porkchop", Count: 16}

	scored := ScoreInventorySlots(inv)
	bySlot := make(map[int]SlotUtility)
	for _, u := range scored {
		bySlot[u.SlotIdx] = u
	}

	if bySlot[9].Weight < 90 {
		t.Fatalf("expected diamond weight >= 90, got %.1f", bySlot[9].Weight)
	}
	if bySlot[10].Weight < 90 {
		t.Fatalf("expected best iron_pickaxe weight >= 90, got %.1f", bySlot[10].Weight)
	}
	if bySlot[11].Weight >= 25 {
		t.Fatalf("expected obsolete wooden_pickaxe weight < 25, got %.1f", bySlot[11].Weight)
	}
	if bySlot[12].Weight < 65 {
		t.Fatalf("expected 1st cobblestone scaffold stack weight >= 65, got %.1f", bySlot[12].Weight)
	}
	if bySlot[13].Weight >= 35 || bySlot[13].Weight <= 10 {
		t.Fatalf("expected 2nd cobblestone stack weight in (10,35), got %.1f", bySlot[13].Weight)
	}
	if bySlot[14].Weight > 10 || bySlot[15].Weight > 10 {
		t.Fatalf("expected 3rd/4th bulk stacks weight <= 10, got cobble3=%.1f rack=%.1f", bySlot[14].Weight, bySlot[15].Weight)
	}

	// ComputeStashPlan should stash excess cobble (128 out of 192), netherrack (64), wooden_pickaxe (1),
	// while keeping the primary 64 cobblestone stack, iron_pickaxe, diamond, and food!
	plan := ComputeStashPlan(inv)
	stashMap := make(map[string]int)
	for _, r := range plan {
		stashMap[r.Item] = r.Count
	}
	if stashMap["cobblestone"] != 128 {
		t.Fatalf("expected stash cobblestone=128 (keep 1st stack of 64), got %d", stashMap["cobblestone"])
	}
	if stashMap["netherrack"] != 64 || stashMap["wooden_pickaxe"] != 1 {
		t.Fatalf("expected netherrack=64 and wooden_pickaxe=1 in stash plan, got %+v", stashMap)
	}
	if stashMap["diamond"] > 0 || stashMap["iron_pickaxe"] > 0 || stashMap["cooked_porkchop"] > 0 {
		t.Fatalf("should never stash diamond/best pickaxe/primary food, got %+v", stashMap)
	}
}

func TestGOAPToolCraftingChainFromRawMaterials(t *testing.T) {
	// Scenario 1: Wants to mine iron_ore with NO pickaxe and NO crafting_table, only raw oak_log + cobblestone!
	inv := map[string]int{
		"oak_log":     3,
		"cobblestone": 6,
	}
	dec := EvaluateToolForGoal(inv, "iron_ore", 4, false)
	if !dec.ShouldCraft || dec.TargetTool != "stone_pickaxe" {
		t.Fatalf("expected GOAP to craft stone_pickaxe for iron_ore from raw logs+cobble, got %+v", dec)
	}
	hasTableStep := false
	for _, st := range dec.Steps {
		if st.Item == "crafting_table" {
			hasTableStep = true
		}
	}
	if !hasTableStep {
		t.Fatalf("expected GOAP craft chain to automatically include crafting_table, got %+v", dec.Steps)
	}

	// Scenario 2: Mining diamond_ore with stone_pickaxe while carrying iron_ingots + sticks + table -> upgrade to iron_pickaxe!
	inv2 := map[string]int{
		"stone_pickaxe":  1,
		"iron_ingot":     3,
		"stick":          2,
		"crafting_table": 1,
	}
	dec2 := EvaluateToolForGoal(inv2, "diamond_ore", 2, false)
	if !dec2.ShouldCraft || dec2.TargetTool != "iron_pickaxe" {
		t.Fatalf("expected GOAP to upgrade stone_pickaxe -> iron_pickaxe for diamond_ore, got %+v", dec2)
	}

	// Scenario 3: Already holding iron_pickaxe mining stone -> no unnecessary crafting!
	inv3 := map[string]int{
		"iron_pickaxe": 1,
		"oak_log":      4,
		"cobblestone":  64,
	}
	dec3 := EvaluateToolForGoal(inv3, "stone", 8, true)
	if dec3.ShouldCraft {
		t.Fatalf("should not craft redundant pickaxe when iron_pickaxe already carried, got %+v", dec3)
	}
}

func TestSelectBestCruiseGoalWeights(t *testing.T) {
	// Hungry overrides everything
	g1 := SelectBestCruiseGoal("overworld", "survival", 10, motion.BlockPos{0, 40, 0}, true, 35, 6, true, true, true, true, 8, map[string]int{}, false)
	if g1.Kind != "eat" {
		t.Fatalf("expected eat when hungry, got %+v", g1)
	}

	// Underground Overworld escapes to surface before gathering
	g2 := SelectBestCruiseGoal("overworld", "survival", 20, motion.BlockPos{0, 40, 0}, true, 12, 50, false, false, false, false, 16, map[string]int{"iron_pickaxe": 1}, false)
	if g2.Kind != "escape_surface" {
		t.Fatalf("expected escape_surface when underground, got %+v", g2)
	}

	// Missing pickaxe with raw logs+cobble triggers proactive craft_tool
	g3 := SelectBestCruiseGoal("overworld", "survival", 20, motion.BlockPos{0, 68, 0}, false, 12, 50, false, false, false, false, 16, map[string]int{"oak_log": 3, "cobblestone": 6}, false)
	if g3.Kind != "craft_tool" {
		t.Fatalf("expected craft_tool when pickaxe missing but craftable, got %+v", g3)
	}

	// Full inventory with 3rd+ stone stack (weight 6) and no chest triggers drop_clutter
	g4 := SelectBestCruiseGoal("the_nether", "survival", 20, motion.BlockPos{0, 80, 0}, false, 35, 6, false, false, false, false, 16, map[string]int{"iron_pickaxe": 1}, false)
	if g4.Kind != "drop_clutter" {
		t.Fatalf("expected drop_clutter when inventory full with low-weight stone, got %+v", g4)
	}
}
