package tools

import (
	"sort"
	"strings"

	"github.com/minorcell/moo-mc/agent/internal/proto"
	"github.com/minorcell/moo-mc/agent/internal/telemetry"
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

func isGoldArmorItem(name string) bool {
	switch name {
	case "golden_helmet", "golden_chestplate", "golden_leggings", "golden_boots":
		return true
	}
	return false
}

// IsWearingGoldArmor reports whether at least one equipped armor slot (5..8) is golden armor
// (required for Piglin neutrality in the Nether).
func IsWearingGoldArmor(inv [46]world.Slot) bool {
	for i := 5; i <= 8; i++ {
		if inv[i].Count > 0 && isGoldArmorItem(inv[i].Name) {
			return true
		}
	}
	return false
}

// AutoEquipBestGear inspects player inventory (slots 9..44) and automatically equips strictly
// superior armor into slots 5..8 (head/chest/legs/feet) and a shield/totem into empty offhand (45).
// In the Nether, automatically preserves or equips at least 1 gold armor piece (preferring boots/helmet
// to minimize defense loss) so Piglins stay neutral!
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

	inNether := tb.World.DimName() == "the_nether"
	var upgraded []string

	// Nether Piglin disguise: if in the Nether and not wearing any gold armor, equip 1 gold piece first
	// (preferring boots -> helmet -> leggings -> chestplate to sacrifice the least armor points).
	protectedGoldSlot := -1
	if inNether {
		tb.World.Mu.RLock()
		invSnap := tb.World.Inv
		tb.World.Mu.RUnlock()
		if !IsWearingGoldArmor(invSnap) {
			goldPref := []struct {
				dstIdx int
				name   string
				label  string
			}{
				{8, "golden_boots", "feet"},
				{5, "golden_helmet", "head"},
				{7, "golden_leggings", "legs"},
				{6, "golden_chestplate", "chest"},
			}
			for _, gp := range goldPref {
				srcIdx := -1
				for i := 9; i <= 44; i++ {
					if invSnap[i].Count > 0 && invSnap[i].Name == gp.name {
						srcIdx = i
						break
					}
				}
				if srcIdx >= 0 {
					if tb.movePlayerSlot(srcIdx, gp.dstIdx) {
						upgraded = append(upgraded, gp.name+"->"+gp.label+"(piglin_disguise)")
						protectedGoldSlot = gp.dstIdx
					}
					break
				}
			}
		} else {
			// Remember the single gold armor slot so normal defense upgrades don't strip our only gold piece!
			goldCount := 0
			lastGold := -1
			for i := 5; i <= 8; i++ {
				if invSnap[i].Count > 0 && isGoldArmorItem(invSnap[i].Name) {
					goldCount++
					lastGold = i
				}
			}
			if goldCount == 1 {
				protectedGoldSlot = lastGold
			}
		}
	}

	for _, sp := range specs {
		if sp.dstIdx == protectedGoldSlot {
			continue
		}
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
	if len(upgraded) > 0 {
		telemetry.Emit("inv_eval", map[string]any{
			"kind":        "auto_equip",
			"dim":         tb.World.DimName(),
			"used_slots":  tb.InventoryUsedSlots(),
			"equip_count": len(upgraded),
			"detail":      strings.Join(upgraded, ","),
		})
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

// valuableStashReserve is the modest on-person reserve kept for crafting/emergency; surplus is stashable.
func valuableStashReserve(name string) int {
	switch name {
	case "coal", "charcoal":
		return 16
	case "diamond", "emerald":
		return 3
	case "lapis_lazuli", "redstone", "quartz", "amethyst_shard":
		return 16
	case "iron_block", "gold_block", "copper_block", "coal_block", "diamond_block", "emerald_block",
		"raw_iron_block", "raw_gold_block", "raw_copper_block":
		return 2
	default:
		return 8
	}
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

// ComputeStashPlan inspects player inventory (slots 9..44) via the dual-axis marginal utility
// evaluator (ScoreInventorySlots) and returns all storable low-carry slots (Action == Store/Discard,
// i.e. high-asset safe-to-store items, surplus 2nd/3rd+ bulk stacks, obsolete duplicate tools & spare armor)
// sorted lowest carry-utility first while preserving primary tools, food, and essential gear.
func ComputeStashPlan(inv [46]world.Slot) []chestTransferReq {
	scored := ScoreInventorySlots(inv)
	stashMap := make(map[string]int)
	minWeight := make(map[string]float64)
	for _, u := range scored {
		if u.Action == SlotActionKeep || u.CarryUtility >= 40 {
			continue
		}
		stashMap[u.Name] += u.Count
		if prev, ok := minWeight[u.Name]; !ok || u.CarryUtility < prev {
			minWeight[u.Name] = u.CarryUtility
		}
	}
	// Surplus valuable resources beyond a modest working reserve should be banked before risky trips.
	// Valuable ore/ingot slots are normally Keep (weight 82), so without this pass the stash task could
	// never protect iron/coal/gold/etc. from being lost on death.
	valTotal := make(map[string]int)
	for i := 9; i <= 44; i++ {
		sl := inv[i]
		if sl.Count > 0 && sl.Name != "" && isValuableOreOrIngot(sl.Name) {
			valTotal[sl.Name] += int(sl.Count)
		}
	}
	for name, total := range valTotal {
		if excess := total - valuableStashReserve(name); excess > 0 && excess > stashMap[name] {
			stashMap[name] = excess
			minWeight[name] = 25
		}
	}

	reqs := make([]chestTransferReq, 0, len(stashMap))
	for name, cnt := range stashMap {
		reqs = append(reqs, chestTransferReq{Item: name, Count: cnt})
	}
	sort.Slice(reqs, func(i, j int) bool {
		wi, wj := minWeight[reqs[i].Item], minWeight[reqs[j].Item]
		if wi != wj {
			return wi < wj
		}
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
