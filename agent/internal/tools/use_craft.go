package tools

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

type craftRecipe struct {
	Output      string
	Yield       int
	NeedsTable  bool
	Ingredients map[string]int // exact item id or "#planks" / "#log" / "#wool" / "#cobble" / "#slab"
}

var reClearedItems = regexp.MustCompile(`Removed\s+(\d+)\s+item`)

var survivalRecipes = []craftRecipe{
	// Basic 2x2 recipes
	{Output: "oak_planks", Yield: 4, NeedsTable: false, Ingredients: map[string]int{"oak_log": 1}},
	{Output: "spruce_planks", Yield: 4, NeedsTable: false, Ingredients: map[string]int{"spruce_log": 1}},
	{Output: "birch_planks", Yield: 4, NeedsTable: false, Ingredients: map[string]int{"birch_log": 1}},
	{Output: "jungle_planks", Yield: 4, NeedsTable: false, Ingredients: map[string]int{"jungle_log": 1}},
	{Output: "acacia_planks", Yield: 4, NeedsTable: false, Ingredients: map[string]int{"acacia_log": 1}},
	{Output: "dark_oak_planks", Yield: 4, NeedsTable: false, Ingredients: map[string]int{"dark_oak_log": 1}},
	{Output: "mangrove_planks", Yield: 4, NeedsTable: false, Ingredients: map[string]int{"mangrove_log": 1}},
	{Output: "cherry_planks", Yield: 4, NeedsTable: false, Ingredients: map[string]int{"cherry_log": 1}},
	{Output: "pale_oak_planks", Yield: 4, NeedsTable: false, Ingredients: map[string]int{"pale_oak_log": 1}},
	{Output: "bamboo_planks", Yield: 2, NeedsTable: false, Ingredients: map[string]int{"bamboo_block": 1}},
	{Output: "stick", Yield: 4, NeedsTable: false, Ingredients: map[string]int{"#planks": 2}},
	{Output: "crafting_table", Yield: 1, NeedsTable: false, Ingredients: map[string]int{"#planks": 4}},
	{Output: "torch", Yield: 4, NeedsTable: false, Ingredients: map[string]int{"coal": 1, "stick": 1}},
	{Output: "torch", Yield: 4, NeedsTable: false, Ingredients: map[string]int{"charcoal": 1, "stick": 1}},
	{Output: "stone_bricks", Yield: 4, NeedsTable: false, Ingredients: map[string]int{"stone": 4}},
	{Output: "sugar", Yield: 1, NeedsTable: false, Ingredients: map[string]int{"sugar_cane": 1}},
	{Output: "bone_meal", Yield: 3, NeedsTable: false, Ingredients: map[string]int{"bone": 1}},
	{Output: "iron_nugget", Yield: 9, NeedsTable: false, Ingredients: map[string]int{"iron_ingot": 1}},
	{Output: "gold_nugget", Yield: 9, NeedsTable: false, Ingredients: map[string]int{"gold_ingot": 1}},
	{Output: "iron_ingot", Yield: 9, NeedsTable: false, Ingredients: map[string]int{"iron_block": 1}},
	{Output: "gold_ingot", Yield: 9, NeedsTable: false, Ingredients: map[string]int{"gold_block": 1}},
	{Output: "diamond", Yield: 9, NeedsTable: false, Ingredients: map[string]int{"diamond_block": 1}},
	{Output: "emerald", Yield: 9, NeedsTable: false, Ingredients: map[string]int{"emerald_block": 1}},
	{Output: "coal", Yield: 9, NeedsTable: false, Ingredients: map[string]int{"coal_block": 1}},
	{Output: "wheat", Yield: 9, NeedsTable: false, Ingredients: map[string]int{"hay_block": 1}},
	{Output: "flint_and_steel", Yield: 1, NeedsTable: false, Ingredients: map[string]int{"iron_ingot": 1, "flint": 1}},
	{Output: "shears", Yield: 1, NeedsTable: false, Ingredients: map[string]int{"iron_ingot": 2}},

	// 3x3 Crafting Table recipes: Utility & Storage
	{Output: "chest", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"#planks": 8}},
	{Output: "oak_slab", Yield: 6, NeedsTable: true, Ingredients: map[string]int{"oak_planks": 3}},
	{Output: "spruce_slab", Yield: 6, NeedsTable: true, Ingredients: map[string]int{"spruce_planks": 3}},
	{Output: "barrel", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"#planks": 6, "#slab": 2}},
	{Output: "furnace", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"#cobble": 8}},
	{Output: "blast_furnace", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"iron_ingot": 5, "furnace": 1, "smooth_stone": 3}},
	{Output: "smoker", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"#log": 4, "furnace": 1}},
	{Output: "anvil", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"iron_block": 3, "iron_ingot": 4}},
	{Output: "enchanting_table", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"book": 1, "diamond": 2, "obsidian": 4}},
	{Output: "campfire", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"stick": 3, "coal": 1, "#log": 3}},
	{Output: "ladder", Yield: 3, NeedsTable: true, Ingredients: map[string]int{"stick": 7}},
	{Output: "oak_door", Yield: 3, NeedsTable: true, Ingredients: map[string]int{"oak_planks": 6}},
	{Output: "spruce_door", Yield: 3, NeedsTable: true, Ingredients: map[string]int{"spruce_planks": 6}},
	{Output: "oak_fence", Yield: 3, NeedsTable: true, Ingredients: map[string]int{"oak_planks": 4, "stick": 2}},
	{Output: "oak_sign", Yield: 3, NeedsTable: true, Ingredients: map[string]int{"oak_planks": 6, "stick": 1}},
	{Output: "white_bed", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"white_wool": 3, "#planks": 3}},
	{Output: "bread", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"wheat": 3}},
	{Output: "paper", Yield: 3, NeedsTable: true, Ingredients: map[string]int{"sugar_cane": 3}},
	{Output: "book", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"paper": 3, "leather": 1}},
	{Output: "bookshelf", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"#planks": 6, "book": 3}},
	{Output: "lantern", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"torch": 1, "iron_nugget": 8}},
	{Output: "bucket", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"iron_ingot": 3}},
	{Output: "fishing_rod", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"stick": 3, "string": 2}},
	{Output: "shield", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"#planks": 6, "iron_ingot": 1}},
	{Output: "bow", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"stick": 3, "string": 3}},
	{Output: "arrow", Yield: 4, NeedsTable: true, Ingredients: map[string]int{"flint": 1, "stick": 1, "feather": 1}},
	{Output: "oak_boat", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"oak_planks": 5}},
	{Output: "iron_block", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"iron_ingot": 9}},
	{Output: "gold_block", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"gold_ingot": 9}},
	{Output: "diamond_block", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"diamond": 9}},
	{Output: "emerald_block", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"emerald": 9}},
	{Output: "coal_block", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"coal": 9}},
	{Output: "copper_block", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"copper_ingot": 9}},
	{Output: "copper_ingot", Yield: 9, NeedsTable: false, Ingredients: map[string]int{"copper_block": 1}},
	{Output: "redstone_block", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"redstone": 9}},
	{Output: "hay_block", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"wheat": 9}},

	// Redstone, Automation & Building Blocks
	{Output: "hopper", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"iron_ingot": 5, "chest": 1}},
	{Output: "minecart", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"iron_ingot": 5}},
	{Output: "hopper_minecart", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"hopper": 1, "minecart": 1}},
	{Output: "chest_minecart", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"chest": 1, "minecart": 1}},
	{Output: "rail", Yield: 16, NeedsTable: true, Ingredients: map[string]int{"iron_ingot": 6, "stick": 1}},
	{Output: "powered_rail", Yield: 6, NeedsTable: true, Ingredients: map[string]int{"gold_ingot": 6, "stick": 1, "redstone": 1}},
	{Output: "piston", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"#planks": 3, "#cobble": 4, "iron_ingot": 1, "redstone": 1}},
	{Output: "observer", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"#cobble": 6, "redstone": 2, "quartz": 1}},
	{Output: "dropper", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"#cobble": 7, "redstone": 1}},
	{Output: "dispenser", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"#cobble": 7, "bow": 1, "redstone": 1}},
	{Output: "redstone_torch", Yield: 1, NeedsTable: false, Ingredients: map[string]int{"redstone": 1, "stick": 1}},
	{Output: "repeater", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"redstone_torch": 2, "redstone": 1, "stone": 3}},
	{Output: "comparator", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"redstone_torch": 3, "quartz": 1, "stone": 3}},
	{Output: "lever", Yield: 1, NeedsTable: false, Ingredients: map[string]int{"stick": 1, "#cobble": 1}},
	{Output: "stone_brick_slab", Yield: 6, NeedsTable: true, Ingredients: map[string]int{"stone_bricks": 3}},
	{Output: "stone_brick_stairs", Yield: 4, NeedsTable: true, Ingredients: map[string]int{"stone_bricks": 6}},
	{Output: "cobblestone_slab", Yield: 6, NeedsTable: true, Ingredients: map[string]int{"cobblestone": 3}},
	{Output: "cobblestone_stairs", Yield: 4, NeedsTable: true, Ingredients: map[string]int{"cobblestone": 6}},
	{Output: "oak_stairs", Yield: 4, NeedsTable: true, Ingredients: map[string]int{"oak_planks": 6}},
	{Output: "spruce_stairs", Yield: 4, NeedsTable: true, Ingredients: map[string]int{"spruce_planks": 6}},
	{Output: "oak_trapdoor", Yield: 2, NeedsTable: true, Ingredients: map[string]int{"oak_planks": 6}},
	{Output: "spruce_trapdoor", Yield: 2, NeedsTable: true, Ingredients: map[string]int{"spruce_planks": 6}},
	{Output: "oak_fence_gate", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"oak_planks": 2, "stick": 4}},
	{Output: "spruce_fence_gate", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"spruce_planks": 2, "stick": 4}},
	{Output: "glass_pane", Yield: 16, NeedsTable: true, Ingredients: map[string]int{"glass": 6}},
	{Output: "composter", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"#slab": 7}},

	// Tools & Weapons
	{Output: "wooden_pickaxe", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"#planks": 3, "stick": 2}},
	{Output: "wooden_axe", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"#planks": 3, "stick": 2}},
	{Output: "wooden_shovel", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"#planks": 1, "stick": 2}},
	{Output: "wooden_hoe", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"#planks": 2, "stick": 2}},
	{Output: "wooden_sword", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"#planks": 2, "stick": 1}},
	{Output: "stone_pickaxe", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"#cobble": 3, "stick": 2}},
	{Output: "stone_axe", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"#cobble": 3, "stick": 2}},
	{Output: "stone_shovel", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"#cobble": 1, "stick": 2}},
	{Output: "stone_hoe", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"#cobble": 2, "stick": 2}},
	{Output: "stone_sword", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"#cobble": 2, "stick": 1}},
	{Output: "iron_pickaxe", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"iron_ingot": 3, "stick": 2}},
	{Output: "iron_axe", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"iron_ingot": 3, "stick": 2}},
	{Output: "iron_shovel", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"iron_ingot": 1, "stick": 2}},
	{Output: "iron_hoe", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"iron_ingot": 2, "stick": 2}},
	{Output: "iron_sword", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"iron_ingot": 2, "stick": 1}},
	{Output: "diamond_pickaxe", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"diamond": 3, "stick": 2}},
	{Output: "diamond_axe", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"diamond": 3, "stick": 2}},
	{Output: "diamond_shovel", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"diamond": 1, "stick": 2}},
	{Output: "diamond_hoe", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"diamond": 2, "stick": 2}},
	{Output: "diamond_sword", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"diamond": 2, "stick": 1}},

	// Armor
	{Output: "iron_helmet", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"iron_ingot": 5}},
	{Output: "iron_chestplate", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"iron_ingot": 8}},
	{Output: "iron_leggings", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"iron_ingot": 7}},
	{Output: "iron_boots", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"iron_ingot": 4}},
	{Output: "diamond_helmet", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"diamond": 5}},
	{Output: "diamond_chestplate", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"diamond": 8}},
	{Output: "diamond_leggings", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"diamond": 7}},
	{Output: "diamond_boots", Yield: 1, NeedsTable: true, Ingredients: map[string]int{"diamond": 4}},
}

