package world

import (
	"math"
	"strings"

	"github.com/minorcell/moo-mc/agent/internal/proto"
)

// HostileNames, FoodNames, and FuelNames are auto-populated from MC 26.4.1 runtime_props_gen.go.
var (
	HostileNames = map[string]bool{}
	FoodNames    = map[string]bool{}
	FuelNames    = map[string]bool{}
)

func init() {
	for name, ep := range proto.AllEntityRuntimeProps() {
		if ep.Category == "monster" && name != "piglin" && name != "zombified_piglin" {
			HostileNames[name] = true
		}
	}
	for name, ip := range proto.AllItemRuntimeProps() {
		// Require ConsumeSeconds > 0 so pet-feed buckets (e.g. pufferfish_bucket, cod_bucket)
		// which have FoodNutrition > 0 but ConsumeSeconds == 0 are NEVER treated as player food!
		if ip.FoodNutrition > 0 && ip.ConsumeSeconds > 0 {
			FoodNames[name] = true
		}
		if ip.IsFuel || ip.FuelBurnTicks > 0 {
			FuelNames[name] = true
		}
	}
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
	case "powder_snow", "cobweb", "sculk_shrieker", "brittle_ice":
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

// IsPassable reports whether a block has no solid collision box (derived directly from MC 26.4.1
// Bootstrap runtime VoxelShape & hasCollision, with climbables and thin carpets walkable-through).
func IsPassable(name string) bool {
	if name == "" || IsLiquid(name) || IsClimbable(name) || proto.BlockHasTag(name, proto.BlockTagCarpet) {
		return true
	}
	p, ok := proto.BlockProps(name)
	if !ok {
		return false
	}
	return !p.HasCollision || p.EmptyShape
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

// BlockHeight returns the exact vanilla MC 26.4.1 default collision height of a block in [0, 1.5].
// Passable blocks (air, liquids, flora, torches, carpets, etc.) return 0.
func BlockHeight(name string) float64 {
	if IsPassable(name) {
		return 0
	}
	if p, ok := proto.BlockProps(name); ok && p.HasCollision && !p.EmptyShape {
		return float64(p.MaxY)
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
