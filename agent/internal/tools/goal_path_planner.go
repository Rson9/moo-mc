package tools

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/minorcell/moo-mc/agent/internal/proto"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

// GoalActionStep is one concrete executable step in an optimal multi-step GOAP path
// (combining local world gathering, smelting, and crafting in minimum total time).
type GoalActionStep struct {
	Kind       string // "gather" | "craft" | "smelt"
	Item       string // block to gather, item to craft, or raw item to smelt
	Fuel       string // fuel item for "smelt"
	Count      int
	NeedsTable bool
	EstSec     float64
}

// OptimalGoalPlan is the minimum-cost prerequisite sequence to unlock a target capability
// (such as harvesting stone, iron_ore, diamond_ore, or cooking raw meat).
type OptimalGoalPlan struct {
	Reachable     bool
	TargetTool    string
	Steps         []GoalActionStep
	TotalCostSec  float64
	DirectCostSec float64
	Summary       string
}

// WorldSupply describes what raw resources are reachable near the agent right now
// (so GOAP can decide whether to gather missing wood/stone/coal locally vs crafting from pockets).
type WorldSupply struct {
	HasNearbyTable   bool
	HasNearbyFurnace bool
	NearWoodDist     float64 // <= 0 means none reachable nearby
	NearStoneDist    float64 // <= 0 means none reachable nearby
	NearCoalDist     float64 // <= 0 means none reachable nearby
	NearIronDist     float64 // <= 0 means none reachable nearby
}

func estimateGatherSec(dist float64, blockName string, count int, toolName string) float64 {
	if dist <= 0 {
		return math.Inf(1)
	}
	ms := world.DigTimeMs(blockName, toolName, 0, 0, 0, true, false)
	if ms <= 0 {
		ms = 500
	}
	return dist/3.8 + float64(count*ms)/1000.0 + 1.0
}

func pickBestFuel(inv map[string]int) string {
	// Single deterministic truth from MC 26.4.1 ItemTagRawFuel (#coals, #planks, #logs_that_burn,
	// #saplings, stick, bamboo, dried_kelp_block) + ItemRuntimeProps.FuelBurnTicks > 0:
	// NEVER burns tools/bows/chests/crafting_tables/coal_blocks/lava_buckets/blaze_rods!
	// Prefers standard batch fuels (<= 2400t, e.g. coal/charcoal 1600t > planks/logs 300t > sticks 100t)
	// before bulk dried_kelp_block (4000t).
	best := ""
	var bestTicks int32
	bestStandard := false
	for name, cnt := range inv {
		if cnt <= 0 || !proto.ItemHasTag(name, proto.ItemTagRawFuel) {
			continue
		}
		bt := fuelBurnTicks(name)
		if bt <= 0 {
			continue
		}
		isStd := bt <= 2400
		if best == "" ||
			(isStd && !bestStandard) ||
			(isStd == bestStandard && (bt > bestTicks || (bt == bestTicks && name < best))) {
			best = name
			bestTicks = bt
			bestStandard = isStd
		}
	}
	return best
}

