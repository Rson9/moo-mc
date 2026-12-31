package proto

import (
	"reflect"
	"testing"
)

func TestStatePropsTableCoverage(t *testing.T) {
	if got, want := len(blockStateCombo), MaxBlockStateID+1; got != want {
		t.Fatalf("len(blockStateCombo) = %d, want %d", got, want)
	}
	if len(statePropKeys) < 90 {
		t.Fatalf("expected all 94 official MC 26.4.1 block-state properties exported, got only %d", len(statePropKeys))
	}

	// Out-of-range IDs must be safe and return zero values / nil map.
	for _, id := range []int32{-1, MaxBlockStateID + 1, 999999} {
		if HasStateOpen(id) || IsStateOpen(id) || IsStatePowered(id) || IsStateLit(id) ||
			IsStateWaterlogged(id) || IsStateOccupied(id) || IsStateDoubleSlab(id) {
			t.Fatalf("out-of-range state %d returned true for boolean helper", id)
		}
		if StateFacing(id) != "" || StateHalf(id) != "" || StatePart(id) != "" ||
			StateSlabType(id) != "" || StateChestType(id) != "" {
			t.Fatalf("out-of-range state %d returned non-empty string helper", id)
		}
		if m := StatePropsMap(id); m != nil {
			t.Fatalf("out-of-range state %d StatePropsMap = %v, want nil", id, m)
		}
	}
}

