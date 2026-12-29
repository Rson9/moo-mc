package tools

import (
	"context"
	"math"
	"strings"

	"github.com/minorcell/moo-mc/agent/internal/motion"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

// CraftStep represents one concrete step in a multi-step prerequisite crafting chain
// (e.g. oak_log -> oak_planks -> crafting_table -> stick -> stone_pickaxe).
type CraftStep struct {
	Item       string
	Count      int
	NeedsTable bool
}

// ToolGoalDecision captures the cost-benefit GOAP evaluation for crafting a better tool
// before executing a mining/chopping/digging goal.
type ToolGoalDecision struct {
	ShouldCraft    bool
	TargetTool     string
	Steps          []CraftStep
	DirectCostSec  float64
	PlannedCostSec float64
	Reason         string
}

func cloneInvMap(src map[string]int) map[string]int {
	dst := make(map[string]int, len(src))
	for k, v := range src {
		if v > 0 {
			dst[k] = v
		}
	}
	return dst
}

func invCountMatchesKey(inv map[string]int, key string) int {
	total := 0
	for item, cnt := range inv {
		if cnt > 0 && matchesRecipeKey(item, key) {
			total += cnt
		}
	}
	return total
}

// planCraftRecursive resolves a multi-step prerequisite chain on a mutable virtual inventory
// (up to maxDepth) using generated survivalRecipes — zero hardcoded wood species!
func planCraftRecursive(virt map[string]int, target string, want int, hasTable *bool, depth int, steps *[]CraftStep) bool {
	if depth > 4 || want <= 0 {
		return false
	}
	// Resolve abstract tag prerequisites (#planks, #logs) by picking whichever concrete variant we hold or can craft.
	if strings.HasPrefix(target, "#") {
		tag := strings.TrimPrefix(target, "#")
		if invCountMatchesKey(virt, target) >= want {
			return true
		}
		if tag == "planks" {
			// Try converting any carried log/stem into its matching planks recipe.
			for _, rec := range survivalRecipes {
				if !matchesRecipeKey(rec.Output, "#planks") || rec.NeedsTable {
					continue
				}
				needCrafts := (want - invCountMatchesKey(virt, "#planks") + rec.Yield - 1) / rec.Yield
				if needCrafts <= 0 {
					return true
				}
				if plan, errMsg := resolveCraftPlan(virt, rec, needCrafts); errMsg == "" {
					for k, c := range plan {
						virt[k] -= c
					}
					virt[rec.Output] += rec.Yield * needCrafts
					*steps = append(*steps, CraftStep{Item: rec.Output, Count: needCrafts, NeedsTable: false})
					return true
				}
			}
		}
		return false
	}

	if virt[target] >= want {
		return true
	}

	cands := findMatchingRecipes(target)
	for _, rec := range cands {
		if rec.Output != target {
			continue
		}
		needCrafts := (want - virt[target] + rec.Yield - 1) / rec.Yield
		if needCrafts <= 0 {
			return true
		}
		// Work on a speculative snapshot so a failed recipe branch never corrupts virt/steps.
		specVirt := cloneInvMap(virt)
		specTable := *hasTable
		var specSteps []CraftStep

		// Ensure all ingredients exist (recursively crafting sticks/planks when needed).
		allOK := true
		for ingKey, perCraft := range rec.Ingredients {
			needTotal := perCraft * needCrafts
			if invCountMatchesKey(specVirt, ingKey) >= needTotal {
				continue
			}
			// Only recurse on intermediate craftables (planks, stick, crafting_table).
			if ingKey == "#planks" || ingKey == "stick" {
				if !planCraftRecursive(specVirt, ingKey, needTotal, &specTable, depth+1, &specSteps) {
					allOK = false
					break
				}
			} else {
				allOK = false
				break
			}
		}
		if !allOK {
			continue
		}

		// If this recipe requires a 3x3 crafting table and neither a nearby nor carried table exists,
		// automatically insert crafting a crafting_table right before it!
		if rec.NeedsTable && !specTable && specVirt["crafting_table"] == 0 {
			if !planCraftRecursive(specVirt, "crafting_table", 1, &specTable, depth+1, &specSteps) {
				continue
			}
			specTable = true
		}

		plan, errMsg := resolveCraftPlan(specVirt, rec, needCrafts)
		if errMsg != "" {
			continue
		}
		for k, c := range plan {
			specVirt[k] -= c
		}
		specVirt[rec.Output] += rec.Yield * needCrafts
		specSteps = append(specSteps, CraftStep{Item: rec.Output, Count: needCrafts, NeedsTable: rec.NeedsTable})

		// Commit speculative branch
		for k := range virt {
			delete(virt, k)
		}
		for k, v := range specVirt {
			virt[k] = v
		}
		*hasTable = specTable
		*steps = append(*steps, specSteps...)
		return true
	}
	return false
}

// PlanCraftChain returns an executable prerequisite craft chain for targetItem from inv.
func PlanCraftChain(inv map[string]int, targetItem string, hasNearbyTable bool) ([]CraftStep, bool) {
	virt := cloneInvMap(inv)
	hasTable := hasNearbyTable || virt["crafting_table"] > 0
	var steps []CraftStep
	if !planCraftRecursive(virt, targetItem, 1, &hasTable, 0, &steps) {
		return nil, false
	}
	return steps, true
}

func candidateToolsForKind(kind uint8) []string {
	switch kind {
	case world.ToolPickaxe:
		return []string{"diamond_pickaxe", "iron_pickaxe", "stone_pickaxe", "wooden_pickaxe"}
	case world.ToolAxe:
		return []string{"diamond_axe", "iron_axe", "stone_axe", "wooden_axe"}
	case world.ToolShovel:
		return []string{"diamond_shovel", "iron_shovel", "stone_shovel", "wooden_shovel"}
	default:
		return nil
	}
}

func bestCarriedToolForSpec(inv map[string]int, kind uint8) (string, uint8) {
	bestName := ""
	var bestTier uint8
	for name, cnt := range inv {
		if cnt <= 0 {
			continue
		}
		tk, tier, _ := world.ParseToolInfo(name)
		if tk == kind && (bestName == "" || tier > bestTier) {
			bestTier = tier
			bestName = name
		}
	}
	return bestName, bestTier
}

// EvaluateToolForGoal computes the Goal-Weight cost/benefit decision:
// compares mining expectedBlocks of blockName with currently carried tools vs recursively crafting
// a better tool (including auto-crafting planks, sticks, and a portable crafting_table if needed).
func EvaluateToolForGoal(inv map[string]int, blockName string, expectedBlocks int, hasNearbyTable bool) ToolGoalDecision {
	spec, ok := world.BlockDigSpecs[blockName]
	if !ok || spec.Tool == world.ToolNone || expectedBlocks <= 0 {
		return ToolGoalDecision{Reason: "no_tool_needed"}
	}
	if expectedBlocks < 1 {
		expectedBlocks = 1
	}

	curTool, curTier := bestCarriedToolForSpec(inv, spec.Tool)
	requiresTool := (spec.Flags & world.DigFlagRequiresTool) != 0
	cannotHarvest := requiresTool && (curTool == "" || curTier < spec.MinTier)

	var directCostSec float64
	if cannotHarvest {
		directCostSec = math.Inf(1)
	} else {
		ms := world.DigTimeMs(blockName, curTool, 0, 0, 0, true, false)
		if ms <= 0 {
			return ToolGoalDecision{Reason: "instant_break"}
		}
		directCostSec = float64(expectedBlocks*ms) / 1000.0
	}

	best := ToolGoalDecision{
		DirectCostSec:  directCostSec,
		PlannedCostSec: directCostSec,
		Reason:         "current_tool_optimal",
	}

	for _, cand := range candidateToolsForKind(spec.Tool) {
		_, candTier, _ := world.ParseToolInfo(cand)
		if curTool != "" && candTier <= curTier {
			continue
		}
		if requiresTool && candTier < spec.MinTier {
			continue
		}
		steps, craftable := PlanCraftChain(inv, cand, hasNearbyTable)
		if !craftable || len(steps) == 0 {
			continue
		}
		// Estimate crafting overhead: ~1.1s per craft step + ~2.2s if placing/reclaiming a portable crafting table.
		overheadSec := float64(len(steps)) * 1.1
		needsPlaceTable := !hasNearbyTable
		if needsPlaceTable {
			for _, st := range steps {
				if st.NeedsTable {
					overheadSec += 2.2
					break
				}
			}
		}
		newMs := world.DigTimeMs(blockName, cand, 0, 0, 0, true, false)
		plannedSec := overheadSec + float64(expectedBlocks*newMs)/1000.0

		// Craft whenever current tool cannot harvest drops at all, OR crafting saves >= 15% and >= 2.0s total time.
		worthIt := cannotHarvest || (plannedSec < directCostSec*0.85 && directCostSec-plannedSec >= 2.0)
		if worthIt && (!best.ShouldCraft || plannedSec < best.PlannedCostSec) {
			best = ToolGoalDecision{
				ShouldCraft:    true,
				TargetTool:     cand,
				Steps:          steps,
				DirectCostSec:  directCostSec,
				PlannedCostSec: plannedSec,
				Reason:         "craft_faster_or_required",
			}
		}
	}
	return best
}

// EnsureOptimalToolForTarget runs the GOAP tool-crafting evaluator and automatically executes
// the prerequisite craft chain (including placing & reclaiming a crafting table via useCraft)
// when crafting a tool is required or strictly faster for the target block goal.
func (tb *Toolbox) EnsureOptimalToolForTarget(ctx context.Context, blockName string, expectedBlocks int) (string, bool) {
	if tb == nil || tb.World == nil {
		return "", false
	}
	inv := tb.World.InvSummary()
	hasNearbyTable := len(tb.findBlocksByKeyword("crafting_table", 12, 1)) > 0
	dec := EvaluateToolForGoal(inv, blockName, expectedBlocks, hasNearbyTable)
	if !dec.ShouldCraft || len(dec.Steps) == 0 {
		return "", false
	}

	for _, st := range dec.Steps {
		if ctx.Err() != nil {
			return "", false
		}
		res := tb.useCraft(ctx, map[string]any{
			"item":  st.Item,
			"count": float64(st.Count),
		})
		if okv, _ := res["ok"].(bool); !okv {
			return "", false
		}
	}
	tb.equipBestToolFor(blockName)
	return dec.TargetTool, true
}

// CruiseGoalCandidate represents a scored local survival autopilot option.
type CruiseGoalCandidate struct {
	Kind   string
	Target string
	Weight float64
}

// SelectBestCruiseGoal scores all candidate local survival goals using explicit utility weights
// (food urgency, underground escape, craftable missing tool, inventory clutter pressure,
// nearby loot, dimension-aware resource deficits) so autopilot acts rationally rather than randomly.
func SelectBestCruiseGoal(
	dim string,
	focus string,
	food int32,
	pos motion.BlockPos,
	underground bool,
	usedSlots int,
	lowestSlotWeight float64,
	hasNearbyChest bool,
	hasNearbyDrop bool,
	hasNearbyFoodAnimal bool,
	hasMatureCrop bool,
	edibleFood int,
	inv map[string]int,
	hasNearbyTable bool,
) CruiseGoalCandidate {
	isOverworld := dim == "" || dim == "overworld"
	isNether := dim == "the_nether"

	cands := make([]CruiseGoalCandidate, 0, 10)
	add := func(kind, target string, weight float64) {
		if weight > 0 {
			cands = append(cands, CruiseGoalCandidate{Kind: kind, Target: target, Weight: weight})
		}
	}

	// 1. Hunger urgency
	if food <= 14 && edibleFood > 0 {
		add("eat", "", 100.0)
	}

	// 2. Underground escape when cruising Overworld (unless explicitly mining)
	if isOverworld && underground && pos.Y < 58 && focus != "mine" && focus != "iron" && focus != "coal" {
		add("escape_surface", "", 90.0)
	}

	// 3. Proactive tool crafting if missing a pickaxe/axe while raw materials are in inventory!
	_, pickTier := bestCarriedToolForSpec(inv, world.ToolPickaxe)
	if pickTier == 0 {
		if dec := EvaluateToolForGoal(inv, "stone", 8, hasNearbyTable); dec.ShouldCraft {
			add("craft_tool", "stone", 86.0)
		}
	}
	if isOverworld {
		_, axeTier := bestCarriedToolForSpec(inv, world.ToolAxe)
		if axeTier == 0 {
			if dec := EvaluateToolForGoal(inv, "oak_log", 6, hasNearbyTable); dec.ShouldCraft {
				add("craft_tool", "oak_log", 76.0)
			}
		}
	}

	// 4. Inventory weight management (stash near chest OR drop surplus stone/clutter when critically full)
	if usedSlots >= 30 && lowestSlotWeight < 35 && hasNearbyChest {
		add("stash", "", 84.0+float64(usedSlots-30)*2.0)
	} else if usedSlots >= 34 && lowestSlotWeight <= 12 {
		add("drop_clutter", "", 80.0)
	}

	// 5. Safe nearby dropped item pickup
	if hasNearbyDrop && usedSlots < 34 {
		add("pickup_drop", "", 75.0)
	}

	// 6. Overworld food replenishment
	if isOverworld && edibleFood < 6 && hasNearbyFoodAnimal && (focus == "survival" || focus == "hunt") {
		add("hunt", "", 72.0-float64(edibleFood)*2.0)
	}

	// 7. Overworld mature crops
	if isOverworld && !underground && hasMatureCrop && (focus == "farm" || focus == "survival") {
		add("farm", "wheat", 68.0)
	}

	// 8. Dimension- and deficit-weighted resource gathering
	if isNether {
		if pickTier >= 1 {
			add("gather", "nether_quartz_ore", 60.0)
			add("gather", "nether_gold_ore", 56.0)
		}
		add("gather", "crimson_stem", 48.0)
	} else {
		woodCount := inv["oak_log"] + inv["birch_log"] + inv["spruce_log"] + inv["oak_planks"] + inv["spruce_planks"]
		ironCount := inv["iron_ingot"] + inv["raw_iron"]
		coalCount := inv["coal"] + inv["charcoal"]
		switch focus {
		case "mine", "iron", "coal":
			if pickTier >= 2 {
				add("gather", "iron_ore", 66.0)
			}
			if pickTier >= 1 {
				add("gather", "coal_ore", 58.0)
			}
		case "wood", "log":
			add("gather", "log", 65.0)
		default:
			if woodCount < 16 {
				add("gather", "log", 64.0)
			}
			if pickTier >= 2 && ironCount < 16 {
				add("gather", "iron_ore", 62.0)
			}
			if pickTier >= 1 && coalCount < 20 {
				add("gather", "coal_ore", 54.0)
			}
			add("gather", "log", 44.0)
		}
	}

	// 9. Baseline exploration so the bot never stands idle
	add("explore", "", 30.0)

	best := cands[0]
	for _, c := range cands[1:] {
		if c.Weight > best.Weight {
			best = c
		}
	}
	return best
}
