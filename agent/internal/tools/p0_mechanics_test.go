package tools

import (
	"testing"

	"github.com/minorcell/moo-mc/agent/internal/proto"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

func TestCodegen2641TruthTables(t *testing.T) {
	// 1. Food + Consumable split: toxic foods & teleport foods MUST be rejected automatically from generated props.
	for _, bad := range []string{"rotten_flesh", "spider_eye", "pufferfish", "poisonous_potato", "chicken", "chorus_fruit"} {
		if sc := foodPriority(bad); sc != 0 {
			t.Errorf("foodPriority(%q) = %d, want 0 (from MC 26.4.1 consumable component)", bad, sc)
		}
	}
	if foodPriority("cooked_beef") <= foodPriority("bread") {
		t.Errorf("cooked_beef should outrank bread by saturation/nutrition")
	}

	// 2. Special consumables & death protection from generated ItemRuntimeProps.
	if p, ok := proto.ItemProps("milk_bucket"); !ok || !p.ClearsAllEffects {
		t.Errorf("milk_bucket should have ClearsAllEffects=true, got %+v", p)
	}
	if p, ok := proto.ItemProps("honey_bottle"); !ok || !p.CuresPoison || p.ConsumeSeconds < 1.9 {
		t.Errorf("honey_bottle should have CuresPoison=true & ConsumeSeconds=2, got %+v", p)
	}
	if p, ok := proto.ItemProps("totem_of_undying"); !ok || !p.DeathProtection {
		t.Errorf("totem_of_undying should have DeathProtection=true, got %+v", p)
	}

	// 3. Exact FuelBurnTicks from 26.4.1 cooking_fuel component + context_int_provider.
	if got := fuelBurnTicks("lava_bucket"); got != 20000 {
		t.Errorf("lava_bucket FuelBurnTicks = %d, want 20000", got)
	}
	if got := fuelBurnTicks("coal_block"); got != 16000 {
		t.Errorf("coal_block FuelBurnTicks = %d, want 16000", got)
	}
	if got := fuelBurnTicks("coal"); got != 1600 {
		t.Errorf("coal FuelBurnTicks = %d, want 1600", got)
	}
	if got := fuelBurnTicks("oak_planks"); got != 300 {
		t.Errorf("oak_planks FuelBurnTicks = %d, want 300", got)
	}
	if got := fuelBurnTicks("crimson_planks"); got != 0 {
		t.Errorf("crimson_planks FuelBurnTicks = %d, want 0 (non-flammable nether wood)", got)
	}

	// 4. Station-specific smelting recipes from 26.4.1 JAR.
	if !isVanillaSmeltableIn("blast_furnace", "raw_iron") || isVanillaSmeltableIn("blast_furnace", "beef") {
		t.Errorf("blast_furnace should accept raw_iron and reject beef")
	}
	if !isVanillaSmeltableIn("smoker", "beef") || isVanillaSmeltableIn("smoker", "raw_iron") {
		t.Errorf("smoker should accept beef and reject raw_iron")
	}
	if !isVanillaSmeltableIn("campfire", "beef") || isVanillaSmeltableIn("campfire", "cobblestone") {
		t.Errorf("campfire should accept beef and reject cobblestone")
	}
	if !isVanillaSmeltableIn("furnace", "copper_sword") || isVanillaSmeltableIn("furnace", "rotten_flesh") {
		t.Errorf("furnace should accept copper_sword (26.4.1) and reject rotten_flesh")
	}
	if isVanillaSmeltableIn("furnace", "crimson_stem") {
		t.Errorf("crimson_stem cannot smelt into charcoal (#logs_that_burn)")
	}

	// 5. Loot table Silk Touch + Piglin Barter + Villager Trades from 26.4.1 JAR.
	if fb, needs := proto.BlockNeedsSilkTouch("ender_chest"); !needs || fb != "obsidian" {
		t.Errorf("ender_chest BlockNeedsSilkTouch = (%q, %v), want (\"obsidian\", true)", fb, needs)
	}
	if fb, needs := proto.BlockNeedsSilkTouch("glass"); !needs || fb != "" {
		t.Errorf("glass BlockNeedsSilkTouch = (%q, %v), want (\"\", true)", fb, needs)
	}
	if len(proto.PiglinBarterTable) < 10 {
		t.Errorf("expected PiglinBarterTable populated, got %d entries", len(proto.PiglinBarterTable))
	}
	if len(proto.VillagerTradesByProfession("librarian")) == 0 {
		t.Errorf("expected librarian trades populated from 26.4.1 villager_trade/")
	}
}

func TestPickBridgeBlockBlastResistanceInNether(t *testing.T) {
	w := world.New()
	w.Dimension = "minecraft:the_nether"
	w.Inv[36] = world.Slot{Name: "netherrack", Count: 64}
	tb := &Toolbox{World: w}

	// Strictly refuse fragile netherrack (0.4) in the Nether — no silent fallback!
	if got := tb.pickBridgeBlock(); got != "" {
		t.Fatalf("in Nether with only netherrack expected empty (no fragile fallback), got %q", got)
	}

	w.Inv[37] = world.Slot{Name: "basalt", Count: 32}
	if got := tb.pickBridgeBlock(); got != "basalt" {
		t.Fatalf("in Nether expected blast-resistant basalt (4.2) over netherrack (0.4), got %q", got)
	}

	w.Inv[38] = world.Slot{Name: "cobblestone", Count: 16}
	if got := tb.pickBridgeBlock(); got != "cobblestone" {
		t.Fatalf("in Nether expected cobblestone (6.0) first, got %q", got)
	}
}

func TestFindPotionSlotByEffect(t *testing.T) {
	w := world.New()
	w.Inv[12] = world.Slot{Name: "potion", Count: 1, Potion: "minecraft:long_fire_resistance"}
	w.Inv[37] = world.Slot{Name: "splash_potion", Count: 1, Potion: "minecraft:water"}
	tb := &Toolbox{World: w}

	if slot := tb.findPotionSlotByEffect("potion", "fire_resistance"); slot != 12 {
		t.Fatalf("expected fire_resistance potion at slot 12, got %d", slot)
	}
	if slot := tb.findPotionSlotByEffect("splash_potion", "water"); slot != 37 {
		t.Fatalf("expected splash water bottle at slot 37, got %d", slot)
	}
	if slot := tb.findPotionSlotByEffect("splash_potion", "healing"); slot != -1 {
		t.Fatalf("expected no splash healing potion, got %d", slot)
	}
}
