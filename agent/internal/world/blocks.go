package world

import (
	"math"
	"strings"
)

var HostileNames = map[string]bool{
	"zombie": true, "skeleton": true, "creeper": true, "spider": true, "cave_spider": true,
	"enderman": true, "witch": true, "pillager": true, "vindicator": true, "drowned": true,
	"husk": true, "stray": true, "bogged": true, "phantom": true, "slime": true,
	"zombie_villager": true, "breeze": true, "blaze": true, "ghast": true, "magma_cube": true,
	"piglin_brute": true, "wither_skeleton": true, "ravager": true, "evoker": true, "vex": true,
	"warden": true, "silverfish": true, "endermite": true, "guardian": true, "elder_guardian": true,
	"hoglin": true, "zoglin": true, "shulker": true, "wither": true, "ender_dragon": true, "creaking": true,
	"parched": true, "frostbite": true, "sulfur_cube": true, "camel_husk": true, "zombie_nautilus": true, "illusioner": true, "giant": true,
}

var FoodNames = map[string]bool{
	"cooked_beef": true, "cooked_porkchop": true, "cooked_mutton": true, "cooked_chicken": true,
	"cooked_salmon": true, "cooked_cod": true, "cooked_rabbit": true, "golden_carrot": true,
	"golden_apple": true, "enchanted_golden_apple": true, "bread": true, "baked_potato": true, "apple": true, "carrot": true,
	"melon_slice": true, "sweet_berries": true, "glow_berries": true, "pumpkin_pie": true,
	"cookie": true, "dried_kelp": true, "mushroom_stew": true, "beetroot_soup": true, "suspicious_stew": true,
	"rabbit_stew": true, "honey_bottle": true, "chorus_fruit": true, "beef": true, "porkchop": true, "chicken": true,
	"mutton": true, "rabbit": true, "cod": true, "salmon": true, "tropical_fish": true, "pufferfish": true,
	"potato": true, "beetroot": true, "rotten_flesh": true,
}

var FuelNames = map[string]bool{
	"coal": true, "charcoal": true, "coal_block": true, "blaze_rod": true, "lava_bucket": true,
	"stick": true, "oak_planks": true, "spruce_planks": true, "birch_planks": true,
	"jungle_planks": true, "acacia_planks": true, "dark_oak_planks": true, "cherry_planks": true,
	"bamboo_planks": true, "oak_log": true, "spruce_log": true, "birch_log": true,
	"oak_slab": true, "spruce_slab": true, "birch_slab": true, "bamboo": true, "dried_kelp_block": true,
}

func IsAir(name string) bool {
	return name == "" || name == "air" || name == "cave_air" || name == "void_air"
}

func IsLiquid(name string) bool {
	return name == "water" || name == "lava" || name == "bubble_column"
}

func IsClimbable(name string) bool {
	return name == "ladder" || name == "vine" || name == "scaffolding" ||
		strings.HasSuffix(name, "_vines") || strings.HasSuffix(name, "_vines_plant")
}

func IsAnyDoor(name string) bool {
	return strings.HasSuffix(name, "_door")
}

func IsDoor(name string) bool {
	return strings.HasSuffix(name, "_door") && name != "iron_door"
}

// IsDamageHazard is the single source of truth for blocks that deal direct contact damage.
func IsDamageHazard(name string) bool {
	switch name {
	case "lava", "lava_cauldron", "fire", "soul_fire", "campfire", "soul_campfire",
		"magma_block", "cactus", "sweet_berry_bush", "wither_rose", "pointed_dripstone":
		return true
	}
	return false
}

// IsMovementTrap is the single source of truth for blocks that immobilize or trigger severe hazards.
func IsMovementTrap(name string) bool {
	switch name {
	case "powder_snow", "cobweb", "sculk_shrieker":
		return true
	}
	return false
}

func IsFenceGate(name string) bool {
	return strings.HasSuffix(name, "_fence_gate")
}

func IsBed(name string) bool {
	return strings.HasSuffix(name, "_bed")
}

func IsContainer(name string) bool {
	return name == "chest" || name == "trapped_chest" || name == "barrel" ||
		name == "ender_chest" || name == "hopper" || name == "dispenser" || name == "dropper" || name == "crafter" ||
		name == "copper_chest" || strings.HasSuffix(name, "_copper_chest") ||
		strings.HasSuffix(name, "shulker_box")
}

func IsFurnace(name string) bool {
	return name == "furnace" || name == "blast_furnace" || name == "smoker"
}

