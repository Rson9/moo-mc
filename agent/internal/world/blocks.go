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

// IsMovementTrap is the single source of truth for blocks that immobilize or trigger severe hazards
// (derived from MC 26.4.1 Bootstrap class hierarchy: PowderSnowBlock, WebBlock, SculkShriekerBlock, BrittleIceBlock).
func IsMovementTrap(name string) bool {
	return proto.BlockHasTag(name, proto.BlockTagMovementTrap)
}

func IsFenceGate(name string) bool {
	return proto.BlockHasTag(name, proto.BlockTagFenceGate)
}

func IsBed(name string) bool {
	return proto.BlockHasTag(name, proto.BlockTagBed)
}

// IsContainer reports whether name is a vanilla MC 26.4.1 storage container block
// (AbstractChestBlock, BarrelBlock, ShulkerBoxBlock, HopperBlock, DispenserBlock, CrafterBlock).
func IsContainer(name string) bool {
	p, ok := proto.BlockProps(name)
	return ok && p.IsStorageContainer
}

// IsFurnace reports whether name is a vanilla MC 26.4.1 AbstractFurnaceBlock (furnace, blast_furnace, smoker).
func IsFurnace(name string) bool {
	p, ok := proto.BlockProps(name)
	return ok && p.IsFurnace
}

// IsWorkstation reports whether name is a vanilla MC 26.4.1 crafting/processing/job-site workstation block.
func IsWorkstation(name string) bool {
	p, ok := proto.BlockProps(name)
	return ok && p.IsWorkstation
}

// IsInteractable reports whether right-clicking name invokes BlockBehaviour.useWithoutItem in vanilla MC 26.4.1
// (meaning placing a block against it requires sneaking).
func IsInteractable(name string) bool {
	p, ok := proto.BlockProps(name)
	return ok && p.IsInteractable
}

// HasBlockEntity reports whether name implements EntityBlock in vanilla MC 26.4.1.
func HasBlockEntity(name string) bool {
	p, ok := proto.BlockProps(name)
	return ok && p.HasBlockEntity
}

// IsNaturalTerrain reports whether name is a natural overworld/nether/end terrain, soil, stone,
// snow, ice, ore, or tree-canopy block derived from official MC 26.4.1 vanilla tags.
func IsNaturalTerrain(name string) bool {
	if name == "" {
		return false
	}
	return proto.BlockInTag(name, "sculk_replaceable") ||
		proto.ItemInTag(name, "stone_crafting_materials") ||
		proto.BlockInTag(name, "snow") ||
		proto.BlockHasTag(name, proto.BlockTagLeaves|proto.BlockTagWartBlock|proto.BlockTagLog|proto.BlockTagOre|proto.BlockTagIce)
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

func toolRuleMatchesBlock(ruleBlocks, blockName string) bool {
	if strings.HasPrefix(ruleBlocks, "#") {
		return proto.BlockInTag(blockName, ruleBlocks)
	}
	return blockName == ruleBlocks
}

// ParseToolInfo returns (toolKind, tier, baseMultiplier) derived 100% from MC 26.4.1's official
// minecraft:tool component rules and item tags — zero hardcoded material prefixes.
func ParseToolInfo(heldItem string) (toolKind uint8, tier uint8, mult float64) {
	item := strings.TrimPrefix(strings.ToLower(heldItem), "minecraft:")
	if item == "" {
		return ToolNone, TierAny, 1.0
	}
	ts, hasTool := proto.ItemTool(item)
	if !hasTool {
		return ToolNone, TierAny, 1.0
	}

	switch {
	case proto.ItemHasTag(item, proto.ItemTagPickaxe):
		toolKind = ToolPickaxe
	case proto.ItemHasTag(item, proto.ItemTagAxe):
		toolKind = ToolAxe
	case proto.ItemHasTag(item, proto.ItemTagShovel):
		toolKind = ToolShovel
	case proto.ItemHasTag(item, proto.ItemTagHoe):
		toolKind = ToolHoe
	case proto.ItemHasTag(item, proto.ItemTagSword):
		toolKind = ToolSword
	default:
		for _, r := range ts.Rules {
			if strings.HasPrefix(r.Blocks, "#shears_") {
				return ToolShears, TierIron, float64(ts.DefaultSpeed)
			}
		}
		return ToolNone, TierAny, 1.0
	}

	mult = float64(ts.DefaultSpeed)
	if mult <= 0 {
		mult = 1.0
	}
	for _, r := range ts.Rules {
		if r.Correct == 0 && strings.HasPrefix(r.Blocks, "#incorrect_for_") {
			switch {
			case !proto.BlockInTag("obsidian", r.Blocks):
				tier = TierDiamond
			case !proto.BlockInTag("diamond_ore", r.Blocks):
				tier = TierIron
			case !proto.BlockInTag("iron_ore", r.Blocks):
				tier = TierStone
			default:
				tier = TierWood
			}
		}
		if r.Speed > 0 && r.Speed < 1e8 && (strings.HasPrefix(r.Blocks, "#mineable/") || r.Blocks == "#sword_efficient") {
			mult = float64(r.Speed)
		}
	}
	if toolKind == ToolSword && tier == TierAny {
		if ip, ok := proto.ItemProps(item); ok {
			switch {
			case ip.AttackDamage >= 7:
				tier = TierDiamond
			case ip.AttackDamage >= 6:
				tier = TierIron
			case ip.AttackDamage >= 5:
				tier = TierStone
			default:
				tier = TierWood
			}
		}
	}
	return toolKind, tier, mult
}

// DigTimeMs computes the exact vanilla MC 26.4.1 survival dig duration in milliseconds directly
// from official minecraft:tool component rules and BlockDigSpecs.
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

	speed := 1.0
	correctForDrops := false
	if ts, hasTool := proto.ItemTool(heldItem); hasTool {
		if ts.DefaultSpeed > 0 {
			speed = float64(ts.DefaultSpeed)
		}
		speedSet := false
		correctSet := false
		for _, r := range ts.Rules {
			if !toolRuleMatchesBlock(r.Blocks, blockName) {
				continue
			}
			if !speedSet && r.Speed > 0 {
				if r.Speed >= 1e8 {
					return 0 // vanilla instant-mine rule (e.g. sword on #sword_instantly_mines)
				}
				speed = float64(r.Speed)
				speedSet = true
			}
			if !correctSet && r.Correct >= 0 {
				correctForDrops = r.Correct == 1
				correctSet = true
			}
			if speedSet && correctSet {
				break
			}
		}
	}

	if speed > 1.0 && effLevel > 0 {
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
		canHarvest = correctForDrops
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
