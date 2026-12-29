package tools

import (
	"sort"
	"strings"

	"github.com/minorcell/moo-mc/agent/internal/proto"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

// armorSlotScore ranks wearable armor pieces directly from MC 26.4.1 generated ItemRuntimeProps
// (Armor defense + ArmorToughness + enchantment bonus + remaining durability tiebreaker).
func armorSlotScore(sl world.Slot) float64 {
	if sl.Count <= 0 || sl.Name == "" {
		return 0
	}
	p, ok := proto.ItemProps(sl.Name)
	if !ok || p.Armor <= 0 {
		return 0
	}
	score := float64(p.Armor)*10.0 + float64(p.ArmorToughness)*6.0
	if sl.Enchanted {
		score += 8.0
	}
	if p.MaxDamage > 0 {
		rem := float64(p.MaxDamage-sl.Damage) / float64(p.MaxDamage)
		if rem < 0 {
			rem = 0
		}
		score += rem * 2.0
	}
	return score
}

// toolQualityScore ranks tools/weapons in the same category using generated AttackDamage + MaxDamage.
func toolQualityScore(sl world.Slot) float64 {
	if sl.Count <= 0 || sl.Name == "" {
		return 0
	}
	p, ok := proto.ItemProps(sl.Name)
	if !ok {
		return 0
	}
	score := float64(p.AttackDamage)*10.0 + float64(p.MaxDamage)/80.0
	if sl.Enchanted {
		score += 12.0
	}
	if p.MaxDamage > 0 {
		rem := float64(p.MaxDamage-sl.Damage) / float64(p.MaxDamage)
		if rem < 0 {
			rem = 0
		}
		score += rem * 2.0
	}
	return score
}

// AutoEquipBestGear inspects player inventory (slots 9..44) and automatically equips strictly
// superior armor into slots 5..8 (head/chest/legs/feet) and a shield/totem into empty offhand (45).
// Must be called while holding ActionMu (or stationary during reflex/task maintenance).
func (tb *Toolbox) AutoEquipBestGear() []string {
	if tb == nil || tb.World == nil || tb.Client == nil {
		return nil
	}
	type armorSlotSpec struct {
		dstIdx int
		tag    uint32
		label  string
	}
	specs := []armorSlotSpec{
		{5, proto.ItemTagHeadArmor, "head"},
		{6, proto.ItemTagChestArmor, "chest"},
		{7, proto.ItemTagLegArmor, "legs"},
		{8, proto.ItemTagFootArmor, "feet"},
	}

	var upgraded []string
	for _, sp := range specs {
		tb.World.Mu.RLock()
		cur := tb.World.Inv[sp.dstIdx]
		curScore := armorSlotScore(cur)
		bestIdx := -1
		bestScore := curScore + 0.5 // require meaningful upgrade so we don't thrash equal pieces
		bestName := ""
		for i := 9; i <= 44; i++ {
			sl := tb.World.Inv[i]
			if sl.Count <= 0 || !proto.ItemHasTag(sl.Name, sp.tag) {
				continue
			}
			sc := armorSlotScore(sl)
			if sc > bestScore {
				bestScore = sc
				bestIdx = i
				bestName = sl.Name
			}
		}
		tb.World.Mu.RUnlock()
		if bestIdx >= 0 {
			if tb.movePlayerSlot(bestIdx, sp.dstIdx) {
				upgraded = append(upgraded, bestName+"->"+sp.label)
			}
		}
	}

	// Auto-equip shield into offhand when offhand is empty.
	tb.World.Mu.RLock()
	offEmpty := tb.World.Inv[45].Count <= 0
	shieldIdx := -1
	totemIdx := -1
	if offEmpty {
		for i := 9; i <= 44; i++ {
			n := tb.World.Inv[i].Name
			if tb.World.Inv[i].Count <= 0 {
				continue
			}
			if n == "totem_of_undying" && totemIdx < 0 {
				totemIdx = i
			} else if n == "shield" && shieldIdx < 0 {
				shieldIdx = i
			}
		}
	}
	tb.World.Mu.RUnlock()
	if offEmpty {
		if totemIdx >= 0 && tb.movePlayerSlot(totemIdx, 45) {
			upgraded = append(upgraded, "totem_of_undying->offhand")
		} else if shieldIdx >= 0 && tb.movePlayerSlot(shieldIdx, 45) {
			upgraded = append(upgraded, "shield->offhand")
		}
	}
	return upgraded
}

// InventoryUsedSlots returns how many of the 36 main/hotbar slots (9..44) are occupied.
func (tb *Toolbox) InventoryUsedSlots() int {
	if tb == nil || tb.World == nil {
		return 0
	}
	tb.World.Mu.RLock()
	defer tb.World.Mu.RUnlock()
	used := 0
	for i := 9; i <= 44; i++ {
		if tb.World.Inv[i].Count > 0 {
			used++
		}
	}
	return used
}

// EdibleFoodCount returns total count of safe edible food items in main/hotbar inventory.
func (tb *Toolbox) EdibleFoodCount() int {
	if tb == nil || tb.World == nil {
		return 0
	}
	tb.World.Mu.RLock()
	defer tb.World.Mu.RUnlock()
	total := 0
	for i := 9; i <= 44; i++ {
		sl := tb.World.Inv[i]
		if sl.Count > 0 && foodPriority(sl.Name) >= 10 {
			total += int(sl.Count)
		}
	}
	return total
}

// ComputeStashPlan inspects player inventory (slots 9..44) and returns items that can safely
// be deposited into a base chest: obsolete/duplicate tools & weapons, weaker spare armor,
// excess bulk blocks (keeping 1 scaffold stack), and non-urgent overflow items.
func ComputeStashPlan(inv [46]world.Slot) []chestTransferReq {
	// 1. Identify best single item per tool/weapon category so all weaker duplicates are stashed.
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
			sc := toolQualityScore(sl)
			if sc > bestSc {
				bestSc = sc
				bestIdx = i
			}
		}
		if bestIdx >= 0 {
			bestSlotPerCat[cat] = bestIdx
		}
	}

	// If we have a good sword, we don't need extra spears occupying inventory.
	hasIronOrBetterSword := false
	if sIdx, ok := bestSlotPerCat[proto.ItemTagSword]; ok && toolQualityScore(inv[sIdx]) >= 55 {
		hasIronOrBetterSword = true
	}

	keepSlot := make(map[int]bool)
	for cat, idx := range bestSlotPerCat {
		if cat == proto.ItemTagSpear && hasIronOrBetterSword {
			continue
		}
		keepSlot[idx] = true
	}

	// Count stacks of bulk/overflow items so we keep at most 1 stack of cobblestone/dirt/planks.
	counts := make(map[string]int)
	for i := 9; i <= 44; i++ {
		if inv[i].Count > 0 {
			counts[inv[i].Name] += int(inv[i].Count)
		}
	}

	stashMap := make(map[string]int)
	addStash := func(name string, cnt int) {
		if cnt > 0 {
			stashMap[name] += cnt
		}
	}

	for i := 9; i <= 44; i++ {
		sl := inv[i]
		if sl.Count <= 0 || sl.Name == "" || keepSlot[i] {
			continue
		}
		n := sl.Name
		// Obsolete or duplicate tools/weapons
		isTool := proto.ItemHasTag(n, proto.ItemTagPickaxe|proto.ItemTagAxe|proto.ItemTagShovel|proto.ItemTagHoe|proto.ItemTagSword|proto.ItemTagSpear)
		if isTool {
			addStash(n, int(sl.Count))
			continue
		}
		// Spare armor that didn't beat equipped armor
		isArmor := proto.ItemHasTag(n, proto.ItemTagHeadArmor|proto.ItemTagChestArmor|proto.ItemTagLegArmor|proto.ItemTagFootArmor)
		if isArmor {
			addStash(n, int(sl.Count))
			continue
		}
		// Low-priority clutter (seeds, saplings, flowers, bone_meal, rotten_flesh, gravel, sand, granite/diorite/andesite)
		if strings.HasSuffix(n, "_seeds") || strings.HasSuffix(n, "_sapling") ||
			n == "bone_meal" || n == "rotten_flesh" || n == "spider_eye" ||
			n == "sand" || n == "gravel" || n == "diorite" || n == "granite" || n == "andesite" ||
			n == "tuff" || n == "cobbled_deepslate" || n == "netherrack" || n == "raw_copper" || n == "copper_ingot" {
			addStash(n, int(sl.Count))
		}
	}

	// Excess cobblestone / dirt beyond 64
	for _, bulk := range []string{"cobblestone", "dirt", "stick"} {
		if counts[bulk] > 64 {
			addStash(bulk, counts[bulk]-64)
		}
	}

	reqs := make([]chestTransferReq, 0, len(stashMap))
	for name, cnt := range stashMap {
		reqs = append(reqs, chestTransferReq{Item: name, Count: cnt})
	}
	sort.Slice(reqs, func(i, j int) bool {
		if reqs[i].Count != reqs[j].Count {
			return reqs[i].Count > reqs[j].Count
		}
		return reqs[i].Item < reqs[j].Item
	})
	if len(reqs) > 12 {
		reqs = reqs[:12]
	}
	return reqs
}