func IsPassable(name string) bool {
	if IsAir(name) || IsLiquid(name) || IsClimbable(name) || IsReplaceable(name) {
		return true
	}
	if name == "candle" || name == "moving_piston" {
		return true
	}
	// Potted plants (e.g. potted_oak_sapling, potted_red_tulip) are solid flower pots, NOT passable saplings/tulips.
	if strings.HasPrefix(name, "potted_") {
		return false
	}
	switch name {
	case "short_grass", "tall_grass", "fern", "large_fern", "dead_bush", "seagrass", "tall_seagrass",
		"kelp", "kelp_plant", "torch", "wall_torch", "soul_torch", "soul_wall_torch", "redstone_torch",
		"redstone_wall_torch", "copper_torch", "copper_wall_torch", "redstone_wire", "lever", "tripwire", "tripwire_hook", "snow",
		"sugar_cane", "wheat", "carrots", "potatoes", "beetroots", "sweet_berry_bush",
		"dandelion", "poppy", "blue_orchid", "allium", "azure_bluet", "oxeye_daisy", "cornflower",
		"lily_of_the_valley", "sunflower", "lilac", "rose_bush", "peony", "pink_petals",
		"red_mushroom", "brown_mushroom", "crimson_fungus", "warped_fungus", "cobweb",
		"rail", "powered_rail", "detector_rail", "activator_rail", "fire", "soul_fire",
		"moss_carpet", "pale_moss_carpet", "leaf_litter", "wildflowers", "firefly_bush",
		"light", "structure_void", "bush", "cactus_flower", "string", "glow_lichen",
		"hanging_roots", "sculk_vein", "small_dripleaf", "pale_hanging_moss", "spore_blossom",
		"pitcher_plant", "torchflower", "wither_rose", "short_dry_grass", "tall_dry_grass",
		"nether_portal", "end_portal", "end_gateway", "powder_snow",
		"crimson_roots", "warped_roots", "nether_sprouts", "nether_wart",
		"melon_stem", "attached_melon_stem", "pumpkin_stem", "attached_pumpkin_stem",
		"pitcher_crop", "torchflower_crop", "closed_eyeblossom", "open_eyeblossom",
		"golden_dandelion", "red_shrub", "mangrove_propagule", "big_dripleaf_stem",
		"frogspawn", "resin_clump", "shelf_mushroom":
		return true
	}
	if strings.HasSuffix(name, "_carpet") ||
		strings.HasSuffix(name, "_pressure_plate") ||
		strings.HasSuffix(name, "_button") ||
		strings.HasSuffix(name, "_sign") ||
		strings.HasSuffix(name, "_hanging_sign") ||
		strings.HasSuffix(name, "_banner") ||
		strings.HasSuffix(name, "_sapling") ||
		strings.HasSuffix(name, "_tulip") ||
		strings.HasSuffix(name, "_coral") ||
		strings.HasSuffix(name, "_coral_fan") ||
		strings.HasSuffix(name, "_coral_wall_fan") ||
		strings.HasSuffix(name, "_candle") {
		return true
	}
	return false
}

func IsSolid(name string) bool {
	return !IsPassable(name)
}

func IsFenceOrWall(name string) bool {
	return strings.HasSuffix(name, "_fence") || strings.HasSuffix(name, "_wall")
}

func IsSlab(name string) bool {
	return strings.HasSuffix(name, "_slab")
}

func IsStair(name string) bool {
	return strings.HasSuffix(name, "_stairs")
}

// BlockHeight returns the collision height of a block in [0, 1.5] for AABB collision.
// Passable blocks (air, liquids, flora, torches, carpets, etc.) return 0.
func BlockHeight(name string) float64 {
	if IsPassable(name) {
		return 0
	}
	if IsFenceOrWall(name) || IsFenceGate(name) {
		return 1.5
	}
	if IsSlab(name) {
		return 0.5
	}
	if IsBed(name) {
		return 0.5625
	}
	switch name {
	case "repeater", "comparator", "lily_pad":
		return 0.125
	case "flower_pot", "conduit":
		return 0.375
	case "daylight_detector", "stonecutter", "cake", "campfire", "soul_campfire":
		return 0.5
	case "enchanting_table", "sculk_sensor", "calibrated_sculk_sensor":
		return 0.75
	case "end_portal_frame":
		return 0.8125
	case "chest", "trapped_chest", "ender_chest", "soul_sand", "mud":
		return 0.875
	case "farmland", "dirt_path":
		return 0.9375
	}
	return 1.0
}

// IsReplaceable reports whether placing a block at this position replaces the existing block (MC 26.4.1 #minecraft:replaceable).
func IsReplaceable(name string) bool {
	if IsAir(name) || IsLiquid(name) {
		return true
	}
	if spec, ok := BlockDigSpecs[name]; ok {
		return spec.Flags&DigFlagReplaceable != 0
	}
	return false
}

