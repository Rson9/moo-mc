package tools

import (
	"context"
	"testing"

	"github.com/minorcell/moo-mc/agent/internal/world"
)

func TestP1CombatDPSAndArmorFrom2641Props(t *testing.T) {
	// Copper sword & iron spear must be recognized automatically via ItemRuntimeProps!
	dpsCopper, hasMelee, _ := BestCombatWeaponDPS(map[string]int{"copper_sword": 1})
	if !hasMelee || dpsCopper <= 0 {
		t.Fatalf("expected copper_sword DPS > 0, got dps=%v hasMelee=%v", dpsCopper, hasMelee)
	}
	dpsIron, _, _ := BestCombatWeaponDPS(map[string]int{"iron_sword": 1})
	if dpsIron <= dpsCopper {
		t.Fatalf("expected iron_sword DPS (%v) > copper_sword DPS (%v)", dpsIron, dpsCopper)
	}

	// Copper armor vs Iron vs Diamond + Protection IV EPF via exact vanilla toughness+EPF formula.
	var invCopper, invDiamond, invDiamondProt [46]world.Slot
	invCopper[5] = world.Slot{Name: "copper_helmet", Count: 1}
	invCopper[6] = world.Slot{Name: "copper_chestplate", Count: 1}
	invCopper[7] = world.Slot{Name: "copper_leggings", Count: 1}
	invCopper[8] = world.Slot{Name: "copper_boots", Count: 1}

	invDiamond[5] = world.Slot{Name: "diamond_helmet", Count: 1}
	invDiamond[6] = world.Slot{Name: "diamond_chestplate", Count: 1}
	invDiamond[7] = world.Slot{Name: "diamond_leggings", Count: 1}
	invDiamond[8] = world.Slot{Name: "diamond_boots", Count: 1}

	invDiamondProt = invDiamond
	for _, i := range []int{5, 6, 7, 8} {
		invDiamondProt[i].Enchants = map[string]int{"protection": 4}
	}

	rCop := ArmorDamageReduction(invCopper)
	rDia := ArmorDamageReduction(invDiamond)
	rDiaP := ArmorDamageReduction(invDiamondProt)
	if rCop <= 0.15 || rDia <= rCop || rDiaP <= rDia {
		t.Fatalf("expected 0.15 < copper(%v) < diamond(%v) < diamond+Prot4(%v)", rCop, rDia, rDiaP)
	}
}

func TestP1GoalEvaluatorBundleAndCopperROI(t *testing.T) {
	w := world.New()
	w.Health = 20
	w.Food = 20
	w.Dimension = "minecraft:overworld"
	w.Inv[36] = world.Slot{Name: "string", Count: 2}
	w.Inv[37] = world.Slot{Name: "leather", Count: 2}
	w.Inv[38] = world.Slot{Name: "copper_ingot", Count: 12}
	tb := &Toolbox{World: w}

	wm := SemanticWorldModel{
		Dim:     "overworld",
		Food:    FoodEconomyModel{Status: "healthy"},
		Storage: StorageHealthModel{InvUsed: 29},
		Gear:    GearReadinessModel{ArmorPieces: 0, PickaxeTier: "stone"},
	}
	opts := tb.EvaluateGoalOptions(wm)
	hasBundleOpt := false
	hasCopperOpt := false
	for _, o := range opts {
		if o.Method == "craft_bundle" {
			hasBundleOpt = true
		}
		if o.Method == "craft_copper_gear" {
			hasCopperOpt = true
		}
	}
	if !hasBundleOpt {
		t.Errorf("expected craft_bundle option when invUsed>=26 with string+leather, got %+v", opts)
	}
	if !hasCopperOpt {
		t.Errorf("expected craft_copper_gear option when armor<3 with copper_ingot>=4, got %+v", opts)
	}
}

func TestP1LivestockConservationGuardrail(t *testing.T) {
	w := world.New()
	w.Y = 64
	w.Food = 14
	w.Inv[36] = world.Slot{Name: "bread", Count: 3}
	w.Entities[1] = &world.Entity{ID: 1, TypeName: "cow", X: 3, Y: 64, Z: 0}
	w.Entities[2] = &world.Entity{ID: 2, TypeName: "cow", X: 4, Y: 64, Z: 0}
	tb := &Toolbox{World: w}

	// Only 2 cows nearby and not starving -> preserve the breeding pair!
	if _, _, ok := tb.findNearestFoodAnimal(24); ok {
		t.Fatal("expected livestock guard to preserve <=2 cows when not starving")
	}

	// Add a 3rd cow -> sustainable surplus, hunting allowed!
	w.Entities[3] = &world.Entity{ID: 3, TypeName: "cow", X: 5, Y: 64, Z: 0}
	if name, _, ok := tb.findNearestFoodAnimal(24); !ok || name != "cow" {
		t.Fatalf("expected surplus 3rd cow to be huntable, got name=%q ok=%v", name, ok)
	}

	// Starving emergency (food<=6, 0 edible) with only 2 cows -> emergency hunting allowed!
	delete(w.Entities, 3)
	w.Food = 5
	w.Inv[36] = world.Slot{}
	if name, _, ok := tb.findNearestFoodAnimal(24); !ok || name != "cow" {
		t.Fatalf("expected starving emergency to bypass livestock conservation, got name=%q ok=%v", name, ok)
	}
}

func TestP1TemplatePreservationGuard(t *testing.T) {
	w := world.New()
	w.Inv[36] = world.Slot{Name: "netherite_upgrade_smithing_template", Count: 1}
	w.Inv[37] = world.Slot{Name: "diamond_chestplate", Count: 1}
	w.Inv[38] = world.Slot{Name: "netherite_ingot", Count: 1}
	tb := &Toolbox{World: w}

	res := tb.useSmith(context.Background(), map[string]any{
		"item":        "diamond_chestplate",
		"second_item": "netherite_ingot",
	})
	if res["ok"] != false || res["reason"] != "last_template_guard" {
		t.Fatalf("expected last_template_guard when only 1 netherite template left, got %+v", res)
	}
}

func TestP1CreakingInvincibleGuard(t *testing.T) {
	w := world.New()
	w.Y = 64
	w.Health = 20
	w.Entities[77] = &world.Entity{ID: 77, TypeName: "creaking", X: 4, Y: 64, Z: 4}
	tb := &Toolbox{World: w}

	res := tb.useAttack(context.Background(), map[string]any{"target": "creaking"})
	if res["ok"] != false || res["reason"] != "creaking_invincible" {
		t.Fatalf("expected creaking_invincible rejection, got %+v", res)
	}
}

func TestP1PiglinWatchingGuard(t *testing.T) {
	w := world.New()
	w.Dimension = "minecraft:the_nether"
	w.Entities[55] = &world.Entity{ID: 55, TypeName: "piglin", X: 6, Y: 64, Z: 0}
	tb := &Toolbox{World: w}

	if watching, _ := tb.isPiglinWatching(0, 64, 0); !watching {
		t.Fatal("expected Piglin 6m away in Nether with clear LOS to trigger isPiglinWatching")
	}
	w.Dimension = "minecraft:overworld"
	if watching, _ := tb.isPiglinWatching(0, 64, 0); watching {
		t.Fatal("isPiglinWatching should only trigger in the_nether")
	}
}