// PlanOptimalToolPath searches across ALL candidate tool acquisition paths (direct craft from
// inventory, gather wood -> wooden tool -> mine stone -> stone tool, smelt raw iron -> iron tool)
// and returns the minimum-total-time OptimalGoalPlan for mining expectedBlocks of blockName!
func PlanOptimalToolPath(inv map[string]int, supply WorldSupply, blockName string, expectedBlocks int) OptimalGoalPlan {
	spec, ok := world.BlockDigSpecs[blockName]
	if !ok || spec.Tool == world.ToolNone || expectedBlocks <= 0 {
		return OptimalGoalPlan{Reachable: true, Summary: "no_tool_needed"}
	}
	if expectedBlocks < 1 {
		expectedBlocks = 1
	}

	curTool, curTier := bestCarriedToolForSpec(inv, spec.Tool)
	requiresTool := (spec.Flags & world.DigFlagRequiresTool) != 0
	cannotHarvest := requiresTool && (curTool == "" || curTier < spec.MinTier)

	var directSec float64
	if cannotHarvest {
		directSec = math.Inf(1)
	} else {
		ms := world.DigTimeMs(blockName, curTool, 0, 0, 0, true, false)
		if ms <= 0 {
			return OptimalGoalPlan{Reachable: true, TargetTool: curTool, Summary: "instant_break"}
		}
		directSec = float64(expectedBlocks*ms) / 1000.0
	}

	candidates := []OptimalGoalPlan{}
	if !cannotHarvest {
		candidates = append(candidates, OptimalGoalPlan{
			Reachable:     true,
			TargetTool:    curTool,
			TotalCostSec:  directSec,
			DirectCostSec: directSec,
			Summary:       "use_existing_tool",
		})
	}

	evalCraftCandidate := func(candTool string, prepSteps []GoalActionStep, prepSec float64, virtInv map[string]int, hasTable bool) {
		_, candTier, _ := world.ParseToolInfo(candTool)
		if requiresTool && candTier < spec.MinTier {
			return
		}
		craftSteps, ok := PlanCraftChain(virtInv, candTool, hasTable)
		if !ok || len(craftSteps) == 0 {
			return
		}
		steps := append([]GoalActionStep{}, prepSteps...)
		craftSec := float64(len(craftSteps)) * 1.1
		usedTable := false
		for _, cs := range craftSteps {
			if cs.NeedsTable && !hasTable && !usedTable {
				craftSec += 2.2
				usedTable = true
			}
			steps = append(steps, GoalActionStep{
				Kind:       "craft",
				Item:       cs.Item,
				Count:      cs.Count,
				NeedsTable: cs.NeedsTable,
				EstSec:     1.1,
			})
		}
		newMs := world.DigTimeMs(blockName, candTool, 0, 0, 0, true, false)
		totalSec := prepSec + craftSec + float64(expectedBlocks*newMs)/1000.0
		candidates = append(candidates, OptimalGoalPlan{
			Reachable:     true,
			TargetTool:    candTool,
			Steps:         steps,
			TotalCostSec:  totalSec,
			DirectCostSec: directSec,
			Summary:       fmt.Sprintf("acquire_%s_in_%.1fs", candTool, totalSec),
		})
	}

	// Path Family 1: Craft directly from currently carried inventory
	for _, cand := range candidateToolsForKind(spec.Tool) {
		evalCraftCandidate(cand, nil, 0, cloneInvMap(inv), supply.HasNearbyTable)
	}

	// Path Family 2: Missing wood -> gather 3 nearby logs first, then craft wooden/stone/iron tool!
	woodHave := 0
	for k, v := range inv {
		if v > 0 && isWoodMaterial(k) {
			woodHave += v
		}
	}
	if woodHave < 4 && supply.NearWoodDist > 0 {
		virt := cloneInvMap(inv)
		virt["oak_log"] += 3
		axeTool, _ := bestCarriedToolForSpec(inv, world.ToolAxe)
		gSec := estimateGatherSec(supply.NearWoodDist, "oak_log", 3, axeTool)
		prep := []GoalActionStep{{Kind: "gather", Item: "log", Count: 3, EstSec: gSec}}
		for _, cand := range candidateToolsForKind(spec.Tool) {
			evalCraftCandidate(cand, prep, gSec, cloneInvMap(virt), supply.HasNearbyTable)
		}
		// Path Family 2b: Zero wood AND zero stone -> gather logs -> wooden_pickaxe -> mine 3 stone -> stone_pickaxe!
		if spec.Tool == world.ToolPickaxe && virt["cobblestone"] < 3 && supply.NearStoneDist > 0 {
			if wpSteps, ok := PlanCraftChain(virt, "wooden_pickaxe", supply.HasNearbyTable); ok {
				virt2 := cloneInvMap(virt)
				steps2 := append([]GoalActionStep{}, prep...)
				sec2 := gSec
				for _, cs := range wpSteps {
					steps2 = append(steps2, GoalActionStep{Kind: "craft", Item: cs.Item, Count: cs.Count, NeedsTable: cs.NeedsTable, EstSec: 1.1})
					sec2 += 1.1
				}
				if !supply.HasNearbyTable {
					sec2 += 2.2
				}
				virt2["wooden_pickaxe"] = 1
				virt2["crafting_table"] = 1
				virt2["oak_planks"] += 4 // remaining from 3 logs = 12 planks
				stoneSec := estimateGatherSec(supply.NearStoneDist, "stone", 3, "wooden_pickaxe")
				steps2 = append(steps2, GoalActionStep{Kind: "gather", Item: "stone", Count: 3, EstSec: stoneSec})
				sec2 += stoneSec
				virt2["cobblestone"] += 3
				evalCraftCandidate("stone_pickaxe", steps2, sec2, virt2, true)
			}
		}
	}

	// Path Family 3: Have wooden_pickaxe + wood, missing cobblestone -> mine 3 nearby stone -> stone_pickaxe!
	if spec.Tool == world.ToolPickaxe && curTier >= world.TierWood && inv["cobblestone"] < 3 && supply.NearStoneDist > 0 {
		virt := cloneInvMap(inv)
		stoneSec := estimateGatherSec(supply.NearStoneDist, "stone", 3, curTool)
		prep := []GoalActionStep{{Kind: "gather", Item: "stone", Count: 3, EstSec: stoneSec}}
		virt["cobblestone"] += 3
		evalCraftCandidate("stone_pickaxe", prep, stoneSec, virt, supply.HasNearbyTable)
	}

	// Path Family 4: Need TierIron+ pickaxe -> smelt 3 raw_iron (crafting furnace if needed) -> iron_pickaxe!
	if spec.Tool == world.ToolPickaxe && curTier < world.TierIron && inv["iron_ingot"] < 3 && inv["raw_iron"] >= 3 {
		fuel := pickBestFuel(inv)
		if fuel != "" && (supply.HasNearbyFurnace || inv["furnace"] > 0 || inv["cobblestone"] >= 8) {
			virt := cloneInvMap(inv)
			var prep []GoalActionStep
			prepSec := 0.0
			if !supply.HasNearbyFurnace && inv["furnace"] == 0 {
				prep = append(prep, GoalActionStep{Kind: "craft", Item: "furnace", Count: 1, NeedsTable: true, EstSec: 2.0})
				virt["cobblestone"] -= 8
				virt["furnace"] = 1
				prepSec += 2.0
			}
			prep = append(prep, GoalActionStep{Kind: "smelt", Item: "raw_iron", Fuel: fuel, Count: 3, EstSec: 30.0})
			virt["raw_iron"] -= 3
			virt["iron_ingot"] += 3
			prepSec += 30.0
			// Also gather wood if sticks are missing!
			if woodHave < 2 && virt["stick"] < 2 && supply.NearWoodDist > 0 {
				gSec := estimateGatherSec(supply.NearWoodDist, "oak_log", 2, "")
				prep = append(prep, GoalActionStep{Kind: "gather", Item: "log", Count: 2, EstSec: gSec})
				virt["oak_log"] += 2
				prepSec += gSec
			}
			evalCraftCandidate("iron_pickaxe", prep, prepSec, virt, supply.HasNearbyTable)
		}
	}

	if len(candidates) == 0 {
		return OptimalGoalPlan{Reachable: false, DirectCostSec: directSec, Summary: "no_viable_tool_path"}
	}

	sort.Slice(candidates, func(i, j int) bool {
		return candidates[i].TotalCostSec < candidates[j].TotalCostSec
	})
	best := candidates[0]
	// Also check if a pure direct-craft pickaxe tier upgrade (e.g. stone->iron or iron->diamond) is available,
	// keeping PlanOptimalToolPath 100% aligned with EvaluateToolForGoal & obs[31].
	isPureCraftTierUpgrade := func(p OptimalGoalPlan) bool {
		if len(p.Steps) == 0 {
			return false
		}
		for _, st := range p.Steps {
			if st.Kind != "craft" {
				return false
			}
		}
		_, candTier, _ := world.ParseToolInfo(p.TargetTool)
		return unlocksHigherOreTier(spec.Tool, curTier, candTier)
	}
	if !cannotHarvest && len(best.Steps) == 0 {
		for _, c := range candidates[1:] {
			if isPureCraftTierUpgrade(c) {
				best = c
				break
			}
		}
	}
	// Only prefer a crafting/gathering chain over existing tool when existing tool can't harvest,
	// unlocks a higher pickaxe harvest tier directly from carried items, OR saves >= 15% and >= 2s.
	if len(best.Steps) > 0 && !cannotHarvest && !isPureCraftTierUpgrade(best) {
		if !(best.TotalCostSec < directSec*0.85 && directSec-best.TotalCostSec >= 2.0) {
			return OptimalGoalPlan{
				Reachable:     true,
				TargetTool:    curTool,
				TotalCostSec:  directSec,
				DirectCostSec: directSec,
				Summary:       "use_existing_tool",
			}
		}
	}
	return best
}