// ParseToolInfo returns (toolKind, tier, baseMultiplier) for a held item name.
func ParseToolInfo(heldItem string) (toolKind uint8, tier uint8, mult float64) {
	item := strings.TrimPrefix(strings.ToLower(heldItem), "minecraft:")
	if item == "" {
		return ToolNone, TierAny, 1.0
	}
	if item == "shears" {
		return ToolShears, TierIron, 1.0
	}
	switch {
	case strings.HasPrefix(item, "netherite_"):
		tier, mult = TierDiamond, 9.0
	case strings.HasPrefix(item, "diamond_"):
		tier, mult = TierDiamond, 8.0
	case strings.HasPrefix(item, "iron_"):
		tier, mult = TierIron, 6.0
	case strings.HasPrefix(item, "copper_"):
		tier, mult = TierStone, 5.0
	case strings.HasPrefix(item, "stone_"):
		tier, mult = TierStone, 4.0
	case strings.HasPrefix(item, "wooden_"):
		tier, mult = TierWood, 2.0
	case strings.HasPrefix(item, "golden_"):
		tier, mult = TierWood, 12.0
	default:
		return ToolNone, TierAny, 1.0
	}
	switch {
	case strings.HasSuffix(item, "_pickaxe"):
		return ToolPickaxe, tier, mult
	case strings.HasSuffix(item, "_axe"):
		return ToolAxe, tier, mult
	case strings.HasSuffix(item, "_shovel"):
		return ToolShovel, tier, mult
	case strings.HasSuffix(item, "_hoe"):
		return ToolHoe, tier, mult
	case strings.HasSuffix(item, "_sword"):
		return ToolSword, tier, 1.5
	default:
		return ToolNone, TierAny, 1.0
	}
}

// DigTimeMs computes the exact vanilla Minecraft / prismarine-block survival dig duration in milliseconds.
// Returns -1 for unbreakable blocks and 0 for instant-break blocks.
func DigTimeMs(blockName, heldItem string, effLevel, hasteLevel, fatigueLevel int, onGround, inWaterNoAqua bool) int {
	if IsAir(blockName) || IsLiquid(blockName) {
		return 0
	}
	spec, ok := BlockDigSpecs[blockName]
	if !ok {
		return 800
	}
	if spec.Flags&DigFlagUnbreakable != 0 || spec.Hardness < 0 {
		return -1
	}
	if spec.Hardness == 0 {
		return 0
	}

	toolKind, tier, toolMult := ParseToolInfo(heldItem)
	speed := 1.0
	isBestTool := false

	if toolKind == ToolShears {
		switch {
		case blockName == "cobweb" || strings.Contains(blockName, "leaves"):
			speed = 15.0
			isBestTool = true
		case strings.Contains(blockName, "wool"):
			speed = 5.0
			isBestTool = true
		case blockName == "vine" || blockName == "glow_lichen":
			speed = 2.0
			isBestTool = true
		}
	} else if toolKind == ToolSword {
		if blockName == "cobweb" {
			speed = 15.0
			isBestTool = true
		} else if blockName == "bamboo" || blockName == "bamboo_sapling" {
			return 0 // sword instant-breaks bamboo
		} else if spec.Tool == ToolNone {
			speed = 1.5
		}
	} else if toolKind != ToolNone && toolKind == spec.Tool {
		speed = toolMult
		isBestTool = true
	}

	if isBestTool && effLevel > 0 {
		speed += float64(effLevel*effLevel + 1)
	}
	if hasteLevel > 0 {
		speed *= 1.0 + 0.2*float64(hasteLevel)
	}
	if fatigueLevel > 0 {
		switch fatigueLevel {
		case 1:
			speed *= 0.3
		case 2:
			speed *= 0.09
		case 3:
			speed *= 0.0027
		default:
			speed *= 0.00081
		}
	}
	if inWaterNoAqua {
		speed /= 5.0
	}
	if !onGround {
		speed /= 5.0
	}

	canHarvest := true
	if spec.Flags&DigFlagRequiresTool != 0 {
		if spec.Tool == ToolShears {
			canHarvest = toolKind == ToolShears || (blockName == "cobweb" && toolKind == ToolSword)
		} else if spec.Tool != ToolNone {
			canHarvest = (toolKind == spec.Tool) && (tier >= spec.MinTier)
		}
	}

	divisor := 30.0
	if !canHarvest {
		divisor = 100.0
	}
	damage := speed / float64(spec.Hardness) / divisor
	if damage >= 1.0 {
		return 0
	}
	if damage <= 0 {
		return -1
	}
	ticks := int(math.Ceil(1.0 / damage))
	return ticks * 50
}

// DigDurationMs returns the survival dig duration assuming grounded, dry, unenchanted conditions.
func DigDurationMs(blockName, heldItem string) int {
	return DigTimeMs(blockName, heldItem, 0, 0, 0, true, false)
}