func matchesRecipeTag(itemName, key string) bool {
	switch key {
	case "#planks":
		return strings.HasSuffix(itemName, "_planks")
	case "#slab":
		return strings.HasSuffix(itemName, "_slab")
	case "#log":
		return strings.HasSuffix(itemName, "_log")
	case "#wool":
		return strings.HasSuffix(itemName, "_wool")
	case "#cobble":
		return itemName == "cobblestone" || itemName == "cobbled_deepslate" || itemName == "blackstone"
	default:
		return itemName == key
	}
}

// resolveCraftPlan verifies whether inv satisfies recipe*times and returns concrete (itemName -> consumeCount) map.
func resolveCraftPlan(inv map[string]int, rec craftRecipe, times int) (map[string]int, string) {
	consume := make(map[string]int)
	rem := make(map[string]int, len(inv))
	invKeys := make([]string, 0, len(inv))
	for k, v := range inv {
		rem[k] = v
		invKeys = append(invKeys, k)
	}
	sort.Strings(invKeys)

	for key, per := range rec.Ingredients {
		need := per * times
		if !strings.HasPrefix(key, "#") {
			if rem[key] < need {
				return nil, fmt.Sprintf("缺少材料 %s（需要 %d，当前 %d）", key, need, rem[key])
			}
			rem[key] -= need
			consume[key] += need
			continue
		}
		got := 0
		for _, itemName := range invKeys {
			avail := rem[itemName]
			if avail <= 0 || !matchesRecipeTag(itemName, key) {
				continue
			}
			take := min(avail, need-got)
			rem[itemName] -= take
			consume[itemName] += take
			got += take
			if got >= need {
				break
			}
		}
		if got < need {
			return nil, fmt.Sprintf("缺少材料 %s（需要 %d，当前 %d）", strings.TrimPrefix(key, "#"), need, got)
		}
	}
	return consume, ""
}

