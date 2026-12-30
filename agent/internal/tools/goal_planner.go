package tools

import (
	"context"
	"math"
	"strings"
	"time"

	"github.com/minorcell/moo-mc/agent/internal/motion"
	"github.com/minorcell/moo-mc/agent/internal/policy"
	"github.com/minorcell/moo-mc/agent/internal/proto"
	"github.com/minorcell/moo-mc/agent/internal/telemetry"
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
		if tag == "planks" || tag == "wooden_tool_materials" {
			// Try converting any carried log/stem into its matching planks recipe.
			for _, rec := range survivalRecipes {
				if !matchesRecipeKey(rec.Output, target) || rec.NeedsTable {
					continue
				}
				needCrafts := (want - invCountMatchesKey(virt, target) + rec.Yield - 1) / rec.Yield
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
			// Only recurse on intermediate craftables (planks, wooden_tool_materials, stick, crafting_table).
			if ingKey == "#planks" || ingKey == "#wooden_tool_materials" || ingKey == "stick" {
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

		// Re-top-up any shared intermediate ingredient (#planks / stick) consumed by crafting_table or sub-steps.
		for ingKey, perCraft := range rec.Ingredients {
			needTotal := perCraft * needCrafts
			if invCountMatchesKey(specVirt, ingKey) < needTotal {
				if ingKey == "#planks" || ingKey == "#wooden_tool_materials" || ingKey == "stick" {
					if !planCraftRecursive(specVirt, ingKey, needTotal, &specTable, depth+1, &specSteps) {
						allOK = false
						break
					}
				} else {
					allOK = false
					break
				}
			}
		}
		if !allOK {
			continue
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

// unlocksHigherOreTier reports whether upgrading a pickaxe from curTier to candTier
// unlocks higher vanilla harvest tiers (wood->stone, stone->iron, iron->diamond).
func unlocksHigherOreTier(toolKind, curTier, candTier uint8) bool {
	return toolKind == world.ToolPickaxe && candTier > curTier && candTier <= 4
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

		// Craft whenever current tool cannot harvest drops at all, unlocks a higher pickaxe harvest tier
		// directly from carried materials, OR saves >= 15% and >= 2.0s total time.
		worthIt := cannotHarvest ||
			unlocksHigherOreTier(spec.Tool, curTier, candTier) ||
			(plannedSec < directCostSec*0.85 && directCostSec-plannedSec >= 2.0)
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

// HasLowDurabilityTool reports whether the player's best tool of kind has < 15% durability left,
// enabling proactive replacement crafting before a pickaxe/axe snaps mid-operation.
func HasLowDurabilityTool(inv [46]world.Slot, kind uint8) bool {
	bestTier := uint8(0)
	bestRemRatio := 1.0
	found := false
	for i := 9; i <= 44; i++ {
		sl := inv[i]
		if sl.Count <= 0 || sl.Name == "" {
			continue
		}
		tk, tier, _ := world.ParseToolInfo(sl.Name)
		if tk != kind {
			continue
		}
		p, ok := proto.ItemProps(sl.Name)
		if !ok || p.MaxDamage <= 0 {
			continue
		}
		rem := float64(p.MaxDamage-sl.Damage) / float64(p.MaxDamage)
		if rem < 0 {
			rem = 0
		}
		if !found || tier > bestTier || (tier == bestTier && rem > bestRemRatio) {
			found = true
			bestTier = tier
			bestRemRatio = rem
		}
	}
	return found && bestRemRatio < 0.15
}

// CanSmeltIronForTool reports whether the agent carries enough raw_iron (>= 3), fuel (coal/charcoal),
// and either a nearby/carried furnace or cobblestone (>= 8) to smelt iron ingots and craft an iron tool.
func CanSmeltIronForTool(inv map[string]int, hasNearbyFurnace bool) (fuelItem string, needsCraftFurnace bool, ok bool) {
	if inv["raw_iron"] < 3 {
		return "", false, false
	}
	if inv["coal"] > 0 {
		fuelItem = "coal"
	} else if inv["charcoal"] > 0 {
		fuelItem = "charcoal"
	} else {
		return "", false, false
	}
	if hasNearbyFurnace || inv["furnace"] > 0 {
		return fuelItem, false, true
	}
	if inv["cobblestone"] >= 8 || inv["cobbled_deepslate"] >= 8 || inv["blackstone"] >= 8 {
		return fuelItem, true, true
	}
	return "", false, false
}

// EnsureOptimalToolForTarget runs the full multi-step GOAP shortest-path planner
// (gathering nearby wood/stone, crafting tables/furnaces/sticks, smelting raw_iron, and
// crafting the minimum-total-time optimal tool) before mining blockName.
func (tb *Toolbox) EnsureOptimalToolForTarget(ctx context.Context, blockName string, expectedBlocks int) (string, bool) {
	if tb == nil || tb.World == nil {
		return "", false
	}
	// Prevent recursive re-entry when ExecuteOptimalToolPath performs prerequisite gathering.
	if ctx.Value(ctxKeyInGoalPath{}) != nil {
		return "", false
	}
	t0 := time.Now()
	inv := tb.World.InvSummary()
	supply := tb.ProbeWorldSupply()
	plan := PlanOptimalToolPath(inv, supply, blockName, expectedBlocks)
	if !plan.Reachable || len(plan.Steps) == 0 {
		return "", false
	}
	subCtx := context.WithValue(ctx, ctxKeyInGoalPath{}, true)
	gotTool, ok := tb.ExecuteOptimalToolPath(subCtx, plan, blockName)
	savedSec := 0.0
	if !math.IsInf(plan.DirectCostSec, 1) && !math.IsNaN(plan.DirectCostSec) {
		savedSec = math.Round((plan.DirectCostSec-plan.TotalCostSec)*10) / 10
	}
	telemetry.Emit("goal_decision", map[string]any{
		"kind":            "optimal_tool",
		"dim":             tb.World.DimName(),
		"target_block":    blockName,
		"expected_blocks": expectedBlocks,
		"chosen_tool":     plan.TargetTool,
		"steps":           len(plan.Steps),
		"est_sec":         math.Round(plan.TotalCostSec*10) / 10,
		"saved_sec":       savedSec,
		"ok":              ok,
		"dur_ms":          time.Since(t0).Milliseconds(),
		"detail":          plan.Summary,
	})
	return gotTool, ok
}

type ctxKeyInGoalPath struct{}

// CruiseGoalCandidate represents a scored local survival autopilot option.
type CruiseGoalCandidate struct {
	Kind   string
	Target string
	Weight float64
}

// IAUSGoalContext supplies full environmental, dual-axis inventory, momentum, and failure-history
// axes for Dave Mark's Infinite Axis Utility System (IAUS) goal scoring.
type IAUSGoalContext struct {
	Dim                 string
	Focus               string
	HP                  float32
	Food                int32
	Pos                 motion.BlockPos
	Underground         bool
	UsedSlots           int
	LowestSlotWeight    float64
	HasNearbyChest      bool
	HasNearbyDrop       bool
	HasNearbyFoodAnimal bool
	HasMatureCrop       bool
	EdibleFood          int
	Inv                 map[string]int
	HasNearbyTable      bool
	HasCompressible     bool
	CanExpandStorage    bool
	ValuableStoreSlots  int
	TrashSlots          int
	PrevGoal            string
	FailedCounts        map[string]int
}

// iausLogistic maps input x through a smooth S-curve in (0, 1).
func iausLogistic(x, k, mid float64) float64 {
	return 1.0 / (1.0 + math.Exp(-k*(x-mid)))
}

// iausCompensate applies Dave Mark's compensation factor so multi-axis goals aren't penalized
// simply for multiplying more considerations together.
func iausCompensate(prod float64, numAxes int) float64 {
	if numAxes <= 1 || prod <= 0 {
		return prod
	}
	mod := 1.0 - 1.0/float64(numAxes)
	return prod + (1.0-prod)*prod*mod
}

// SelectBestCruiseGoal scores all candidate local survival goals using the IAUS engine
// (backward-compatible wrapper around SelectBestCruiseGoalIAUS).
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
	_, _, compCrafts := FindBestCompressibleItem(inv)
	if !hasNearbyTable && inv["crafting_table"] == 0 {
		compCrafts = 0
	}
	trashSlots := 0
	if lowestSlotWeight <= 12 {
		trashSlots = 1
	}
	return SelectBestCruiseGoalIAUS(IAUSGoalContext{
		Dim:                 dim,
		Focus:               focus,
		HP:                  20,
		Food:                food,
		Pos:                 pos,
		Underground:         underground,
		UsedSlots:           usedSlots,
		LowestSlotWeight:    lowestSlotWeight,
		HasNearbyChest:      hasNearbyChest,
		HasNearbyDrop:       hasNearbyDrop,
		HasNearbyFoodAnimal: hasNearbyFoodAnimal,
		HasMatureCrop:       hasMatureCrop,
		EdibleFood:          edibleFood,
		Inv:                 inv,
		HasNearbyTable:      hasNearbyTable,
		HasCompressible:     compCrafts > 0,
		CanExpandStorage:    CountPlankEquivalents(inv) >= 8 || inv["chest"] > 0,
		ValuableStoreSlots:  0,
		TrashSlots:          trashSlots,
	})
}

// SelectBestCruiseGoalIAUS evaluates all local survival goals via IAUS nonlinear response curves,
// Dave Mark compensation, 5-way dual-axis storage ladder (Compress -> Stash -> ExpandStorage -> Discard),
// proactive tool-deficit urgency, momentum hysteresis, and failure-count exponential decay.
func SelectBestCruiseGoalIAUS(g IAUSGoalContext) CruiseGoalCandidate {
	gp := policy.Get().Goal
	isOverworld := g.Dim == "" || g.Dim == "overworld"
	isNether := g.Dim == "the_nether"

	cands := make([]CruiseGoalCandidate, 0, 14)
	add := func(kind, target string, baseWeight float64, allowMomentum bool) {
		if baseWeight <= 0 {
			return
		}
		w := baseWeight
		if allowMomentum && g.PrevGoal != "" && g.PrevGoal == kind {
			w *= gp.MomentumMultiplier // Momentum/Hysteresis: prevent goal flickering across adjacent ticks
		}
		if fc := g.FailedCounts[kind]; fc > 0 {
			w *= math.Pow(gp.FailureDecayBase, float64(fc)) // Exponential backoff on repeatedly failing goals
		}
		cands = append(cands, CruiseGoalCandidate{Kind: kind, Target: target, Weight: w})
	}

	// 1. P0 Hunger & Healing urgency (steep nonlinear curve)
	if g.Food <= gp.EatFoodTrigger && g.EdibleFood > 0 {
		hungerAxis := iausLogistic(float64(gp.EatFoodTrigger+1-g.Food), 0.55, 2.5)
		hpBoost := 1.0
		if g.HP > 0 && g.HP < 16 {
			hpBoost = 1.08
		}
		add("eat", "", math.Min(100.0, (84.0+16.0*hungerAxis)*hpBoost), false)
	}

	// 2. P0.5 Proactive Pickaxe / Tool Deficit (beats almost everything so we NEVER fist-mine stone/basalt!)
	_, pickTier := bestCarriedToolForSpec(g.Inv, world.ToolPickaxe)
	if pickTier == 0 {
		probeBlk := "stone"
		if isNether {
			probeBlk = "basalt"
		}
		if dec := EvaluateToolForGoal(g.Inv, probeBlk, 6, g.HasNearbyTable); dec.ShouldCraft {
			add("craft_tool", probeBlk, 94.0, false)
		}
	}
	if isOverworld {
		_, axeTier := bestCarriedToolForSpec(g.Inv, world.ToolAxe)
		if axeTier == 0 {
			if dec := EvaluateToolForGoal(g.Inv, "oak_log", 6, g.HasNearbyTable); dec.ShouldCraft {
				add("craft_tool", "oak_log", 78.0, false)
			}
		}
	}

	// 3. P1 Underground escape when cruising Overworld (unless explicitly mining)
	if isOverworld && g.Underground && g.Pos.Y < gp.UndergroundEscapeMaxY && g.Focus != "mine" && g.Focus != "iron" && g.Focus != "coal" {
		depthAxis := iausLogistic(float64(gp.UndergroundEscapeMaxY+2-g.Pos.Y), 0.18, 8.0)
		add("escape_surface", "", 88.0+4.0*depthAxis, true)
	}

	// 4. P1.5 Smart 4-step Dual-Axis Inventory Pressure Ladder (Compress -> Stash -> ExpandStorage -> Discard)
	invPressure := iausLogistic(float64(g.UsedSlots), 0.55, gp.InvPressureMidSlots)
	if g.UsedSlots >= gp.InvPressureStartSlots {
		// Step 4a: Lossless 9-to-1 block compression (iron/gold/coal/redstone/lapis/wheat -> storage blocks)
		if g.HasCompressible {
			add("compress_inv", "", 85.0+8.0*invPressure, false)
		}
		// Step 4b: Store into an existing non-full chest
		if g.HasNearbyChest && (g.LowestSlotWeight < 40 || g.ValuableStoreSlots > 0) {
			score := iausCompensate(invPressure*0.95, 2)
			add("stash", "", 80.0+12.0*score, true)
		} else if !g.HasNearbyChest && g.CanExpandStorage && g.UsedSlots >= gp.InvExpandMinSlots && g.ValuableStoreSlots >= 2 {
			// Step 4c: No free chest nearby, we carry wood (>=8 planks), AND we have valuable surplus -> craft & place new chest!
			score := iausCompensate(invPressure*0.92, 2)
			add("expand_storage", "", 79.0+11.0*score, false)
		} else if g.UsedSlots >= gp.InvDiscardMinSlots && (g.TrashSlots > 0 || g.LowestSlotWeight <= gp.TrashWeightCutoff) {
			// Step 4d: Discard ONLY genuine low-asset trash when critically full
			add("drop_clutter", "", 78.0+6.0*invPressure, false)
		}
	}

	// 5. Safe nearby dropped item pickup
	if g.HasNearbyDrop && g.UsedSlots < gp.InvDiscardMinSlots {
		roomAxis := iausLogistic(float64(36-g.UsedSlots), 0.5, 4.0)
		add("pickup_drop", "", 70.0+7.0*roomAxis, true)
	}

	// 6. Overworld food replenishment
	if isOverworld && g.EdibleFood < gp.FoodDeficitTarget && g.HasNearbyFoodAnimal && (g.Focus == "survival" || g.Focus == "hunt") {
		deficitAxis := float64(gp.FoodDeficitTarget-g.EdibleFood) / float64(gp.FoodDeficitTarget)
		add("hunt", "", 66.0+10.0*deficitAxis, true)
	}

	// 7. Overworld mature crops
	if isOverworld && !g.Underground && g.HasMatureCrop && (g.Focus == "farm" || g.Focus == "survival") {
		add("farm", "wheat", 68.0, true)
	}

	// 8. Dimension- and deficit-weighted resource gathering
	if isNether {
		if pickTier >= 1 {
			add("gather", "nether_quartz_ore", 60.0, true)
			add("gather", "nether_gold_ore", 56.0, true)
		}
		add("gather", "crimson_stem", 48.0, true)
	} else {
		woodCount := CountPlankEquivalents(g.Inv) / 4
		ironCount := g.Inv["iron_ingot"] + g.Inv["raw_iron"]
		coalCount := g.Inv["coal"] + g.Inv["charcoal"]
		switch g.Focus {
		case "mine", "iron", "coal":
			if pickTier >= 2 {
				add("gather", "iron_ore", 66.0, true)
			}
			if pickTier >= 1 {
				add("gather", "coal_ore", 58.0, true)
			}
		case "wood", "log":
			add("gather", "log", 65.0, true)
		default:
			if woodCount < gp.WoodTargetLogs {
				add("gather", "log", 64.0, true)
			}
			if pickTier >= 2 && ironCount < gp.IronTargetCount {
				add("gather", "iron_ore", 62.0, true)
			}
			if pickTier >= 1 && coalCount < gp.CoalTargetCount {
				add("gather", "coal_ore", 54.0, true)
			}
			add("gather", "log", 44.0, true)
		}
	}

	// 9. Baseline exploration so the bot never stands idle
	add("explore", "", 30.0, true)

	best := cands[0]
	for _, c := range cands[1:] {
		if c.Weight > best.Weight {
			best = c
		}
	}
	return best
}