// ProbeWorldSupply scans loaded chunks around the player (section-skipping + revision-cached) for reachable raw materials.
func (tb *Toolbox) ProbeWorldSupply() WorldSupply {
	if tb == nil || tb.World == nil {
		return WorldSupply{}
	}
	px, py, pz := tb.World.Pos()
	cell := [3]int{int(math.Floor(px)) >> 1, int(math.Floor(py)) >> 1, int(math.Floor(pz)) >> 1}
	dim := tb.World.DimName()
	rev := tb.World.MapRev()

	tb.supplyMu.Lock()
	if tb.supplyCache.valid && tb.supplyCache.dim == dim && tb.supplyCache.cell == cell && tb.supplyCache.mapRev == rev {
		val := tb.supplyCache.val
		tb.supplyMu.Unlock()
		tb.SupplyHits.Add(1)
		return val
	}
	tb.supplyMu.Unlock()
	tb.SupplyMisses.Add(1)

	nearestDist := func(target string, rad int) float64 {
		pos := tb.findGatherPositions(target, rad, 1)
		if len(pos) == 0 {
			return 0
		}
		return dist3(float64(pos[0][0])+0.5, float64(pos[0][1])+0.5, float64(pos[0][2])+0.5, px, py, pz)
	}
	res := WorldSupply{
		HasNearbyTable:   len(tb.findBlocksByKeyword("crafting_table", 12, 1)) > 0,
		HasNearbyFurnace: len(tb.findBlocksByKeyword("furnace", 12, 1)) > 0,
		NearWoodDist:     nearestDist("log", 18),
		NearStoneDist:    nearestDist("stone", 14),
		NearCoalDist:     nearestDist("coal_ore", 18),
		NearIronDist:     nearestDist("iron_ore", 18),
	}
	tb.supplyMu.Lock()
	tb.supplyCache = supplyCacheEntry{valid: true, dim: dim, cell: cell, mapRev: rev, val: res}
	tb.supplyMu.Unlock()
	return res
}

