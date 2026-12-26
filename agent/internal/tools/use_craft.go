package tools

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

type craftRecipe struct {
	Output      string
	Yield       int
	NeedsTable  bool
	Ingredients map[string]int // exact item id, "#tag" from recipeItemTags, or "a|b" alternatives
}

var reClearedItems = regexp.MustCompile(`Removed\s+(\d+)\s+item`)

func matchesRecipeKey(itemName, key string) bool {
	for _, part := range strings.Split(key, "|") {
		if strings.HasPrefix(part, "#") {
			if set, ok := recipeItemTags[strings.TrimPrefix(part, "#")]; ok && set[itemName] {
				return true
			}
		} else if itemName == part {
			return true
		}
	}
	return false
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

	// Process exact item keys first (sorted), then #tag/| keys (sorted) so tag matching never steals an exact item.
	var exactKeys, tagKeys []string
	for key := range rec.Ingredients {
		if !strings.HasPrefix(key, "#") && !strings.Contains(key, "|") {
			exactKeys = append(exactKeys, key)
		} else {
			tagKeys = append(tagKeys, key)
		}
	}
	sort.Strings(exactKeys)
	sort.Strings(tagKeys)

	for _, key := range exactKeys {
		need := rec.Ingredients[key] * times
		if rem[key] < need {
			return nil, fmt.Sprintf("缺少材料 %s（需要 %d，当前 %d）", key, need, rem[key])
		}
		rem[key] -= need
		consume[key] += need
	}
	for _, key := range tagKeys {
		need := rec.Ingredients[key] * times
		got := 0
		for _, itemName := range invKeys {
			avail := rem[itemName]
			if avail <= 0 || !matchesRecipeKey(itemName, key) {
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
		if mv := tb.Ctrl.Goto(ctx, float64(tables[0][0])+0.5, float64(tables[0][1]), float64(tables[0][2])+0.5, 2.5, 0); mv.Reason == "interrupted_by_damage" {
			return map[string]any{"ok": false, "reason": "interrupted_by_damage", "item": chosen.Output, "hint": "走近工作台途中受到攻击，已中止。"}
		}
		px, py, pz := tb.World.Pos()
		if dist3(float64(tables[0][0])+0.5, float64(tables[0][1])+0.5, float64(tables[0][2])+0.5, px, py+1.62, pz) > 4.6 {
			return map[string]any{"ok": false, "reason": "too_far_from_table", "hint": "走不到工作台旁。"}
		}
		// Open the real crafting table screen via MC 26.4.1 protocol so the server verifies reachability & line-of-sight.
		if winID, opened := tb.openBlockWindow(ctx, tables[0][0], tables[0][1], tables[0][2]); opened {
			defer tb.closeWindow(winID)
		} else {
			return map[string]any{"ok": false, "reason": "cannot_open_table", "hint": "无法打开工作台（可能被方块挡住或距离不够）。"}
		}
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