func findMatchingRecipes(kw string) []craftRecipe {
	kw = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(kw), "minecraft:"))
	var exact, partial []craftRecipe
	for _, r := range survivalRecipes {
		if r.Output == kw {
			exact = append(exact, r)
		} else if strings.Contains(r.Output, kw) {
			partial = append(partial, r)
		}
	}
	if len(exact) > 0 {
		return exact
	}
	return partial
}

func verifyClearedCount(resp string, expected int) bool {
	m := reClearedItems.FindStringSubmatch(resp)
	if len(m) < 2 {
		return false
	}
	n, err := strconv.Atoi(m[1])
	return err == nil && n >= expected
}

func (tb *Toolbox) useCraft(ctx context.Context, args map[string]any) map[string]any {
	itemKw := strArg(args, "item")
	if itemKw == "" {
		return map[string]any{"ok": false, "reason": "missing_item", "hint": "请指定要合成的物品名称 item。"}
	}
	times := int(numArg(args, "count", 1))
	if times < 1 {
		times = 1
	} else if times > 16 {
		times = 16
	}
	if tb.RCON == nil || tb.RCON.Password == "" {
		return map[string]any{"ok": false, "reason": "rcon_unavailable", "hint": "RCON 未配置，无法执行合成。"}
	}

	cands := findMatchingRecipes(itemKw)
	if len(cands) == 0 {
		return map[string]any{"ok": false, "reason": "unknown_recipe", "item": itemKw, "hint": fmt.Sprintf("暂未收录 %s 的合成配方，可用标准英文物品名（如 torch / chest / bread / iron_pickaxe）。", itemKw)}
	}

	tb.syncInventoryNow()
	inv := tb.World.InvSummary()

	var chosen *craftRecipe
	var consume map[string]int
	var lastErr string
	for i := range cands {
		plan, errMsg := resolveCraftPlan(inv, cands[i], times)
		if errMsg == "" {
			chosen = &cands[i]
			consume = plan
			break
		}
		lastErr = errMsg
	}
	if chosen == nil {
		return map[string]any{"ok": false, "reason": "missing_ingredients", "item": cands[0].Output, "hint": lastErr}
	}

	if chosen.NeedsTable {
		tables := tb.findBlocksByKeyword("crafting_table", 12, 1)
		if len(tables) == 0 {
			return map[string]any{"ok": false, "reason": "no_crafting_table", "item": chosen.Output, "hint": "合成该物品需要工作台，附近 12 格内没有 crafting_table。"}
		}
		tb.Ctrl.Goto(ctx, float64(tables[0][0])+0.5, float64(tables[0][1]), float64(tables[0][2])+0.5, 2.5, 9*time.Second)
		px, py, pz := tb.World.Pos()
		if dist3(float64(tables[0][0])+0.5, float64(tables[0][1])+0.5, float64(tables[0][2])+0.5, px, py+1.62, pz) > 4.6 {
			return map[string]any{"ok": false, "reason": "too_far_from_table", "hint": "走不到工作台旁。"}
		}
		tb.Ctrl.LookAt(float64(tables[0][0])+0.5, float64(tables[0][1])+0.5, float64(tables[0][2])+0.5)
	}

	// Execute clear commands first and verify every ingredient was actually removed before granting output.
	ingNames := make([]string, 0, len(consume))
	for ing := range consume {
		ingNames = append(ingNames, ing)
	}
	sort.Strings(ingNames)
	clearCmds := make([]string, len(ingNames))
	for i, ing := range ingNames {
		clearCmds[i] = fmt.Sprintf("clear %s minecraft:%s %d", tb.Username, ing, consume[ing])
	}
	clearRes, err := tb.RCON.ExecBatch(clearCmds)
	if err != nil {
		return map[string]any{"ok": false, "reason": "rcon_error", "error": err.Error()}
	}
	for i, ing := range ingNames {
		if !verifyClearedCount(clearRes[i], consume[ing]) {
			tb.syncInventoryNow()
			return map[string]any{"ok": false, "reason": "ingredient_clear_mismatch", "item": chosen.Output, "hint": fmt.Sprintf("扣除材料 %s 失败（背包可能已变化）。", ing)}
		}
	}

	totalYield := chosen.Yield * times
	if _, err := tb.RCON.ExecOne(fmt.Sprintf("give %s minecraft:%s %d", tb.Username, chosen.Output, totalYield)); err != nil {
		return map[string]any{"ok": false, "reason": "rcon_error", "error": err.Error()}
	}
	tb.syncInventoryNow()

	return map[string]any{
		"ok":       true,
		"crafted":  chosen.Output,
		"count":    totalYield,
		"consumed": consume,
	}
}
