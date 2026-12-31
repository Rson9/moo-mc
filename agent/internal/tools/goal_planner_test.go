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
	g1 := SelectBestCruiseGoal("overworld", "survival", 10, motion.BlockPos{X: 0, Y: 40, Z: 0}, true, 35, 6, true, true, true, true, 8, map[string]int{}, false)
	if g1.Kind != "eat" {
		t.Fatalf("expected eat when hungry, got %+v", g1)
	}

	// Underground Overworld escapes to surface before gathering
	g2 := SelectBestCruiseGoal("overworld", "survival", 20, motion.BlockPos{X: 0, Y: 40, Z: 0}, true, 12, 50, false, false, false, false, 16, map[string]int{"iron_pickaxe": 1}, false)
	if g2.Kind != "escape_surface" {
		t.Fatalf("expected escape_surface when underground, got %+v", g2)
	}

	// Missing pickaxe with raw logs+cobble triggers proactive craft_tool
	g3 := SelectBestCruiseGoal("overworld", "survival", 20, motion.BlockPos{X: 0, Y: 68, Z: 0}, false, 12, 50, false, false, false, false, 16, map[string]int{"oak_log": 3, "cobblestone": 6}, false)
	if g3.Kind != "craft_tool" {
		t.Fatalf("expected craft_tool when pickaxe missing but craftable, got %+v", g3)
	}

	// Full inventory with 3rd+ stone stack (weight 6) and no chest triggers drop_clutter
	g4 := SelectBestCruiseGoal("the_nether", "survival", 20, motion.BlockPos{X: 0, Y: 80, Z: 0}, false, 35, 6, false, false, false, false, 16, map[string]int{"iron_pickaxe": 1}, false)
	if g4.Kind != "drop_clutter" {
		t.Fatalf("expected drop_clutter when inventory full with low-weight stone, got %+v", g4)
	}
}

func TestPlanOptimalToolPathFullScratchAndSmelt(t *testing.T) {
	// Scenario A: Empty pockets, wants to mine iron_ore, nearby wood & stone exist!
	// Optimal path must gather logs -> craft wooden_pickaxe -> gather stone -> craft stone_pickaxe!
	planA := PlanOptimalToolPath(
		map[string]int{},
		WorldSupply{NearWoodDist: 6.0, NearStoneDist: 5.0},
		"iron_ore",
		4,
	)
	if !planA.Reachable || planA.TargetTool != "stone_pickaxe" {
		t.Fatalf("expected full scratch path to stone_pickaxe for iron_ore, got %+v", planA)
	}
	hasLogGather, hasStoneGather := false, false
	for _, st := range planA.Steps {
		if st.Kind == "gather" && st.Item == "log" {
			hasLogGather = true
		}
		if st.Kind == "gather" && st.Item == "stone" {
			hasStoneGather = true
		}
	}
	if !hasLogGather || !hasStoneGather {
		t.Fatalf("expected gather log + gather stone in scratch path, got %+v", planA.Steps)
	}

	// Scenario B: Has stone_pickaxe + raw_iron + coal + cobblestone, wants to mine diamond_ore -> smelt raw_iron -> iron_pickaxe!
	planB := PlanOptimalToolPath(
		map[string]int{
			"stone_pickaxe":  1,
			"raw_iron":       4,
			"coal":           3,
			"cobblestone":    12,
			"stick":          4,
			"crafting_table": 1,
		},
		WorldSupply{},
		"diamond_ore",
		3,
	)
	if !planB.Reachable || planB.TargetTool != "iron_pickaxe" {
		t.Fatalf("expected smelt+craft path to iron_pickaxe for diamond_ore, got %+v", planB)
	}
	hasSmelt := false
	for _, st := range planB.Steps {
		if st.Kind == "smelt" && st.Item == "raw_iron" {
			hasSmelt = true
		}
	}
	if !hasSmelt {
		t.Fatalf("expected smelt step in diamond_ore optimal path, got %+v", planB.Steps)
	}
}