func TestStatePropsRealMC2641States(t *testing.T) {
	t.Run("birch_door open vs closed", func(t *testing.T) {
		const (
			openLowerNorth   int32 = 16869 // facing=north, half=lower, open=true, powered=false
			closedLowerNorth int32 = 16871 // facing=north, half=lower, open=false, powered=false
			closedUpperEastP int32 = 16914 // facing=east, half=upper, open=false, powered=true
		)
		if got := BlockNameByState(openLowerNorth); got != "birch_door" {
			t.Fatalf("state %d block = %q, want birch_door", openLowerNorth, got)
		}
		if !HasStateOpen(openLowerNorth) || !IsStateOpen(openLowerNorth) {
			t.Fatalf("open birch_door: HasStateOpen=%v IsStateOpen=%v", HasStateOpen(openLowerNorth), IsStateOpen(openLowerNorth))
		}
		if !HasStateOpen(closedLowerNorth) || IsStateOpen(closedLowerNorth) {
			t.Fatalf("closed birch_door: HasStateOpen=%v IsStateOpen=%v", HasStateOpen(closedLowerNorth), IsStateOpen(closedLowerNorth))
		}
		if StateFacing(openLowerNorth) != "north" || StateHalf(openLowerNorth) != "lower" {
			t.Fatalf("open birch_door: facing=%q half=%q", StateFacing(openLowerNorth), StateHalf(openLowerNorth))
		}
		if !IsStatePowered(closedUpperEastP) || StateFacing(closedUpperEastP) != "east" || StateHalf(closedUpperEastP) != "upper" {
			t.Fatalf("powered upper birch_door mismatch: powered=%v facing=%q half=%q",
				IsStatePowered(closedUpperEastP), StateFacing(closedUpperEastP), StateHalf(closedUpperEastP))
		}

		wantOpen := map[string]any{
			"open":    true,
			"powered": false,
			"facing":  "north",
			"half":    "lower",
			"hinge":   "left",
		}
		if got := StatePropsMap(openLowerNorth); !reflect.DeepEqual(got, wantOpen) {
			t.Fatalf("StatePropsMap(open birch_door) = %#v, want %#v", got, wantOpen)
		}
		wantClosed := map[string]any{
			"open":    false,
			"powered": false,
			"facing":  "north",
			"half":    "lower",
			"hinge":   "left",
		}
		if got := StatePropsMap(closedLowerNorth); !reflect.DeepEqual(got, wantClosed) {
			t.Fatalf("StatePropsMap(closed birch_door) = %#v, want %#v", got, wantClosed)
		}
	})

	t.Run("oak_fence_gate open vs closed", func(t *testing.T) {
		const (
			openSouth   int32 = 10806 // facing=south, open=true, powered=false
			closedSouth int32 = 10808 // facing=south, open=false, powered=false
		)
		if got := BlockNameByState(openSouth); got != "oak_fence_gate" {
			t.Fatalf("state %d block = %q, want oak_fence_gate", openSouth, got)
		}
		if !HasStateOpen(openSouth) || !IsStateOpen(openSouth) || StateFacing(openSouth) != "south" {
			t.Fatalf("open oak_fence_gate mismatch")
		}
		if !HasStateOpen(closedSouth) || IsStateOpen(closedSouth) || StateFacing(closedSouth) != "south" {
			t.Fatalf("closed oak_fence_gate mismatch")
		}
	})

	t.Run("oak_slab top/bottom/double", func(t *testing.T) {
		const (
			topDry    int32 = 16003 // type=top, waterlogged=false
			bottomWet int32 = 16004 // type=bottom, waterlogged=true
			doubleDry int32 = 16007 // type=double, waterlogged=false
		)
		if got := BlockNameByState(topDry); got != "oak_slab" {
			t.Fatalf("state %d block = %q, want oak_slab", topDry, got)
		}
		if HasStateOpen(topDry) {
			t.Fatalf("oak_slab should not have open property")
		}
		if StateSlabType(topDry) != "top" || IsStateDoubleSlab(topDry) || IsStateWaterlogged(topDry) {
			t.Fatalf("top oak_slab mismatch")
		}
		if StateSlabType(bottomWet) != "bottom" || IsStateDoubleSlab(bottomWet) || !IsStateWaterlogged(bottomWet) {
			t.Fatalf("bottom waterlogged oak_slab mismatch")
		}
		if StateSlabType(doubleDry) != "double" || !IsStateDoubleSlab(doubleDry) || IsStateWaterlogged(doubleDry) {
			t.Fatalf("double oak_slab mismatch")
		}
		wantDouble := map[string]any{
			"type":        "double",
			"waterlogged": false,
		}
		if got := StatePropsMap(doubleDry); !reflect.DeepEqual(got, wantDouble) {
			t.Fatalf("StatePropsMap(double oak_slab) = %#v, want %#v", got, wantDouble)
		}
	})

	t.Run("furnace lit vs unlit", func(t *testing.T) {
		const (
			litNorth   int32 = 6883 // facing=north, lit=true
			unlitNorth int32 = 6884 // facing=north, lit=false
		)
		if got := BlockNameByState(litNorth); got != "furnace" {
			t.Fatalf("state %d block = %q, want furnace", litNorth, got)
		}
		if !IsStateLit(litNorth) || StateFacing(litNorth) != "north" {
			t.Fatalf("lit furnace mismatch")
		}
		if IsStateLit(unlitNorth) || StateFacing(unlitNorth) != "north" {
			t.Fatalf("unlit furnace mismatch")
		}
		wantLit := map[string]any{"lit": true, "facing": "north"}
		if got := StatePropsMap(litNorth); !reflect.DeepEqual(got, wantLit) {
			t.Fatalf("StatePropsMap(lit furnace) = %#v, want %#v", got, wantLit)
		}
		wantUnlit := map[string]any{"lit": false, "facing": "north"}
		if got := StatePropsMap(unlitNorth); !reflect.DeepEqual(got, wantUnlit) {
			t.Fatalf("StatePropsMap(unlit furnace) = %#v, want %#v", got, wantUnlit)
		}
	})

	t.Run("chest single/left/right", func(t *testing.T) {
		const (
			singleWestDry int32 = 5556 // facing=west, type=single, waterlogged=false
			leftWestDry   int32 = 5558 // facing=west, type=left, waterlogged=false
			rightWestWet  int32 = 5559 // facing=west, type=right, waterlogged=true
		)
		if got := BlockNameByState(singleWestDry); got != "chest" {
			t.Fatalf("state %d block = %q, want chest", singleWestDry, got)
		}
		if StateChestType(singleWestDry) != "single" || StateFacing(singleWestDry) != "west" || IsStateWaterlogged(singleWestDry) {
			t.Fatalf("single chest mismatch")
		}
		if StateChestType(leftWestDry) != "left" || StateSlabType(leftWestDry) != "" {
			t.Fatalf("left chest mismatch")
		}
		if StateChestType(rightWestWet) != "right" || !IsStateWaterlogged(rightWestWet) {
			t.Fatalf("right waterlogged chest mismatch")
		}
		wantRight := map[string]any{
			"type":        "right",
			"facing":      "west",
			"waterlogged": true,
		}
		if got := StatePropsMap(rightWestWet); !reflect.DeepEqual(got, wantRight) {
			t.Fatalf("StatePropsMap(right chest) = %#v, want %#v", got, wantRight)
		}
	})

	t.Run("red_bed occupied and part", func(t *testing.T) {
		const (
			headOccupied   int32 = 2254 // facing=north, occupied=true, part=head
			footUnoccupied int32 = 2257 // facing=north, occupied=false, part=foot
		)
		if !IsStateOccupied(headOccupied) || StatePart(headOccupied) != "head" {
			t.Fatalf("occupied head bed mismatch")
		}
		if IsStateOccupied(footUnoccupied) || StatePart(footUnoccupied) != "foot" {
			t.Fatalf("unoccupied foot bed mismatch")
		}
	})

	t.Run("observer facing up/down and trapdoor top/bottom", func(t *testing.T) {
		const (
			obsUpPowered  int32 = 17670 // facing=up, powered=true
			obsDownUnpow  int32 = 17673 // facing=down, powered=false
			trapTopOpen   int32 = 9200  // facing=north, half=top, open=true
			trapBotClosed int32 = 9212  // facing=north, half=bottom, open=false
		)
		if StateFacing(obsUpPowered) != "up" || !IsStatePowered(obsUpPowered) {
			t.Fatalf("observer up powered mismatch")
		}
		if StateFacing(obsDownUnpow) != "down" || IsStatePowered(obsDownUnpow) {
			t.Fatalf("observer down unpowered mismatch")
		}
		if StateHalf(trapTopOpen) != "top" || !IsStateOpen(trapTopOpen) || !HasStateOpen(trapTopOpen) {
			t.Fatalf("trapdoor top open mismatch")
		}
		if StateHalf(trapBotClosed) != "bottom" || IsStateOpen(trapBotClosed) || !HasStateOpen(trapBotClosed) {
			t.Fatalf("trapdoor bottom closed mismatch")
		}
	})

	t.Run("wheat crop age in StatePropsMap", func(t *testing.T) {
		const (
			wheatMature   int32 = 6874 // age=7
			wheatImmature int32 = 6870 // age=3
		)
		wantMature := map[string]any{"age": 7, "mature": true}
		if got := StatePropsMap(wheatMature); !reflect.DeepEqual(got, wantMature) {
			t.Fatalf("StatePropsMap(mature wheat) = %#v, want %#v", got, wantMature)
		}
		wantImmature := map[string]any{"age": 3}
		if got := StatePropsMap(wheatImmature); !reflect.DeepEqual(got, wantImmature) {
			t.Fatalf("StatePropsMap(immature wheat) = %#v, want %#v", got, wantImmature)
		}
	})

	t.Run("stone returns nil", func(t *testing.T) {
		const stone int32 = 1
		if got := BlockNameByState(stone); got != "stone" {
			t.Fatalf("state %d block = %q, want stone", stone, got)
		}
		if HasStateOpen(stone) || IsStateOpen(stone) || IsStatePowered(stone) || IsStateLit(stone) ||
			IsStateWaterlogged(stone) || IsStateOccupied(stone) || IsStateDoubleSlab(stone) {
			t.Fatalf("stone returned true for a boolean state helper")
		}
		if StateFacing(stone) != "" || StateHalf(stone) != "" || StatePart(stone) != "" ||
			StateSlabType(stone) != "" || StateChestType(stone) != "" {
			t.Fatalf("stone returned non-empty string for an enum state helper")
		}
		if got := StatePropsMap(stone); got != nil {
			t.Fatalf("StatePropsMap(stone) = %#v, want nil", got)
		}
	})

	t.Run("water and lava source vs flowing level", func(t *testing.T) {
		const (
			waterSource  int32 = 89  // water[level=0]
			waterFlowing int32 = 90  // water[level=1]
			waterFalling int32 = 97  // water[level=8]
			lavaSource   int32 = 105 // lava[level=0]
			lavaFlowing  int32 = 108 // lava[level=3]
		)
		if !IsWaterSource(waterSource) || !IsFluidSource(waterSource) || IsLavaSource(waterSource) {
			t.Fatalf("water[level=0] must be a water/fluid source")
		}
		if IsWaterSource(waterFlowing) || IsFluidSource(waterFlowing) || IsWaterSource(waterFalling) {
			t.Fatalf("flowing/falling water must NOT be a fluid source")
		}
		if !IsLavaSource(lavaSource) || !IsFluidSource(lavaSource) || IsLavaSource(lavaFlowing) {
			t.Fatalf("lava source vs flowing classification mismatch")
		}
		if lvl, ok := StateLevel(waterFlowing); !ok || lvl != 1 {
			t.Fatalf("StateLevel(water[level=1]) = (%d, %v), want (1, true)", lvl, ok)
		}
		wantSrc := map[string]any{"level": 0, "source": true}
		if got := StatePropsMap(waterSource); !reflect.DeepEqual(got, wantSrc) {
			t.Fatalf("StatePropsMap(waterSource) = %#v, want %#v", got, wantSrc)
		}
		wantFlow := map[string]any{"level": 1, "source": false}
		if got := StatePropsMap(waterFlowing); !reflect.DeepEqual(got, wantFlow) {
			t.Fatalf("StatePropsMap(waterFlowing) = %#v, want %#v", got, wantFlow)
		}
	})

	t.Run("previously discarded properties (moisture, composter level, eye, charges, repeater, hopper)", func(t *testing.T) {
		const (
			farmlandDry   int32 = 6875  // moisture=0
			farmlandWet   int32 = 6882  // moisture=7
			composterFull int32 = 25937 // level=8
		)
		if m, ok := StatePropInt(farmlandDry, "moisture"); !ok || m != 0 {
			t.Fatalf("farmland dry moisture = (%d, %v)", m, ok)
		}
		if m, ok := StatePropInt(farmlandWet, "moisture"); !ok || m != 7 {
			t.Fatalf("farmland wet moisture = (%d, %v)", m, ok)
		}
		if l, ok := StateLevel(composterFull); !ok || l != 8 {
			t.Fatalf("composter full level = (%d, %v)", l, ok)
		}
		// Spot-check dynamically across all states that eye / charges / locked / enabled exist in StatePropsMap
		found := map[string]bool{}
		for st := int32(0); st <= MaxBlockStateID; st++ {
			bn := BlockNameByState(st)
			if bn == "end_portal_frame" {
				if v, ok := StatePropBool(st, "eye"); ok && v {
					found["eye"] = true
				}
			} else if bn == "respawn_anchor" {
				if c, ok := StatePropInt(st, "charges"); ok && c == 4 {
					found["charges"] = true
				}
			} else if bn == "repeater" {
				if d, ok := StatePropInt(st, "delay"); ok && d == 4 {
					if l, lok := StatePropBool(st, "locked"); lok && l {
						found["repeater"] = true
					}
				}
			} else if bn == "hopper" {
				if en, ok := StatePropBool(st, "enabled"); ok && !en {
					found["hopper"] = true
				}
			}
		}
		for _, k := range []string{"eye", "charges", "repeater", "hopper"} {
			if !found[k] {
				t.Fatalf("missing exported official property %q across all MC 26.4.1 states", k)
			}
		}
	})

	t.Run("all official item components and JAR tags", func(t *testing.T) {
		if !ItemHasComponent("shield", "blocks_attacks") || ItemHasComponent("diamond_sword", "blocks_attacks") {
			t.Fatalf("ItemHasComponent blocks_attacks mismatch")
		}
		if !ItemHasComponent("iron_hoe", "block_transformer") || !ItemHasComponent("wheat_seeds", "compostable") {
			t.Fatalf("ItemHasComponent block_transformer/compostable mismatch")
		}
		if p, ok := ItemProps("shield"); !ok || !p.BlocksAttacks {
			t.Fatalf("ItemProps(shield).BlocksAttacks must be true")
		}
		if p, ok := ItemProps("honeycomb"); !ok || !p.HasBlockTransformer {
			t.Fatalf("ItemProps(honeycomb).HasBlockTransformer must be true")
		}
		if p, ok := ItemProps("pufferfish_bucket"); !ok || !p.IsEntityBucket {
			t.Fatalf("ItemProps(pufferfish_bucket).IsEntityBucket must be true")
		}
		if !BlockInTag("grass_block", "turns_into_farmland") || !ItemInTag("iron_hoe", "hoes") || !EntityInTag("skeleton", "skeletons") {
			t.Fatalf("universal JAR tag lookup BlockInTag/ItemInTag/EntityInTag failed")
		}
	})

	t.Run("complete generated registries, runtime classes, and tool specs", func(t *testing.T) {
		if len(MobEffectNames) != 41 || MobEffectNameByID(MobEffectFreezing) != "freezing" || !IsMobEffectHarmful("freezing") || IsMobEffectHarmful("speed") {
			t.Fatalf("MobEffect registry mismatch: len=%d freezing=%q", len(MobEffectNames), MobEffectNameByID(MobEffectFreezing))
		}
		if len(AttributeNames) != 40 || AttributeNameByID(AttributeBlockInteractionRange) != "block_interaction_range" {
			t.Fatalf("Attribute registry mismatch: len=%d", len(AttributeNames))
		}
		if len(DataComponentTypeNames) != 123 || DataComponentTypeNameByID(DataComponentPotionContents) != "potion_contents" {
			t.Fatalf("DataComponent registry mismatch: len=%d", len(DataComponentTypeNames))
		}
		if len(ParticleTypeNames) != 128 || ParticleTypeNameByID(ParticleTypeGeyser) != "geyser" {
			t.Fatalf("ParticleType registry mismatch: len=%d", len(ParticleTypeNames))
		}
		if len(MenuNames) != 26 || len(BlockEntityTypeNames) != 49 || SoundEventNameByID(0) == "" {
			t.Fatalf("Menu/BlockEntity/Sound registry mismatch")
		}
		if !BlockHasTag("sulfur_spike", BlockTagFalling) || !BlockHasTag("pale_moss_carpet", BlockTagCarpet) ||
			!BlockHasTag("coarse_dirt", BlockTagHoeTillable) || !BlockHasTag("brittle_ice", BlockTagMovementTrap) {
			t.Fatalf("Bootstrap/JAR-derived block tags mismatch")
		}
		if bp, ok := BlockProps("crafting_table"); !ok || !bp.IsWorkstation || !bp.IsInteractable {
			t.Fatalf("BlockProps(crafting_table) workstation/interactable mismatch: %+v", bp)
		}
		if bp, ok := BlockProps("copper_chest"); !ok || !bp.IsStorageContainer || !bp.HasBlockEntity {
			t.Fatalf("BlockProps(copper_chest) storage/entity mismatch: %+v", bp)
		}
		if ts, ok := ItemTool("copper_pickaxe"); !ok || len(ts.Rules) < 2 {
			t.Fatalf("ItemTool(copper_pickaxe) missing: %+v", ts)
		}
		if cowFoods := ItemTagMembers("cow_food"); len(cowFoods) == 0 || cowFoods[0] != "wheat" {
			t.Fatalf("ItemTagMembers(cow_food) = %v, want [wheat]", cowFoods)
		}
	})
}
