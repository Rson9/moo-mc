package tools

import (
	"context"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/minorcell/moo-mc/agent/internal/policy"
	"github.com/minorcell/moo-mc/agent/internal/proto"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

// SlotAction represents the 5-way inventory slot economy decision.
type SlotAction string

const (
	SlotActionKeep        SlotAction = "keep"
	SlotActionCompress    SlotAction = "compress"
	SlotActionStore       SlotAction = "store"
	SlotActionExpandStore SlotAction = "expand_store"
	SlotActionDiscard     SlotAction = "discard"
)

// SlotUtility represents the dual-axis context-aware evaluation of a single inventory slot:
//   - AssetValue   (0..100): scarcity, DAG bottleneck centrality, enchants & replacement cost ("how painful to lose/discard")
//   - CarryUtility (0..100): operational usefulness on-person right now (dimension, task, death-risk discount, diminishing stack returns)
//   - Weight       (0..100): backward-compatible composite carry priority (= CarryUtility)
//   - Action:      5-way slot economy decision (Keep / Compress / Store / ExpandStore / Discard)
type SlotUtility struct {
	SlotIdx      int
	Name         string
	Count        int
	AssetValue   float64
	CarryUtility float64
	Weight       float64
	Action       SlotAction
	Reason       string
}

// compressibleBlockRecipes maps every reversible 9-to-1 item->storage_block compression pair,
// auto-derived from generated vanilla MC 26.4.1 survivalRecipes (zero hardcoded list).
var compressibleBlockRecipes map[string]string

func init() {
	forward := make(map[string]string)
	reverse := make(map[string]string)
	for _, rec := range survivalRecipes {
		if len(rec.Ingredients) != 1 {
			continue
		}
		for ing, cnt := range rec.Ingredients {
			if strings.HasPrefix(ing, "#") || strings.Contains(ing, "|") {
				continue
			}
			if cnt == 9 && rec.Yield == 1 {
				if _, isBlk := proto.BlockProps(rec.Output); isBlk {
					forward[ing] = rec.Output
				}
			} else if cnt == 1 && rec.Yield == 9 {
				reverse[ing] = rec.Output
			}
		}
	}
	compressibleBlockRecipes = make(map[string]string, len(forward))
	for raw, blk := range forward {
		if reverse[blk] == raw {
			compressibleBlockRecipes[raw] = blk
		}
	}
}

// CountPlankEquivalents counts total wooden plank equivalents available in inv (logs*4 + planks).
func CountPlankEquivalents(inv map[string]int) int {
	planks := 0
	for k, v := range inv {
		if v <= 0 {
			continue
		}
		if proto.ItemInTag(k, "planks") {
			planks += v
		} else if proto.ItemInTag(k, "logs") {
			planks += v * 4
		}
	}
	return planks
}

// FindBestCompressibleItem returns an item with enough units (at least 36 or CompressMinCount,
// leaving a working reserve so compression genuinely frees >= 1 full inventory slot!)
// that can be compressed 9-to-1 into a storage block.
func FindBestCompressibleItem(inv map[string]int) (rawItem string, blockItem string, crafts int) {
	ip := policy.Get().Inventory
	minCnt := ip.CompressMinCount
	if minCnt < 36 {
		minCnt = 36
	}
	bestCrafts := 0
	for item, blk := range compressibleBlockRecipes {
		cnt := inv[item]
		if cnt < minCnt {
			continue
		}
		// Keep a small working reserve of coal/iron_ingot/wheat so crafting/torches stay instant.
		reserve := 0
		if item == "coal" || item == "iron_ingot" || item == "wheat" {
			reserve = ip.CompressReserveCount
		}
		c := (cnt - reserve) / 9
		// Require compressing at least 3 blocks (27 raw) AND ensuring slots actually decrease (e.g.
		// 27 ingots -> 3 blocks + 0 remainder saves 0 slots if remainder == 0 vs 1 block slot, whereas
		// >= 2 slots of raw OR full stack into 1 block slot saves real inventory space!).
		rem := cnt - c*9
		slotsBefore := (cnt + 63) / 64
		slotsAfter := (rem+63)/64 + (c+63)/64
		if c <= 0 || slotsAfter >= slotsBefore {
			continue
		}
		if c > bestCrafts {
			bestCrafts = c
			rawItem = item
			blockItem = blk
			crafts = c
		}
	}
	return rawItem, blockItem, crafts
}

func isBulkTerrainBlock(name string) bool {
	return proto.BlockInTag(name, "sculk_replaceable") || proto.ItemInTag(name, "stone_crafting_materials")
}

func scaffoldBlockRank(name string) int {
	if bp, ok := proto.BlockProps(name); ok {
		if bp.IsFalling || !bp.FullCube {
			return 20
		}
		switch {
		case name == "cobblestone":
			return 100
		case name == "cobbled_deepslate":
			return 92
		case bp.BlastResistance >= 6:
			return 84
		case bp.BlastResistance >= 4:
			return 76
		case bp.BlastResistance >= 0.5:
			return 65
		default:
			return 45
		}
	}
	return 40
}

func isIrreplaceableRareItem(name string) bool {
	if proto.BlockHasTag(name, proto.BlockTagShulkerBox) {
		return true
	}
	if ip, ok := proto.ItemProps(name); ok && (ip.DeathProtection || ip.IsGlider || ip.Fireproof) {
		return true
	}
	switch name {
	case "diamond", "diamond_block", "emerald", "emerald_block",
		"enchanted_golden_apple", "golden_apple",
		"ender_pearl", "ender_eye", "blaze_rod", "blaze_powder", "nether_star",
		"trident", "mace", "heavy_core", "heart_of_the_sea", "ghast_tear",
		"netherite_upgrade_smithing_template":
		return true
	}
	return strings.HasPrefix(name, "diamond_")
}

func isEssentialUtilityItem(name string) bool {
	if isBundleItem(name) || proto.BlockHasTag(name, proto.BlockTagBed) || proto.ItemHasTag(name, proto.ItemTagBoat) {
		return true
	}
	if ip, ok := proto.ItemProps(name); ok && ip.BlocksAttacks {
		return true
	}
	switch name {
	case "crafting_table", "furnace", "water_bucket", "bucket", "flint_and_steel",
		"bow", "crossbow", "compass", "clock", "spyglass", "shears", "saddle":
		return true
	}
	return false
}

func isWoodMaterial(name string) bool {
	return proto.ItemInTag(name, "logs") || proto.ItemInTag(name, "planks")
}

func isValuableOreOrIngot(name string) bool {
	if proto.BlockHasTag(name, proto.BlockTagOre) || proto.ItemInTag(name, "coals") || proto.ItemInTag(name, "metal_nuggets") {
		return true
	}
	if blk, ok := compressibleBlockRecipes[name]; ok && blk != "hay_block" && blk != "bone_block" && blk != "dried_kelp_block" && blk != "slime_block" && blk != "resin_block" {
		return true
	}
	switch name {
	case "iron_block", "raw_iron_block", "gold_block", "raw_gold_block",
		"copper_block", "raw_copper_block", "coal_block", "lapis_block", "redstone_block",
		"quartz", "amethyst_shard":
		return true
	}
	return false
}

func isLowValueClutter(name string) bool {
	if ip, ok := proto.ItemProps(name); ok && ip.HasHarmfulEffect {
		return true
	}
	if proto.BlockHasTag(name, proto.BlockTagFlower|proto.BlockTagReplaceable|proto.BlockTagSapling|proto.BlockTagLeaves) ||
		proto.ItemInTag(name, "chicken_food") || proto.ItemInTag(name, "mushrooms") || proto.ItemInTag(name, "eggs") {
		return true
	}
	switch name {
	case "bone_meal", "feather", "snowball", "clay_ball", "flint", "ink_sac",
		"kelp", "seagrass", "bamboo", "sugar_cane":
		return true
	}
	return false
}

// ScoreInventorySlots evaluates every occupied slot in main+hotbar (9..44) with default Overworld context.
func ScoreInventorySlots(inv [46]world.Slot) []SlotUtility {
	return ScoreInventorySlotsWithContext(inv, "overworld", "")
}

// ScoreInventorySlotsWithContext evaluates every occupied slot in main+hotbar (9..44) with a
// principled context-aware marginal utility weight (0..100). Repeated bulk stacks (e.g. 2nd/3rd+
// stack of cobblestone, netherrack, dirt) experience steep diminishing returns, while dimension
// and active task context dynamically boost gold armor in the Nether or blast-resistant stone
// when bridging.
func ScoreInventorySlotsWithContext(inv [46]world.Slot, dim string, activeGoal string) []SlotUtility {
	inNether := dim == "the_nether"
	isBridging := activeGoal == "bridge"
	wearingGold := IsWearingGoldArmor(inv)
	keptGoldDisguise := false
	// 1. Identify best single tool/weapon per category so weaker duplicates get low weight.
	toolCats := []uint32{
		proto.ItemTagPickaxe,
		proto.ItemTagAxe,
		proto.ItemTagShovel,
		proto.ItemTagHoe,
		proto.ItemTagSword,
		proto.ItemTagSpear,
	}
	bestSlotPerCat := make(map[uint32]int, len(toolCats))
	for _, cat := range toolCats {
		bestIdx := -1
		bestSc := -1.0
		for i := 9; i <= 44; i++ {
			sl := inv[i]
			if sl.Count <= 0 || !proto.ItemHasTag(sl.Name, cat) {
				continue
			}
			if sc := toolQualityScore(sl); sc > bestSc {
				bestSc = sc
				bestIdx = i
			}
		}
		if bestIdx >= 0 {
			bestSlotPerCat[cat] = bestIdx
		}
	}
	hasGoodSword := false
	if sIdx, ok := bestSlotPerCat[proto.ItemTagSword]; ok && toolQualityScore(inv[sIdx]) >= 55 {
		hasGoodSword = true
	}
	bestToolSlot := make(map[int]bool, len(bestSlotPerCat))
	for cat, idx := range bestSlotPerCat {
		if cat == proto.ItemTagSpear && hasGoodSword {
			continue
		}
		bestToolSlot[idx] = true
	}

	// Pre-sort bulk terrain slots so the highest-quality scaffold stack (e.g. cobblestone x64)
	// gets the 1st-stack slot before secondary/surplus stacks decay in marginal utility.
	type bulkEntry struct {
		idx   int
		rank  int
		count int
	}
	var bulkSlots []bulkEntry
	for i := 9; i <= 44; i++ {
		sl := inv[i]
		if sl.Count > 0 && isBulkTerrainBlock(sl.Name) {
			bulkSlots = append(bulkSlots, bulkEntry{idx: i, rank: scaffoldBlockRank(sl.Name), count: int(sl.Count)})
		}
	}
	sort.Slice(bulkSlots, func(a, b int) bool {
		if bulkSlots[a].rank != bulkSlots[b].rank {
			return bulkSlots[a].rank > bulkSlots[b].rank
		}
		return bulkSlots[a].count > bulkSlots[b].count
	})
	bulkTierBySlot := make(map[int]int, len(bulkSlots))
	cumScaffold := 0
	for _, be := range bulkSlots {
		if cumScaffold < 64 {
			bulkTierBySlot[be.idx] = 1 // 1st scaffold stack: high value
		} else if cumScaffold < 128 {
			bulkTierBySlot[be.idx] = 2 // 2nd stack: mild backup, stashable
		} else {
			bulkTierBySlot[be.idx] = 3 // 3rd+ stack: clutter, stash or drop when full
		}
		cumScaffold += be.count
	}

	// Count occupied slots once for contextual neural inventory scoring.
	usedSlots := 0
	for i := 9; i <= 44; i++ {
		if inv[i].Count > 0 && inv[i].Name != "" {
			usedSlots++
		}
	}
	hasNeuralInv := GetNeuralPolicy() != nil && GetNeuralPolicy().InvNet != nil

	// Track cumulative stacks for diminishing-return consumables (food, wood, torches, sticks, arrows).
	foodCum := 0
	woodCum := 0
	torchCum := 0
	stickCum := 0
	essentialSeen := make(map[string]int)

	out := make([]SlotUtility, 0, 36)
	for i := 9; i <= 44; i++ {
		sl := inv[i]
		if sl.Count <= 0 || sl.Name == "" {
			continue
		}
		n := sl.Name
		cnt := int(sl.Count)
		u := SlotUtility{SlotIdx: i, Name: n, Count: cnt, Weight: 50, Reason: "general"}
		stackRank := 0

		switch {
		case isIrreplaceableRareItem(n) || sl.Enchanted:
			u.Weight = 96
			u.Reason = "rare_or_enchanted"

		case bestToolSlot[i]:
			u.Weight = 92
			u.Reason = "best_active_tool"

		case proto.ItemHasTag(n, proto.ItemTagPickaxe|proto.ItemTagAxe|proto.ItemTagShovel|proto.ItemTagHoe|proto.ItemTagSword|proto.ItemTagSpear):
			u.Weight = 16
			u.Reason = "obsolete_duplicate_tool"

		case proto.ItemHasTag(n, proto.ItemTagHeadArmor|proto.ItemTagChestArmor|proto.ItemTagLegArmor|proto.ItemTagFootArmor):
			if inNether && !wearingGold && !keptGoldDisguise && isGoldArmorItem(n) {
				keptGoldDisguise = true
				u.Weight = 95
				u.Reason = "nether_piglin_disguise"
			} else {
				// Any armor left in main inventory didn't beat equipped armor (AutoEquipBestGear handles upgrades).
				u.Weight = 18
				u.Reason = "spare_armor"
			}

		case isEssentialUtilityItem(n):
			essentialSeen[n]++
			stackRank = essentialSeen[n] - 1
			if essentialSeen[n] == 1 {
				u.Weight = 88
				u.Reason = "essential_utility"
			} else {
				u.Weight = 22
				u.Reason = "duplicate_utility"
			}

		case foodPriority(n) >= 10:
			stackRank = foodCum / 64
			if foodCum < 64 {
				u.Weight = 86
				u.Reason = "primary_food"
			} else if foodCum < 128 {
				u.Weight = 62
				u.Reason = "backup_food"
			} else {
				u.Weight = 34
				u.Reason = "excess_food"
			}
			foodCum += cnt

		case isWoodMaterial(n):
			stackRank = woodCum / 64
			if woodCum < 64 {
				u.Weight = 80
				u.Reason = "craft_wood_reserve"
			} else if woodCum < 128 {
				u.Weight = 42
				u.Reason = "extra_wood"
			} else {
				u.Weight = 20
				u.Reason = "excess_wood"
			}
			woodCum += cnt

		case n == "torch" || n == "soul_torch":
			stackRank = torchCum / 64
			if torchCum < 64 {
				u.Weight = 76
				u.Reason = "primary_torches"
			} else {
				u.Weight = 28
				u.Reason = "excess_torches"
			}
			torchCum += cnt

		case n == "stick":
			stackRank = stickCum / 32
			if stickCum < 32 {
				u.Weight = 68
				u.Reason = "craft_sticks"
			} else {
				u.Weight = 18
				u.Reason = "excess_sticks"
			}
			stickCum += cnt

		case isValuableOreOrIngot(n):
			u.Weight = 82
			u.Reason = "valuable_resource"

		case isBulkTerrainBlock(n):
			tier := bulkTierBySlot[i]
			stackRank = tier - 1
			switch tier {
			case 1:
				u.Weight = 72
				u.Reason = "primary_scaffold_stack"
			case 2:
				if (inNether || isBridging) && n == "cobblestone" {
					u.Weight = 58
					u.Reason = "nether_blastproof_scaffold"
				} else {
					u.Weight = 24
					u.Reason = "surplus_bulk_stack"
				}
			default:
				// Further discount non-cobblestone / partial filler stacks so junk drops before neat stacks.
				u.Weight = 6
				if n != "cobblestone" {
					u.Weight = 5
				}
				u.Reason = "excess_bulk_clutter"
			}

		case n == "raw_copper" || n == "copper_ingot":
			u.Weight = 26
			u.Reason = "abundant_copper"

		case isLowValueClutter(n):
			u.Weight = 9
			u.Reason = "low_value_clutter"
		}

		// Compute dual-axis AssetValue vs CarryUtility (5-way slot economy: Keep / Compress / Store / ExpandStore / Discard).
		u.CarryUtility = u.Weight
		switch u.Reason {
		case "rare_or_enchanted":
			u.AssetValue = 98
			// High-asset items not immediately needed in high-risk Nether/End (e.g. raw diamonds/emeralds/enchanted books)
			// should be stored at base rather than carried into lava, while active gear/totems/ender pearls stay high carry!
			if (inNether || dim == "the_end") && (n == "diamond" || n == "emerald" || n == "netherite_scrap" || n == "ancient_debris" || n == "enchanted_book") {
				u.CarryUtility = 24
				u.Reason = "high_asset_store_safe"
			}
		case "best_active_tool":
			u.AssetValue = 88
		case "nether_piglin_disguise":
			u.AssetValue = 70
		case "essential_utility":
			u.AssetValue = 75
			if inNether && n == "water_bucket" {
				// Water evaporates in the Nether -> keep safe in base chest, zero carry utility here!
				u.CarryUtility = 18
				u.Reason = "nether_unusable_store"
			}
		case "valuable_resource":
			u.AssetValue = 78
		case "primary_food", "backup_food":
			u.AssetValue = 65
		case "craft_wood_reserve", "extra_wood":
			u.AssetValue = 55
		case "excess_wood", "excess_food", "excess_torches", "spare_armor", "duplicate_utility", "abundant_copper", "surplus_bulk_stack":
			u.AssetValue = 32
		case "obsolete_duplicate_tool":
			u.AssetValue = 22
		case "excess_bulk_clutter", "low_value_clutter":
			u.AssetValue = 8
		default:
			u.AssetValue = math.Max(20, u.Weight*0.7)
		}

		ip := policy.Get().Inventory
		if ov, hasOv := ip.ItemValueOverrides[n]; hasOv {
			u.AssetValue = ov
			u.CarryUtility = ov
			u.Reason = "policy_override"
		}

		// When trained Colab InvNet weights are loaded, blend contextual neural score with hard safety anchors!
		if hasNeuralInv && u.Reason != "rare_or_enchanted" && u.Reason != "nether_piglin_disguise" && u.Reason != "high_asset_store_safe" && u.Reason != "nether_unusable_store" && u.Reason != "policy_override" {
			feats := ExtractInvSlotFeatures(sl, bestToolSlot[i], stackRank, dim, activeGoal, usedSlots, wearingGold)
			if nnW, ok := PredictNeuralInvWeight(feats); ok {
				bw := ip.NeuralBlendWeight
				u.CarryUtility = nnW*bw + u.CarryUtility*(1.0-bw)
			}
		}
		u.Weight = u.CarryUtility

		// Map (AssetValue, CarryUtility) to the 5-way SlotAction decision matrix.
		switch {
		case u.CarryUtility >= ip.KeepCarryThreshold:
			u.Action = SlotActionKeep
		case u.AssetValue >= ip.HighAssetThreshold && u.CarryUtility < ip.KeepCarryThreshold:
			u.Action = SlotActionStore // High asset, low carry -> store or expand chest, NEVER discard!
		case u.AssetValue >= ip.LowAssetThreshold && u.CarryUtility < ip.KeepCarryThreshold:
			u.Action = SlotActionStore // Moderate surplus -> store if chest available (or expand if plenty of wood)
		default:
			u.Action = SlotActionDiscard // Low asset (<15) AND low carry (<15) -> safe to discard when space is tight
		}
		if _, canComp := compressibleBlockRecipes[n]; canComp && cnt >= 18 && u.CarryUtility < 85 {
			u.Action = SlotActionCompress
		}

		out = append(out, u)
	}

	sort.Slice(out, func(a, b int) bool {
		if out[a].Weight != out[b].Weight {
			return out[a].Weight < out[b].Weight
		}
		return out[a].SlotIdx < out[b].SlotIdx
	})
	return out
}

// AutoDropLowestClutter drops a single lowest-utility disposable stack (weight <= maxWeight,
// e.g. 3rd+ stack of cobblestone/netherrack/diorite or rotten_flesh) when inventory is critically
// full (>= 34/36 slots) and no chest is nearby, freeing room for ores/food/diamonds.
func (tb *Toolbox) AutoDropLowestClutter(maxWeight float64) (droppedItem string, droppedCount int, ok bool) {
	if tb == nil || tb.World == nil || tb.Client == nil {
		return "", 0, false
	}
	if tb.InventoryUsedSlots() < 34 {
		return "", 0, false
	}
	tb.World.Mu.RLock()
	invCopy := tb.World.Inv
	tb.World.Mu.RUnlock()

	scored := ScoreInventorySlotsWithContext(invCopy, tb.World.DimName(), "")
	if len(scored) == 0 || scored[0].Weight > maxWeight {
		return "", 0, false
	}
	victim := scored[0]
	// Close any lingering chest/workstation screen first; MC ignores window-0 clicks while another container is open.
	tb.closeActiveWindow()
	tb.aimForDrop()
	// MC 26.4.1 ServerboundContainerClickPacket: mode=THROW(4), button=1 throws the entire stack from player window 0.
	tb.clickContainerSlot(0, int16(victim.SlotIdx), 1, clickModeThrow)

	// Closed-loop verification: confirm the server actually emptied or reduced this slot!
	confirmed := false
	dl := time.Now().Add(260 * time.Millisecond)
	for time.Now().Before(dl) {
		tb.World.Mu.RLock()
		cur := tb.World.Inv[victim.SlotIdx]
		tb.World.Mu.RUnlock()
		if cur.Count <= 0 || cur.Name != victim.Name || int(cur.Count) < victim.Count {
			confirmed = true
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !confirmed {
		// Fallback: move into hotbar & drop via C2SPlayPlayerAction(actionDropAllItems).
		res := tb.useDropSingle(map[string]any{"item": victim.Name, "count": float64(victim.Count)})
		if okv, _ := res["ok"].(bool); okv {
			tb.World.Mu.RLock()
			cur := tb.World.Inv[victim.SlotIdx]
			tb.World.Mu.RUnlock()
			confirmed = cur.Count <= 0 || cur.Name != victim.Name || int(cur.Count) < victim.Count
		}
	}
	if !confirmed {
		return "", 0, false
	}
	tb.markDropped(victim.Name)
	return victim.Name, victim.Count, true
}

// AutoCompressInventory compresses 9-to-1 bulk ingots/raw ores/coal/redstone/wheat into storage blocks
// (saving up to 9x inventory slots with zero item loss!).
func (tb *Toolbox) AutoCompressInventory(ctx context.Context) (blockItem string, count int, ok bool) {
	if tb == nil || tb.World == nil || tb.Client == nil {
		return "", 0, false
	}
	inv := tb.World.InvSummary()
	_, blk, crafts := FindBestCompressibleItem(inv)
	if blk == "" || crafts <= 0 {
		return "", 0, false
	}
	if crafts > 7 {
		crafts = 7 // cap single craft batch at 1 stack (63 raw -> 7 blocks)
	}
	res := tb.useCraft(ctx, map[string]any{"item": blk, "count": float64(crafts)})
	if okv, _ := res["ok"].(bool); okv {
		return blk, crafts, true
	}
	return "", 0, false
}

// ExpandStorageAndPlace crafts a new chest from carried wood/planks and places it on a safe adjacent
// solid floor (preferring right next to an existing chest to expand storage capacity) and indexes it in WorldMem.
func (tb *Toolbox) ExpandStorageAndPlace(ctx context.Context) ([3]int, bool) {
	if tb == nil || tb.World == nil || tb.Client == nil {
		return [3]int{}, false
	}
	inv := tb.World.InvSummary()
	if inv["chest"] == 0 {
		if CountPlankEquivalents(inv) < 8 {
			return [3]int{}, false
		}
		// Craft planks from carried logs if needed, then craft 1 chest via PlanCraftChain.
		hasTable := len(tb.findBlocksByKeyword("crafting_table", 12, 1)) > 0
		steps, ok := PlanCraftChain(inv, "chest", hasTable)
		if !ok || len(steps) == 0 {
			return [3]int{}, false
		}
		for _, st := range steps {
			res := tb.useCraft(ctx, map[string]any{"item": st.Item, "count": float64(st.Count)})
			if okv, _ := res["ok"].(bool); !okv {
				return [3]int{}, false
			}
		}
	}

	px, py, pz := tb.World.Pos()
	bx, by, bz := int(math.Floor(px)), int(math.Floor(py)), int(math.Floor(pz))
	offsets := [][3]int{
		{1, 0, 0}, {-1, 0, 0}, {0, 0, 1}, {0, 0, -1},
		{1, 0, 1}, {-1, 0, -1}, {1, 0, -1}, {-1, 0, 1},
		{2, 0, 0}, {-2, 0, 0}, {0, 0, 2}, {0, 0, -2},
	}
	for _, off := range offsets {
		tx, ty, tz := bx+off[0], by+off[1], bz+off[2]
		if !world.IsPassable(tb.World.GetBlockName(tx, ty, tz)) {
			continue
		}
		if !world.IsPassable(tb.World.GetBlockName(tx, ty+1, tz)) {
			continue // chests need passable headroom above to open!
		}
		below := tb.World.GetBlockName(tx, ty-1, tz)
		if !world.IsSolid(below) || world.IsLiquid(below) || below == "lava" || below == "magma_block" {
			continue
		}
		res := tb.Place(ctx, map[string]any{
			"item": "chest", "x": float64(tx), "y": float64(ty), "z": float64(tz),
			"_fast": true, "_no_move": true,
		})
		if okv, _ := res["ok"].(bool); okv {
			pos := [3]int{tx, ty, tz}
			if tb.WorldMem != nil {
				tb.WorldMem.RecordChestContents(tb.World.DimName(), pos, "chest", map[string]int{})
			}
			return pos, true
		}
	}
	return [3]int{}, false
}