func TestNetherGoldArmorAndBlastproofCobbleContextWeights(t *testing.T) {
	var inv [46]world.Slot
	inv[9] = world.Slot{Name: "golden_boots", Count: 1}
	inv[10] = world.Slot{Name: "cobblestone", Count: 64}
	inv[11] = world.Slot{Name: "cobblestone", Count: 64}

	// Overworld: golden_boots is weak spare armor (18), 2nd cobble is surplus (24)
	ow := ScoreInventorySlotsWithContext(inv, "overworld", "")
	owMap := map[int]SlotUtility{}
	for _, u := range ow {
		owMap[u.SlotIdx] = u
	}
	if owMap[9].Weight >= 30 || owMap[11].Weight >= 35 {
		t.Fatalf("expected low Overworld weights for spare gold boots/2nd cobble, got boots=%.1f cobble2=%.1f", owMap[9].Weight, owMap[11].Weight)
	}

	// Nether (not wearing gold): golden_boots jumps to 95 (Piglin disguise!), 2nd cobble jumps to 58 (blastproof bridge!)
	ne := ScoreInventorySlotsWithContext(inv, "the_nether", "bridge")
	neMap := map[int]SlotUtility{}
	for _, u := range ne {
		neMap[u.SlotIdx] = u
	}
	if neMap[9].Weight < 90 {
		t.Fatalf("expected Nether gold boots weight >= 90, got %.1f", neMap[9].Weight)
	}
	if neMap[11].Weight < 50 {
		t.Fatalf("expected Nether 2nd cobblestone weight >= 50, got %.1f", neMap[11].Weight)
	}
}

func TestLoadTrainedMOOWWeightsAndInference(t *testing.T) {
	b, err := LoadNeuralPolicyFile("../../../ml/policy_weights.bin")
	if err != nil {
		t.Fatalf("failed to load trained MOOW policy_weights.bin: %v", err)
	}
	SetNeuralPolicyForTest(b)
	defer SetNeuralPolicyForTest(nil)

	// Verify InvNet in Go reproduces cobblestone marginal curve + Nether gold armor boost!
	var inv [46]world.Slot
	inv[9] = world.Slot{Name: "golden_boots", Count: 1}
	inv[10] = world.Slot{Name: "cobblestone", Count: 64}
	inv[11] = world.Slot{Name: "cobblestone", Count: 64}
	inv[12] = world.Slot{Name: "cobblestone", Count: 64}

	ow := ScoreInventorySlotsWithContext(inv, "overworld", "")
	owBySlot := map[int]float64{}
	for _, u := range ow {
		owBySlot[u.SlotIdx] = u.Weight
	}
	if owBySlot[10] < 65 || owBySlot[11] > 35 || owBySlot[12] > 12 {
		t.Fatalf("unexpected neural Overworld cobble weights: s1=%.1f s2=%.1f s3=%.1f", owBySlot[10], owBySlot[11], owBySlot[12])
	}

	// Verify GoalNet inference returns a valid probability distribution summing to 1.0
	var obs [nnGoalObsDim]float32
	obs[0] = 0.5  // hp=10
	obs[1] = 0.35 // food=7 (hungry!)
	obs[3] = 1.0  // overworld
	obs[15] = 0.8 // has food
	probs := PredictNeuralGoalScores(obs)
	if len(probs) != nnGoalNumActions {
		t.Fatalf("expected %d action probabilities, got %d", nnGoalNumActions, len(probs))
	}
	sum := 0.0
	for _, p := range probs {
		sum += p
	}
	if sum < 0.99 || sum > 1.01 {
		t.Fatalf("expected softmax sum ~1.0, got %.4f", sum)
	}
}

func TestFullChestCooldown(t *testing.T) {
	tb := &Toolbox{}
	pos := [3]int{157, 74, 241}
	other := [3]int{158, 74, 241}

	if tb.IsChestFullRecently(pos) {
		t.Fatalf("expected unmarked chest not to be full")
	}
	tb.MarkChestFull(pos)
	if !tb.IsChestFullRecently(pos) {
		t.Fatalf("expected marked chest to be reported full within cooldown")
	}
	if tb.IsChestFullRecently(other) {
		t.Fatalf("expected unrelated chest not to be marked full")
	}
}