// ExecuteOptimalToolPath executes a multi-step GOAP OptimalGoalPlan (gather -> craft -> smelt -> equip),
// keeping any portable crafting_table placed & open across consecutive craft steps before reclaiming it ONCE!
func (tb *Toolbox) ExecuteOptimalToolPath(ctx context.Context, plan OptimalGoalPlan, blockName string) (string, bool) {
	if !plan.Reachable || len(plan.Steps) == 0 {
		return "", false
	}
	defer func() {
		tb.closeActiveWindow()
		if tb.tempTablePos != nil {
			p := *tb.tempTablePos
			tb.tempTablePos = nil
			_, _ = tb.digBlockAt(withForceDig(ctx), p[0], p[1], p[2])
			select {
			case <-ctx.Done():
			case <-time.After(120 * time.Millisecond):
			}
			tb.collectNearbyDrops(ctx, float64(p[0])+0.5, float64(p[1]), float64(p[2])+0.5, 4.0, 2, nil)
		}
	}()
	for _, st := range plan.Steps {
		if ctx.Err() != nil {
			return "", false
		}
		switch st.Kind {
		case "gather":
			tb.closeActiveWindow()
			positions := tb.findGatherPositions(st.Item, 20, st.Count)
			if len(positions) == 0 {
				return "", false
			}
			res := tb.Dig(ctx, map[string]any{"positions": positionsToAny(positions)})
			if countDugResult(res) <= 0 {
				return "", false
			}
		case "craft":
			itemToCraft := st.Item
			// If a virtual plan assumed "oak_planks" after gathering non-oak logs (birch/spruce/cherry/etc.),
			// dynamically resolve to the plank matching whatever log is actually in our inventory!
			if strings.HasSuffix(itemToCraft, "_planks") && tb.World != nil {
				curInv := tb.World.InvSummary()
				wantLog := strings.TrimSuffix(itemToCraft, "_planks") + "_log"
				if curInv[wantLog] == 0 {
					for name, cnt := range curInv {
						if cnt > 0 && (strings.HasSuffix(name, "_log") || strings.HasSuffix(name, "_stem")) {
							base := strings.TrimPrefix(strings.TrimSuffix(strings.TrimSuffix(name, "_log"), "_stem"), "stripped_")
							if base != "" {
								itemToCraft = base + "_planks"
								break
							}
						}
					}
				}
			}
			res := tb.useCraft(ctx, map[string]any{"item": itemToCraft, "count": float64(st.Count), "_keep_table": true})
			if okv, _ := res["ok"].(bool); !okv {
				return "", false
			}
		case "smelt":
			res := tb.useSmelt(ctx, map[string]any{"op": "put", "item": st.Item, "fuel": st.Fuel, "count": float64(st.Count)})
			if okv, _ := res["ok"].(bool); !okv {
				return "", false
			}
		}
	}
	tb.equipBestToolFor(blockName)
	return plan.TargetTool, true
}
