package tools

import (
	"testing"

	"github.com/minorcell/moo-mc/agent/internal/proto"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

func TestParseContainerSlots(t *testing.T) {
	raw := `313, 66, -470 has the following block data: [{Slot: 0b, count: 64, id: "minecraft:cobblestone"}, {Slot: 5b, components: {"minecraft:enchantments": {levels: {"minecraft:efficiency": 5}}}, count: 1, id: "minecraft:netherite_pickaxe"}]`
	slots := parseContainerSlots(raw)
	if len(slots) != 2 {
		t.Fatalf("expected 2 slots, got %d", len(slots))
	}
	if slots[0].Slot != 0 || slots[0].Name != "cobblestone" || slots[0].Count != 64 || slots[0].HasComps {
		t.Fatalf("unexpected slot 0: %+v", slots[0])
	}
	if slots[1].Slot != 5 || slots[1].Name != "netherite_pickaxe" || slots[1].Count != 1 || !slots[1].HasComps {
		t.Fatalf("unexpected slot 1: %+v", slots[1])
	}
	total, items := summarizeSlots(slots)
	if total != 65 || items["cobblestone"] != 64 || items["netherite_pickaxe"] != 1 {
		t.Fatalf("unexpected summary: total=%d items=%v", total, items)
	}
}

func TestParseFurnaceSNBT(t *testing.T) {
	raw := `[{Slot: 0b, count: 12, id: "minecraft:raw_iron"}, {Slot: 1b, count: 8, id: "minecraft:coal"}, {Slot: 2b, count: 4, id: "minecraft:iron_ingot"}]`
	in, fuel, out := parseFurnaceSNBT(raw)
	if in != "raw_ironx12" || fuel != "coalx8" || out != "iron_ingotx4" {
		t.Fatalf("unexpected furnace parse: in=%v fuel=%v out=%v", in, fuel, out)
	}
}

func TestParseVillagerTrades(t *testing.T) {
	raw := `Villager has the following entity data: [{buy: {count: 20, id: "minecraft:wheat"}, maxUses: 16, sell: {count: 1, id: "minecraft:emerald"}, uses: 2}, {buy: {count: 1, id: "minecraft:emerald"}, buyB: {count: 1, id: "minecraft:book"}, maxUses: 12, sell: {count: 1, id: "minecraft:enchanted_book"}, uses: 0}]`
	trades := parseVillagerTrades(raw)
	if len(trades) != 2 {
		t.Fatalf("expected 2 trades, got %d", len(trades))
	}
	if trades[0].BuyItem != "wheat" || trades[0].BuyCount != 20 || trades[0].SellItem != "emerald" || trades[0].Uses != 2 || trades[0].MaxUses != 16 {
		t.Fatalf("unexpected trade 0: %+v", trades[0])
	}
	if trades[1].BuyItem != "emerald" || trades[1].BuyBItem != "book" || trades[1].SellItem != "enchanted_book" {
		t.Fatalf("unexpected trade 1: %+v", trades[1])
	}
}

func TestResolveCraftPlan(t *testing.T) {
	inv := map[string]int{"oak_planks": 3, "spruce_planks": 5, "iron_ingot": 4, "stick": 2}
	recs := findMatchingRecipes("chest")
	if len(recs) == 0 {
		t.Fatal("expected chest recipe")
	}
	plan, errMsg := resolveCraftPlan(inv, recs[0], 1)
	if errMsg != "" {
		t.Fatalf("unexpected error: %s", errMsg)
	}
	if plan["oak_planks"]+plan["spruce_planks"] != 8 {
		t.Fatalf("expected 8 planks consumed, got %v", plan)
	}

	pickRecs := findMatchingRecipes("iron_pickaxe")
	plan, errMsg = resolveCraftPlan(inv, pickRecs[0], 1)
	if errMsg != "" || plan["iron_ingot"] != 3 || plan["stick"] != 2 {
		t.Fatalf("unexpected iron_pickaxe plan: %v err=%s", plan, errMsg)
	}
}

func TestPlayerInvSlotName(t *testing.T) {
	cases := map[int]string{
		5:  "armor.head",
		6:  "armor.chest",
		7:  "armor.legs",
		8:  "armor.feet",
		9:  "inventory.0",
		35: "inventory.26",
		36: "hotbar.0",
		44: "hotbar.8",
		45: "weapon.offhand",
	}
	for idx, want := range cases {
		if got := playerInvSlotName(idx); got != want {
			t.Errorf("playerInvSlotName(%d) = %q, want %q", idx, got, want)
		}
	}
}

func TestReturnRunGuardBypassBlocked(t *testing.T) {
	if ok, _ := ValidateAdminCommand("return run stop"); ok {
		t.Fatal("expected 'return run stop' to be blocked")
	}
	if ok, _ := ValidateAdminCommand("execute as @a run return run op someone"); ok {
		t.Fatal("expected nested 'execute ... return run op' to be blocked")
	}
}

func TestNestedShulkerSNBTAndTradeComponents(t *testing.T) {
	raw := `[{Slot: 3b, components: {"minecraft:container": [{item: {count: 64, id: "minecraft:diamond"}, slot: 0}]}, count: 1, id: "minecraft:shulker_box"}]`
	slots := parseContainerSlots(raw)
	if len(slots) != 1 || slots[0].Name != "shulker_box" || slots[0].Count != 1 || !slots[0].HasComps {
		t.Fatalf("expected outer shulker_box, got %+v", slots)
	}

	spec := snbtComponentsToGiveSpec(`{"minecraft:stored_enchantments": {levels: {"minecraft:mending": 1}}}`)
	want := `[minecraft:stored_enchantments={levels: {"minecraft:mending": 1}}]`
	if spec != want {
		t.Fatalf("snbtComponentsToGiveSpec = %q, want %q", spec, want)
	}
}

func TestArmorSlotCompatibility(t *testing.T) {
	if !isValidForArmorSlot("elytra", "torso") || !isValidForArmorSlot("netherite_helmet", "head") {
		t.Fatal("expected valid armor items to pass")
	}
	if isValidForArmorSlot("dirt", "head") || isValidForArmorSlot("diamond_sword", "torso") {
		t.Fatal("expected non-armor items to be rejected for armor slots")
	}
}

func TestNumArgParsesStringsAndNumbers(t *testing.T) {
	args := map[string]any{
		"x":    float64(307),
		"z":    "-464",
		"y":    " 66.5 ",
		"bad":  "not_a_number",
		"null": nil,
	}
	if got := numArg(args, "x", 0); got != 307 {
		t.Fatalf("x: got %v, want 307", got)
	}
	if got := numArg(args, "z", 0); got != -464 {
		t.Fatalf("z: got %v, want -464", got)
	}
	if got := numArg(args, "y", 0); got != 66.5 {
		t.Fatalf("y: got %v, want 66.5", got)
	}
	if got := numArg(args, "bad", 42); got != 42 {
		t.Fatalf("bad: got %v, want fallback 42", got)
	}
	if got := numArg(args, "null", 9); got != 9 {
		t.Fatalf("null: got %v, want fallback 9", got)
	}
}

func TestObserveSpatialModesAndValidation(t *testing.T) {
	w := world.New()
	key := world.ChunkKey{X: 0, Z: 0}
	secs := make([]*world.Section, world.OverworldSections)
	for i := range secs {
		secs[i] = &world.Section{}
	}
	ch := &world.Chunk{X: 0, Z: 0, MinY: world.OverworldMinY, Sections: secs}
	w.Chunks[key] = ch
	w.X, w.Y, w.Z = 2.5, 66.0, 4.5

	var glassState, oakState int32
	for st, bi := range proto.BlockStateToBlock {
		switch proto.BlockNames[bi] {
		case "glass_pane":
			if glassState == 0 {
				glassState = int32(st)
			}
		case "oak_planks":
			if oakState == 0 {
				oakState = int32(st)
			}
		}
	}
	// Floor + glass_pane strip + oak_planks
	for x := 0; x <= 6; x++ {
		for z := 0; z <= 6; z++ {
			ch.SetBlockState(x, 65, z, oakState)
		}
	}
	ch.SetBlockState(2, 66, 2, glassState)
	ch.SetBlockState(3, 66, 2, glassState)
	ch.SetBlockState(4, 66, 2, oakState)

	tb := &Toolbox{World: w}

	// 1. match mode finds both glass_pane blocks
	mr := tb.ObserveDispatch(map[string]any{
		"mode":   "match",
		"box":    []any{float64(0), float64(66), float64(0), float64(6), float64(66), float64(6)},
		"volume": "glass",
	})
	if mr["ok"] != true || mr["total"] != 2 {
		t.Fatalf("match glass failed: %+v", mr)
	}

	// 2. read mode returns lossless boxes + compact air_boxes for negative space
	rr := tb.ObserveDispatch(map[string]any{
		"mode": "read",
		"box":  []any{float64(1), float64(66), float64(1), float64(5), float64(66), float64(3)},
		"repr": "boxes",
	})
	if rr["ok"] != true {
		t.Fatalf("read boxes failed: %+v", rr)
	}
	if airBoxes, ok := rr["air_boxes"].([][6]int); !ok || len(airBoxes) == 0 {
		t.Fatalf("expected non-empty air_boxes in read(repr=boxes), got: %+v", rr["air_boxes"])
	}

	// 2b. read mode without box/pos/ref defaults to compact local window around self
	hfRes := tb.ObserveDispatch(map[string]any{
		"mode": "read",
		"repr": "heightfield",
	})
	if hfRes["ok"] != true || hfRes["ref"] != "self" {
		t.Fatalf("read default self heightfield failed: %+v", hfRes)
	}

	// 3. legacy z2 param is rejected with invalid_params (no silent fallback)
	bad := tb.ObserveDispatch(map[string]any{"x": float64(2), "y": float64(66), "z": float64(2), "z2": float64(5)})
	if bad["ok"] != false || bad["reason"] != "invalid_params" {
		t.Fatalf("expected invalid_params for legacy z2, got %+v", bad)
	}
}

func TestEntityRefResolution(t *testing.T) {
	w := world.New()
	w.EntityID = 1
	w.X, w.Y, w.Z = 10, 70, 10
	w.Entities[79288] = &world.Entity{ID: 79288, TypeName: "zombie", X: 11, Y: 70, Z: 10}
	tb := &Toolbox{World: w}

	if e := tb.findEntityByName("entity:79288", 18); e == nil || e.ID != 79288 {
		t.Fatalf("findEntityByName(entity:79288) failed: %+v", e)
	}
	if e := tb.findNearestHostile(18, "entity:79288"); e == nil || e.ID != 79288 {
		t.Fatalf("findNearestHostile(entity:79288) failed: %+v", e)
	}
	if e := tb.findRangedTarget(64, "entity:79288"); e == nil || e.ID != 79288 {
		t.Fatalf("findRangedTarget(entity:79288) failed: %+v", e)
	}
}

func TestBatchParsersAndAmbientEnv(t *testing.T) {
	items := parseBatchItems(map[string]any{
		"items": []any{
			"minecraft:dirt",
			map[string]any{"item": "iron_ore", "count": float64(16), "slot": "input"},
			map[string]any{"name": "coal", "slot": "fuel"},
		},
	})
	if len(items) != 3 || items[0].Item != "dirt" || items[1].Item != "iron_ore" || items[1].Count != 16 || items[1].Slot != "input" || items[2].Item != "coal" {
		t.Fatalf("unexpected parseBatchItems: %+v", items)
	}

	positions := parseBatchPositions(map[string]any{
		"positions": []any{
			[]any{float64(10), float64(70), float64(20)},
			map[string]any{"x": float64(11), "y": float64(70), "z": float64(20)},
		},
	})
	if len(positions) != 2 || positions[0] != [3]int{10, 70, 20} || positions[1] != [3]int{11, 70, 20} {
		t.Fatalf("unexpected parseBatchPositions: %+v", positions)
	}

	if inferDefaultEquipSlot("iron_chestplate") != "torso" || inferDefaultEquipSlot("shield") != "off-hand" || inferDefaultEquipSlot("diamond_sword") != "hand" {
		t.Fatalf("unexpected inferDefaultEquipSlot results")
	}

	w := world.New()
	w.X, w.Y, w.Z = 380.4, 70.0, 455.8
	w.DayTime = 14000
	w.Health = 18
	w.Food = 16
	w.RainLevel = 0.8
	tb := &Toolbox{World: w}
	env := tb.ambientEnv()
	if env["hp"] != 18 || env["food"] != int32(16) || env["weather"] != "rain" {
		t.Fatalf("unexpected ambientEnv: %+v", env)
	}
	if pos, ok := env["pos"].([3]int); !ok || pos != [3]int{380, 70, 455} {
		t.Fatalf("unexpected env pos: %+v", env["pos"])
	}
	if ts, _ := env["time"].(string); ts == "" {
		t.Fatalf("expected non-empty time in ambientEnv: %+v", env)
	}

	// Low durability warning (<15% left)
	w.Inv[36] = world.Slot{Name: "iron_pickaxe", Count: 1, Damage: 230} // max 250 -> 20/250 = 8%
	envLow := tb.ambientEnv()
	if ld, ok := envLow["lowDur"].([]string); !ok || len(ld) != 1 {
		t.Fatalf("expected lowDur warning for iron_pickaxe(20/250), got: %+v", envLow["lowDur"])
	}

	// Food priority: cooked_mutton & bread must outrank raw mutton/chicken
	w.Inv[9] = world.Slot{Name: "mutton", Count: 4}
	w.Inv[10] = world.Slot{Name: "chicken", Count: 4}
	w.Inv[11] = world.Slot{Name: "bread", Count: 2}
	if best := tb.bestFoodName(); best != "bread" {
		t.Fatalf("expected bread over raw meat, got %q", best)
	}
	w.Inv[12] = world.Slot{Name: "cooked_mutton", Count: 1}
	if best := tb.bestFoodName(); best != "cooked_mutton" {
		t.Fatalf("expected cooked_mutton over bread, got %q", best)
	}
}
