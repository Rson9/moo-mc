package world

import (
	"math"
	"strings"

	"github.com/minorcell/moo-mc/agent/internal/proto"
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
	return name == "" || proto.BlockHasTag(name, proto.BlockTagAir)
}

func IsLiquid(name string) bool {
	return name == "water" || name == "lava" || name == "bubble_column"
}

func IsClimbable(name string) bool {
	return proto.BlockHasTag(name, proto.BlockTagClimbable)
}

func IsAnyDoor(name string) bool {
	return proto.BlockHasTag(name, proto.BlockTagDoor)
}

func IsDoor(name string) bool {
	return proto.BlockHasTag(name, proto.BlockTagInteractableDoor)
}

// IsDamageHazard is the single source of truth for blocks that deal direct contact damage
// (derived from MC 26.4.1 vanilla tags: pathfinding/damaging, pathfinding/damage_cautious, fire, campfires + lava/magma).
func IsDamageHazard(name string) bool {
	return proto.BlockHasTag(name, proto.BlockTagDamaging)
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
	return proto.BlockHasTag(name, proto.BlockTagFenceGate)
}

func IsBed(name string) bool {
	return proto.BlockHasTag(name, proto.BlockTagBed)
}

func IsContainer(name string) bool {
	if proto.BlockHasTag(name, proto.BlockTagShulkerBox|proto.BlockTagCopperChest) {
		return true
	}
	switch name {
	case "chest", "trapped_chest", "barrel", "ender_chest", "hopper", "dispenser", "dropper", "crafter":
		return true
	}
	return false
}

func IsFurnace(name string) bool {
	return name == "furnace" || name == "blast_furnace" || name == "smoker"
}

const passableBlockTags = proto.BlockTagAir |
	proto.BlockTagClimbable |
	proto.BlockTagReplaceable |
	proto.BlockTagFire |
	proto.BlockTagCrop |
	proto.BlockTagRail |
	proto.BlockTagSign |
	proto.BlockTagButton |
	proto.BlockTagPressurePlate |
	proto.BlockTagBanner |
	proto.BlockTagSapling |
	proto.BlockTagFlower |
	proto.BlockTagCarpet |
	proto.BlockTagCandle |
	proto.BlockTagCoralPlant

func IsPassable(name string) bool {
	if name == "" || IsLiquid(name) || proto.BlockHasTag(name, passableBlockTags) {
		return true
	}
	// Potted plants (e.g. potted_oak_sapling) are solid flower pots, NOT passable saplings/flowers.
	if strings.HasPrefix(name, "potted_") {
		return false
	}
	switch name {
	case "torch", "wall_torch", "soul_torch", "soul_wall_torch", "redstone_torch",
		"redstone_wall_torch", "copper_torch", "copper_wall_torch", "redstone_wire", "lever",
		"tripwire", "tripwire_hook", "snow", "sugar_cane", "sweet_berry_bush",
		"red_mushroom", "brown_mushroom", "crimson_fungus", "warped_fungus", "cobweb",
		"light", "structure_void", "string", "small_dripleaf", "pale_hanging_moss", "spore_blossom",
		"nether_portal", "end_portal", "end_gateway", "powder_snow", "nether_wart",
		"attached_melon_stem", "attached_pumpkin_stem", "big_dripleaf_stem",
		"frogspawn", "resin_clump", "shelf_mushroom", "moving_piston",
		"kelp", "kelp_plant", "seagrass", "tall_seagrass", "leaf_litter",
		"firefly_bush", "sculk_vein":
		return true
	}
	return false
}

func IsSolid(name string) bool {
	return !IsPassable(name)
}

func IsFenceOrWall(name string) bool {
	return proto.BlockHasTag(name, proto.BlockTagFence|proto.BlockTagWall)
}

func IsSlab(name string) bool {
	return proto.BlockHasTag(name, proto.BlockTagSlab)
}

func IsStair(name string) bool {
	return proto.BlockHasTag(name, proto.BlockTagStairs)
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
	if IsAir(name) || IsLiquid(name) || proto.BlockHasTag(name, proto.BlockTagReplaceable) {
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
	case proto.ItemHasTag(item, proto.ItemTagPickaxe):
		return ToolPickaxe, tier, mult
	case proto.ItemHasTag(item, proto.ItemTagAxe):
		return ToolAxe, tier, mult
	case proto.ItemHasTag(item, proto.ItemTagShovel):
		return ToolShovel, tier, mult
	case proto.ItemHasTag(item, proto.ItemTagHoe):
		return ToolHoe, tier, mult
	case proto.ItemHasTag(item, proto.ItemTagSword):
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
		case blockName == "cobweb" || proto.BlockHasTag(blockName, proto.BlockTagLeaves):
			speed = 15.0
			isBestTool = true
		case proto.BlockHasTag(blockName, proto.BlockTagWool):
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
		} else if proto.BlockHasTag(blockName, proto.BlockTagSwordInstant) {
			return 0 // sword instant-breaks bamboo / bamboo_sapling
		} else if proto.BlockHasTag(blockName, proto.BlockTagSwordEfficient) {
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