func TestDualAxisItemValuationAndIAUSGoalWeighting(t *testing.T) {
	// 1. Dual-axis: raw diamonds in Nether have HIGH AssetValue (>=90) but LOW CarryUtility (<35) -> Store (never discard!)
	var inv [46]world.Slot
	inv[9] = world.Slot{Name: "diamond", Count: 12}
	inv[10] = world.Slot{Name: "water_bucket", Count: 1}
	inv[11] = world.Slot{Name: "iron_ingot", Count: 27}
	inv[12] = world.Slot{Name: "cobblestone", Count: 64}
	inv[13] = world.Slot{Name: "cobblestone", Count: 64}
	inv[14] = world.Slot{Name: "cobblestone", Count: 64}
	inv[15] = world.Slot{Name: "rotten_flesh", Count: 8}

	scored := ScoreInventorySlotsWithContext(inv, "the_nether", "")
	bySlot := map[int]SlotUtility{}
	for _, u := range scored {
		bySlot[u.SlotIdx] = u
	}
	if bySlot[9].AssetValue < 90 || bySlot[9].Action != SlotActionStore {
		t.Fatalf("expected Nether diamonds to be high-asset Store, got %+v", bySlot[9])
	}
	if bySlot[10].Action != SlotActionStore {
		t.Fatalf("expected Nether water_bucket to be Store, got %+v", bySlot[10])
	}
	if bySlot[11].Action != SlotActionCompress {
		t.Fatalf("expected 27 iron_ingot to be Compress, got %+v", bySlot[11])
	}
	if bySlot[14].Action != SlotActionDiscard || bySlot[15].Action != SlotActionDiscard {
		t.Fatalf("expected 3rd cobble and rotten_flesh to be Discard, got cobble3=%+v flesh=%+v", bySlot[14], bySlot[15])
	}

	// 2. Regression: Nether inventory with 102 cobble + 52 stick + crafting_table + NO pickaxe MUST pick craft_tool (94.0)!
	netherInv := map[string]int{
		"cobblestone": 102, "stick": 52, "crafting_table": 1, "cherry_log": 6, "basalt": 71,
	}
	gPick := SelectBestCruiseGoalIAUS(IAUSGoalContext{
		Dim: "the_nether", Focus: "survival", HP: 20, Food: 17,
		UsedSlots: 26, LowestSlotWeight: 6, Inv: netherInv,
	})
	if gPick.Kind != "craft_tool" || gPick.Target != "basalt" || gPick.Weight < 90 {
		t.Fatalf("expected P0.5 craft_tool for basalt when missing pickaxe, got %+v", gPick)
	}

	// 3. Full bag + no free chest + wood available + valuable surplus -> expand_storage (craft new chest instead of dropping!)
	gExpand := SelectBestCruiseGoalIAUS(IAUSGoalContext{
		Dim: "overworld", Focus: "survival", HP: 20, Food: 20,
		UsedSlots: 34, LowestSlotWeight: 18, HasNearbyChest: false,
		CanExpandStorage: true, ValuableStoreSlots: 4, TrashSlots: 1,
		Inv: map[string]int{"iron_pickaxe": 1, "oak_log": 16},
	})
	if gExpand.Kind != "expand_storage" {
		t.Fatalf("expected expand_storage when full chest & wood & valuable surplus, got %+v", gExpand)
	}

	// 4. Compress_inv beats drop_clutter when holding compressible bulk!
	gComp := SelectBestCruiseGoalIAUS(IAUSGoalContext{
		Dim: "overworld", Focus: "survival", HP: 20, Food: 20,
		UsedSlots: 33, LowestSlotWeight: 10, HasCompressible: true, TrashSlots: 2,
		Inv: map[string]int{"iron_pickaxe": 1, "iron_ingot": 36},
	})
	if gComp.Kind != "compress_inv" {
		t.Fatalf("expected compress_inv before discarding clutter, got %+v", gComp)
	}

	// 5. Failure exponential decay prevents looping on a repeatedly failing goal!
	gDecay := SelectBestCruiseGoalIAUS(IAUSGoalContext{
		Dim: "overworld", Focus: "survival", HP: 20, Food: 20,
		UsedSlots: 34, LowestSlotWeight: 18, HasNearbyChest: false,
		CanExpandStorage: true, ValuableStoreSlots: 4,
		Inv:          map[string]int{"iron_pickaxe": 1, "oak_log": 16},
		FailedCounts: map[string]int{"expand_storage": 3},
	})
	if gDecay.Kind == "expand_storage" {
		t.Fatalf("expected failure decay to suppress repeatedly failing expand_storage, got %+v", gDecay)
	}
}
