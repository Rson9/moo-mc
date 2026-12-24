package world

import "strings"

var HostileNames = map[string]bool{
	"zombie": true, "skeleton": true, "creeper": true, "spider": true, "cave_spider": true,
	"enderman": true, "witch": true, "pillager": true, "vindicator": true, "drowned": true,
	"husk": true, "stray": true, "bogged": true, "phantom": true, "slime": true,
	"zombie_villager": true, "breeze": true, "blaze": true, "ghast": true, "magma_cube": true,
	"piglin_brute": true, "wither_skeleton": true, "ravager": true, "evoker": true, "vex": true,
	"warden": true, "silverfish": true, "endermite": true, "guardian": true, "elder_guardian": true,
	"hoglin": true, "zoglin": true, "shulker": true, "wither": true, "ender_dragon": true,
}

var FoodNames = map[string]bool{
	"cooked_beef": true, "cooked_porkchop": true, "cooked_mutton": true, "cooked_chicken": true,
	"cooked_salmon": true, "cooked_cod": true, "cooked_rabbit": true, "golden_carrot": true,
	"golden_apple": true, "bread": true, "baked_potato": true, "apple": true, "carrot": true,
	"melon_slice": true, "sweet_berries": true, "glow_berries": true, "pumpkin_pie": true,
	"cookie": true, "dried_kelp": true, "mushroom_stew": true, "beetroot_soup": true,
	"rabbit_stew": true, "honey_bottle": true, "beef": true, "porkchop": true, "chicken": true,
	"mutton": true, "cod": true, "salmon": true, "potato": true, "beetroot": true,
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

func IsDoor(name string) bool {
	return strings.HasSuffix(name, "_door") && name != "iron_door"
}

func IsFenceGate(name string) bool {
	return strings.HasSuffix(name, "_fence_gate")
}

func IsBed(name string) bool {
	return strings.HasSuffix(name, "_bed")
}

func IsContainer(name string) bool {
	return name == "chest" || name == "trapped_chest" || name == "barrel" || strings.HasSuffix(name, "shulker_box")
}

func IsFurnace(name string) bool {
	return name == "furnace" || name == "blast_furnace" || name == "smoker"
}

func IsPassable(name string) bool {
	if IsAir(name) || IsLiquid(name) || IsClimbable(name) {
		return true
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
		"pitcher_plant", "torchflower", "wither_rose", "short_dry_grass", "tall_dry_grass":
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

// DigDurationMs returns an approximate survival dig duration in milliseconds.
func DigDurationMs(blockName, heldItem string) int {
	if IsAir(blockName) || IsLiquid(blockName) {
		return 0
	}
	switch blockName {
	case "bedrock", "barrier", "command_block", "end_portal_frame":
		return -1
	case "obsidian", "crying_obsidian", "ancient_debris":
		if strings.Contains(heldItem, "netherite_pickaxe") {
			return 8350
		}
		if strings.Contains(heldItem, "diamond_pickaxe") {
			return 9400
		}
		return 25000
	}
	// Fast-break blocks
	if IsPassable(blockName) || strings.Contains(blockName, "leaves") || blockName == "slime_block" || blockName == "tnt" {
		return 150
	}
	hasNetherite := strings.HasPrefix(heldItem, "netherite_")
	hasDiamond := hasNetherite || strings.HasPrefix(heldItem, "diamond_")
	hasIron := hasDiamond || strings.HasPrefix(heldItem, "iron_")
	hasStone := hasIron || strings.HasPrefix(heldItem, "stone_")
	if strings.Contains(blockName, "dirt") || strings.Contains(blockName, "grass_block") ||
		strings.Contains(blockName, "sand") || strings.Contains(blockName, "gravel") || blockName == "clay" {
		if hasDiamond && strings.Contains(heldItem, "shovel") {
			return 200
		}
		if hasStone && strings.Contains(heldItem, "shovel") {
			return 350
		}
		return 750
	}
	if strings.Contains(blockName, "log") || strings.Contains(blockName, "planks") || strings.Contains(blockName, "wood") {
		if hasDiamond && strings.Contains(heldItem, "axe") {
			return 400
		}
		if hasStone && strings.Contains(heldItem, "axe") {
			return 750
		}
		return 3000
	}
	if strings.Contains(blockName, "deepslate") {
		if hasDiamond && strings.Contains(heldItem, "pickaxe") {
			return 850
		}
		if hasIron && strings.Contains(heldItem, "pickaxe") {
			return 1150
		}
		return 15000
	}
	if strings.Contains(blockName, "ore") || strings.Contains(blockName, "stone") ||
		strings.Contains(blockName, "cobblestone") || strings.Contains(blockName, "brick") ||
		strings.Contains(blockName, "iron_block") || strings.Contains(blockName, "copper") {
		if hasDiamond && strings.Contains(heldItem, "pickaxe") {
			return 450
		}
		if hasIron && strings.Contains(heldItem, "pickaxe") {
			return 650
		}
		if hasStone && strings.Contains(heldItem, "pickaxe") {
			return 950
		}
		return 7500
	}
	return 800
}
